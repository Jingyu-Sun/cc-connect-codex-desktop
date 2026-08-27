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

	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender, nil)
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
	if ui.openThreadCalls != 0 {
		t.Fatalf("OpenThread calls = %d, want 0 while IPC owner is available", ui.openThreadCalls)
	}
	if turnSender.request.ThreadID != "thread-1" || turnSender.request.Prompt != "hello" || turnSender.request.SenderRequestID != "msg-1" {
		t.Fatalf("IPC turn request = %#v", turnSender.request)
	}
	s.watchMu.Lock()
	watchDone := s.watchDone
	s.watchMu.Unlock()
	select {
	case <-watchDone:
	case <-time.After(time.Second):
		t.Fatal("rollout watcher did not stop after task_complete")
	}
}

func TestDesktopSessionNewChatUsesAppServerReturnedThreadID(t *testing.T) {
	root := t.TempDir()
	rollout := filepath.Join(root, "new-thread.jsonl")
	if err := os.WriteFile(rollout, nil, 0o600); err != nil {
		t.Fatalf("create rollout: %v", err)
	}
	store := &fakeDesktopThreadStore{record: codexDesktopThread{ID: "new-thread", RootPath: root, RolloutPath: rollout}}
	ui := &fakeDesktopUI{}
	turnSender := &fakeDesktopTurnSender{}
	child := newFakeAppServerAgentSession("new-thread", root)
	child.onSend = func(prompt, messageID string) {
		if prompt != "create this" || messageID != "msg-2" {
			t.Errorf("App Server Send(%q, %q)", prompt, messageID)
		}
		child.events <- core.Event{Type: core.EventText, Content: "created answer"}
		child.events <- core.Event{Type: core.EventResult, SessionID: "new-thread", Done: true}
	}
	factoryCalls := 0
	factory := func(context.Context) (core.AgentSession, error) {
		factoryCalls++
		return child, nil
	}

	s, err := newDesktopSessionWithDeps(context.Background(), root, "", store, ui, turnSender, factory)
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
	if factoryCalls != 1 {
		t.Fatalf("App Server factory calls = %d, want 1", factoryCalls)
	}
	if ui.openThreadCalls != 0 || turnSender.calls != 0 {
		t.Fatalf("new chat touched Desktop UI/IPC: open=%d ipc=%d", ui.openThreadCalls, turnSender.calls)
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventText); event.Content != "created answer" {
		t.Fatalf("text = %q, want created answer", event.Content)
	}
	_ = waitDesktopEvent(t, s.Events(), core.EventResult)
	if child.Alive() {
		t.Fatal("completed App Server child remained alive after Desktop rollout became available")
	}
	if err := s.Send("continue through Desktop", "msg-3", nil, nil); err != nil {
		t.Fatalf("second Send: %v", err)
	}
	if turnSender.calls != 1 || turnSender.request.ThreadID != "new-thread" {
		t.Fatalf("second turn did not transition to Desktop IPC: calls=%d request=%+v", turnSender.calls, turnSender.request)
	}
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
	cursor, completed, err := s.readRollout(rollout, 0)
	if err != nil {
		t.Fatalf("read partial rollout: %v", err)
	}
	if cursor != 0 {
		t.Fatalf("cursor = %d, want 0 for incomplete line", cursor)
	}
	if completed {
		t.Fatal("partial line reported a completed turn")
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
	if _, _, err := s.readRollout(rollout, cursor); err != nil {
		t.Fatalf("read completed rollout: %v", err)
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventText); event.Content != "done" {
		t.Fatalf("text = %q, want done", event.Content)
	}
}

func TestDesktopSessionRolloutWatcherIgnoresAnotherTurn(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "turns.jsonl")
	content := desktopRolloutTurnWithID("other-turn", "other work", "other answer") +
		desktopRolloutTurnWithID("turn-test", "target work", "target answer")
	if err := os.WriteFile(rollout, []byte(content), 0o600); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &desktopSession{ctx: ctx, cancel: cancel, events: make(chan core.Event, 8)}
	active := false
	_, completed, err := s.readRolloutTurn(rollout, 0, "turn-test", &active)
	if err != nil || !completed {
		t.Fatalf("read target turn: completed=%v err=%v", completed, err)
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventThinking); event.Content != "target work" {
		t.Fatalf("thinking = %q, want target work", event.Content)
	}
	if event := waitDesktopEvent(t, s.Events(), core.EventText); event.Content != "target answer" {
		t.Fatalf("answer = %q, want target answer", event.Content)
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

	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender, nil)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("retry safely", "feishu-message-1", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if ui.openThreadCalls != 1 {
		t.Fatalf("OpenThread calls = %d, want 1 remount after no owner", ui.openThreadCalls)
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
	s, err := newDesktopSessionWithDeps(context.Background(), store.record.RootPath, store.record.ID, store, ui, turnSender, nil)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	defer s.Close()
	if err := s.Send("do not duplicate", "feishu-message-2", nil, nil); err == nil {
		t.Fatal("Send succeeded, want timeout error")
	}
	if ui.openThreadCalls != 0 || turnSender.calls != 1 {
		t.Fatalf("calls = open %d start %d, want no UI open and one IPC attempt", ui.openThreadCalls, turnSender.calls)
	}
}

func TestDesktopSessionSecuresAndCleansTemporaryAttachments(t *testing.T) {
	root := t.TempDir()
	s, err := newDesktopSessionWithDeps(context.Background(), root, "", &fakeDesktopThreadStore{}, &fakeDesktopUI{}, &fakeDesktopTurnSender{}, nil)
	if err != nil {
		t.Fatalf("newDesktopSessionWithDeps: %v", err)
	}
	_, err = s.stageAttachments("inspect", "message-1",
		[]core.ImageAttachment{{MimeType: "image/png", Data: []byte("png")}},
		[]core.FileAttachment{{FileName: "notes.txt", MimeType: "text/plain", Data: []byte("secret")}},
	)
	if err != nil {
		t.Fatalf("stageAttachments: %v", err)
	}
	s.tempMu.Lock()
	paths := append([]string(nil), s.tempPaths...)
	s.tempMu.Unlock()
	if len(paths) != 2 {
		t.Fatalf("temporary paths = %v, want file and image", paths)
	}
	for _, path := range paths {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat %s: %v", path, statErr)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("file mode for %s = %#o, want 0600", path, got)
		}
		dirInfo, statErr := os.Stat(filepath.Dir(path))
		if statErr != nil {
			t.Fatalf("stat dir for %s: %v", path, statErr)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("directory mode for %s = %#o, want 0700", path, got)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, path := range paths {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("temporary attachment survived Close: %s (%v)", path, statErr)
		}
	}
}

func desktopRolloutTurn(commentary, answer string) string {
	return desktopRolloutTurnWithID("turn-test", commentary, answer)
}

func desktopRolloutTurnWithID(turnID, commentary, answer string) string {
	return `{"type":"event_msg","payload":{"type":"task_started","turn_id":"` + turnID + `"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","turn_id":"` + turnID + `","phase":"commentary","message":"` + commentary + `"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","turn_id":"` + turnID + `","phase":"final_answer","message":"` + answer + `"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"` + turnID + `","last_agent_message":"` + answer + `"}}` + "\n"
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
}

func (s *fakeDesktopThreadStore) Lookup(context.Context, string) (codexDesktopThread, error) {
	if s.record.ID == "" {
		return codexDesktopThread{}, errors.New("missing record")
	}
	return s.record, nil
}

type fakeDesktopUI struct {
	mu              sync.Mutex
	openedThread    string
	openThreadCalls int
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
	turnID  string
}

func (s *fakeDesktopTurnSender) StartTurn(_ context.Context, request codexDesktopTurnRequest) (string, error) {
	s.mu.Lock()
	s.request = request
	s.calls++
	hook := s.onStart
	s.mu.Unlock()
	if hook != nil {
		if err := hook(request); err != nil {
			return "", err
		}
	}
	if s.turnID != "" {
		return s.turnID, nil
	}
	return "turn-test", nil
}

type fakeAppServerAgentSession struct {
	id      string
	workDir string
	events  chan core.Event
	onSend  func(prompt, messageID string)
	alive   bool
}

func newFakeAppServerAgentSession(id, workDir string) *fakeAppServerAgentSession {
	return &fakeAppServerAgentSession{id: id, workDir: workDir, events: make(chan core.Event, 8), alive: true}
}

func (s *fakeAppServerAgentSession) Send(prompt, messageID string, _ []core.ImageAttachment, _ []core.FileAttachment) error {
	if s.onSend != nil {
		s.onSend(prompt, messageID)
	}
	return nil
}

func (s *fakeAppServerAgentSession) RespondPermission(string, core.PermissionResult) error {
	return nil
}
func (s *fakeAppServerAgentSession) Events() <-chan core.Event { return s.events }
func (s *fakeAppServerAgentSession) CurrentSessionID() string  { return s.id }
func (s *fakeAppServerAgentSession) Alive() bool               { return s.alive }
func (s *fakeAppServerAgentSession) GetWorkDir() string        { return s.workDir }
func (s *fakeAppServerAgentSession) Close() error {
	if s.alive {
		s.alive = false
		close(s.events)
	}
	return nil
}
