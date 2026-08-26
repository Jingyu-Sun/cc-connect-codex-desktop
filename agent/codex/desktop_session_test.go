package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

func TestDesktopSessionReadsNewDesktopReplyWithoutReplayingHistory(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	old := desktopRolloutTurn("old commentary", "old answer")
	if err := os.WriteFile(rollout, []byte(old), 0o644); err != nil {
		t.Fatalf("write old rollout: %v", err)
	}
	store := &fakeDesktopThreadStore{record: codexDesktopThread{
		ID: "thread-1", RootPath: t.TempDir(), RolloutPath: rollout,
	}}
	ui := &fakeDesktopUI{}
	turnSender := &fakeDesktopTurnSender{onStart: func(request codexDesktopTurnRequest) error {
		f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(desktopRolloutTurn("working", "new answer"))
		return err
	}}

	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("hello", "msg-1", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	thinking := waitDesktopEvent(t, s.Events(), core.EventThinking)
	if thinking.Content != "working" {
		t.Fatalf("thinking = %q, want working", thinking.Content)
	}
	text := waitDesktopEvent(t, s.Events(), core.EventText)
	if text.Content != "new answer" {
		t.Fatalf("text = %q, want new answer", text.Content)
	}
	result := waitDesktopEvent(t, s.Events(), core.EventResult)
	if !result.Done || result.SessionID != "thread-1" {
		t.Fatalf("result = %#v, want completed thread-1", result)
	}
	if ui.openedThread != "thread-1" || ui.submitted != "" {
		t.Fatalf("ui calls = thread %q submitted prompt %q", ui.openedThread, ui.submitted)
	}
	if turnSender.request.ThreadID != "thread-1" || turnSender.request.Prompt != "hello" || turnSender.request.SenderRequestID != "msg-1" {
		t.Fatalf("IPC turn request = %#v", turnSender.request)
	}
}

func TestDesktopSessionNewChatDiscoversDesktopThread(t *testing.T) {
	root := t.TempDir()
	rollout := filepath.Join(root, "new-rollout.jsonl")
	store := &fakeDesktopThreadStore{
		record: codexDesktopThread{ID: "new-thread", RootPath: root, RolloutPath: rollout},
		ids:    map[string]struct{}{"old-thread": {}},
	}
	ui := &fakeDesktopUI{onSubmit: func(string) error {
		return os.WriteFile(rollout, []byte(desktopRolloutTurn("starting", "created answer")), 0o644)
	}}

	s, err := newDesktopSessionWithDeps(context.Background(), root, "", store, ui, &fakeDesktopTurnSender{})
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("create this", "msg-2", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := s.CurrentSessionID(); got != "new-thread" {
		t.Fatalf("CurrentSessionID() = %q, want new-thread", got)
	}
	if ui.openedNew != root {
		t.Fatalf("OpenNew root = %q, want %q", ui.openedNew, root)
	}
	if !ui.submittedComposerKnownEmpty {
		t.Fatal("new chat submit did not take ownership of the fresh composer")
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventText); event.Content != "created answer" {
		t.Fatalf("text = %q, want created answer", event.Content)
	}
	_ = waitDesktopEvent(t, s.Events(), core.EventResult)
}

func TestDesktopSessionPartialRolloutLineIsRetried(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "partial.jsonl")
	partial := `{"type":"event_msg","payload":{"type":"agent_message","phase":"final_answer","message":"done"}}`
	if err := os.WriteFile(rollout, []byte(partial), 0o644); err != nil {
		t.Fatalf("write partial rollout: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &desktopSession{ctx: ctx, cancel: cancel, events: make(chan core.Event, 4)}
	cursor, err := s.readRollout(rollout, 0)
	if err != nil {
		t.Fatalf("read partial rollout: %v", err)
	}
	if cursor != 0 {
		t.Fatalf("cursor = %d, want 0 for incomplete line", cursor)
	}
	select {
	case event := <-s.events:
		t.Fatalf("unexpected event from partial line: %#v", event)
	default:
	}
	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open partial rollout: %v", err)
	}
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatalf("complete rollout line: %v", err)
	}
	_ = f.Close()
	if _, err := s.readRollout(rollout, cursor); err != nil {
		t.Fatalf("read completed rollout: %v", err)
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventText); event.Content != "done" {
		t.Fatalf("text = %q, want done", event.Content)
	}
}

func TestDesktopSessionRetriesOnlyWhenDesktopIPCHadNoOwner(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, nil, 0o644); err != nil {
		t.Fatalf("create rollout: %v", err)
	}
	store := &fakeDesktopThreadStore{record: codexDesktopThread{
		ID: "thread-retry", RootPath: t.TempDir(), RolloutPath: rollout,
	}}
	ui := &fakeDesktopUI{}
	turnSender := &fakeDesktopTurnSender{}
	// Replace the hook after construction so it can inspect the protected count.
	turnSender.onStart = func(codexDesktopTurnRequest) error {
		turnSender.mu.Lock()
		calls := turnSender.calls
		turnSender.mu.Unlock()
		if calls == 1 {
			return &desktopIPCNoClientError{message: "no-client-found"}
		}
		return nil
	}

	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("retry safely", "feishu-message-1", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if ui.openThreadCalls != 2 {
		t.Fatalf("OpenThread calls = %d, want 2", ui.openThreadCalls)
	}
	if turnSender.calls != 2 {
		t.Fatalf("StartTurn calls = %d, want 2", turnSender.calls)
	}
	if turnSender.request.SenderRequestID != "feishu-message-1" {
		t.Fatalf("sender request id = %q", turnSender.request.SenderRequestID)
	}
}

func TestDesktopSessionDoesNotRetryAmbiguousIPCFailure(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, nil, 0o644); err != nil {
		t.Fatalf("create rollout: %v", err)
	}
	store := &fakeDesktopThreadStore{record: codexDesktopThread{
		ID: "thread-timeout", RootPath: t.TempDir(), RolloutPath: rollout,
	}}
	ui := &fakeDesktopUI{}
	turnSender := &fakeDesktopTurnSender{onStart: func(codexDesktopTurnRequest) error {
		return errors.New("request timed out after delivery")
	}}
	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("do not duplicate", "feishu-message-2", nil, nil); err == nil {
		t.Fatal("Send succeeded, want timeout error")
	}
	if ui.openThreadCalls != 1 || turnSender.calls != 1 {
		t.Fatalf("calls = open %d start %d, want one each", ui.openThreadCalls, turnSender.calls)
	}
}

func desktopRolloutTurn(commentary, answer string) string {
	return `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","phase":"commentary","message":"` + commentary + `"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","phase":"final_answer","message":"` + answer + `"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"` + answer + `"}}` + "\n"
}

func waitDesktopEvent(t *testing.T, events <-chan core.Event, want core.EventType) core.Event {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-events:
			if event.Type == want {
				return event
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", want)
		}
	}
}

type fakeDesktopThreadStore struct {
	record codexDesktopThread
	ids    map[string]struct{}
}

func (s *fakeDesktopThreadStore) Lookup(context.Context, string) (codexDesktopThread, error) {
	if s.record.ID == "" {
		return codexDesktopThread{}, errors.New("missing record")
	}
	return s.record, nil
}

func (s *fakeDesktopThreadStore) VisibleIDs(context.Context, string) (map[string]struct{}, error) {
	copyIDs := make(map[string]struct{}, len(s.ids))
	for id := range s.ids {
		copyIDs[id] = struct{}{}
	}
	return copyIDs, nil
}

func (s *fakeDesktopThreadStore) FindNew(context.Context, string, map[string]struct{}) (codexDesktopThread, error) {
	if s.record.ID == "" {
		return codexDesktopThread{}, errors.New("missing record")
	}
	return s.record, nil
}

type fakeDesktopUI struct {
	mu                          sync.Mutex
	openedThread                string
	openThreadCalls             int
	openedNew                   string
	submitted                   string
	submittedComposerKnownEmpty bool
	onSubmit                    func(string) error
}

func (u *fakeDesktopUI) OpenThread(_ context.Context, threadID string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.openedThread = threadID
	u.openThreadCalls++
	return nil
}

type fakeDesktopTurnSender struct {
	mu      sync.Mutex
	request codexDesktopTurnRequest
	calls   int
	onStart func(codexDesktopTurnRequest) error
}

func (s *fakeDesktopTurnSender) StartTurn(_ context.Context, request codexDesktopTurnRequest) error {
	s.mu.Lock()
	s.request = request
	s.calls++
	hook := s.onStart
	s.mu.Unlock()
	if hook != nil {
		return hook(request)
	}
	return nil
}

func (u *fakeDesktopUI) OpenNew(_ context.Context, rootPath string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.openedNew = rootPath
	return nil
}

func (u *fakeDesktopUI) Submit(_ context.Context, prompt string, composerKnownEmpty bool) error {
	u.mu.Lock()
	u.submitted = prompt
	u.submittedComposerKnownEmpty = composerKnownEmpty
	hook := u.onSubmit
	u.mu.Unlock()
	if hook != nil {
		return hook(prompt)
	}
	return nil
}
