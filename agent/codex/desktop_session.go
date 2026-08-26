package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

const (
	desktopRolloutPollInterval = 250 * time.Millisecond
	desktopNewThreadTimeout    = 20 * time.Second
)

type codexDesktopUI interface {
	OpenThread(ctx context.Context, threadID string) error
	OpenNew(ctx context.Context, rootPath string) error
	Submit(ctx context.Context, prompt string, composerKnownEmpty bool) error
}

type desktopSession struct {
	ctx        context.Context
	cancel     context.CancelFunc
	workDir    string
	codexHome  string
	store      codexDesktopThreadStore
	ui         codexDesktopUI
	turnSender codexDesktopTurnSender

	events chan core.Event
	alive  atomic.Bool

	stateMu     sync.RWMutex
	threadID    string
	rolloutPath string
	watching    bool

	turnMu       sync.Mutex
	finalText    string
	finalEmitted bool

	sendMu    sync.Mutex
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func newDesktopSession(ctx context.Context, workDir, resumeID, codexHome string) (*desktopSession, error) {
	ui, err := newCodexDesktopUI()
	if err != nil {
		return nil, err
	}
	s, err := newDesktopSessionWithDeps(
		ctx,
		workDir,
		resumeID,
		newCodexDesktopThreadStore(codexHome),
		ui,
		newCodexDesktopIPCTurnSender(codexHome),
	)
	if err == nil {
		s.codexHome = codexHome
	}
	return s, err
}

func newDesktopSessionWithDeps(ctx context.Context, workDir, resumeID string, store codexDesktopThreadStore, ui codexDesktopUI, turnSender codexDesktopTurnSender) (*desktopSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)
	if turnSender == nil {
		cancel()
		return nil, errors.New("Codex Desktop IPC turn sender is required")
	}
	s := &desktopSession{
		ctx:        sessionCtx,
		cancel:     cancel,
		workDir:    normalizeDesktopRoot(workDir),
		store:      store,
		ui:         ui,
		turnSender: turnSender,
		events:     make(chan core.Event, 128),
	}
	s.alive.Store(true)

	resumeID = strings.TrimSpace(resumeID)
	if resumeID != "" && resumeID != core.ContinueSession {
		record, err := store.Lookup(sessionCtx, resumeID)
		if err != nil {
			cancel()
			return nil, err
		}
		cursor, err := rolloutFileSize(record.RolloutPath)
		if err != nil {
			cancel()
			return nil, err
		}
		s.attach(record, cursor)
	}
	return s, nil
}

func (s *desktopSession) Send(prompt, messageID string, images []core.ImageAttachment, files []core.FileAttachment) error {
	if !s.alive.Load() {
		return errors.New("Codex Desktop session is closed")
	}
	prompt, err := s.stageAttachments(prompt, messageID, images, files)
	if err != nil {
		return err
	}
	if strings.TrimSpace(prompt) == "" {
		return errors.New("Codex Desktop message is empty")
	}

	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	threadID := s.CurrentSessionID()
	if threadID == "" {
		return s.startNewThread(prompt)
	}
	if err := s.ui.OpenThread(s.ctx, threadID); err != nil {
		return fmt.Errorf("open Codex Desktop chat: %w", err)
	}
	request := codexDesktopTurnRequest{
		ThreadID:        threadID,
		Prompt:          prompt,
		SenderRequestID: strings.TrimSpace(messageID),
	}
	if err := s.turnSender.StartTurn(s.ctx, request); err != nil {
		// A no-handler response proves that no Desktop owner received the turn.
		// Reopen once to remount the conversation, then retry with the same
		// senderRequestId so Desktop can deduplicate it if ownership raced.
		if !isDesktopIPCNoClientError(err) {
			return fmt.Errorf("send through Codex Desktop IPC: %w", err)
		}
		if openErr := s.ui.OpenThread(s.ctx, threadID); openErr != nil {
			return fmt.Errorf("remount Codex Desktop chat after IPC owner was not found: %w", openErr)
		}
		if retryErr := s.turnSender.StartTurn(s.ctx, request); retryErr != nil {
			return fmt.Errorf("send through Codex Desktop IPC after remount: %w", retryErr)
		}
	}
	return nil
}

func (s *desktopSession) startNewThread(prompt string) error {
	previous, err := s.store.VisibleIDs(s.ctx, s.workDir)
	if err != nil {
		return err
	}
	if err := s.ui.OpenNew(s.ctx, s.workDir); err != nil {
		return fmt.Errorf("open new Codex Desktop chat: %w", err)
	}
	// OpenNew creates a fresh composer specifically for this remote request. It
	// is therefore safe for the submitter to replace content staged by an
	// earlier submit attempt instead of treating that content as a user's draft.
	if err := s.ui.Submit(s.ctx, prompt, true); err != nil {
		return fmt.Errorf("send through Codex Desktop: %w", err)
	}

	deadline := time.NewTimer(desktopNewThreadTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(desktopRolloutPollInterval)
	defer ticker.Stop()
	for {
		record, findErr := s.store.FindNew(s.ctx, s.workDir, previous)
		if findErr == nil {
			s.attach(record, 0)
			return nil
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-deadline.C:
			return errors.New("Codex Desktop created no new chat after submitting the message")
		case <-ticker.C:
		}
	}
}

func (s *desktopSession) stageAttachments(prompt, messageID string, images []core.ImageAttachment, files []core.FileAttachment) (string, error) {
	var paths []string
	if len(files) > 0 {
		paths = append(paths, core.SaveFilesToDisk(s.workDir, messageID, files)...)
	}
	if len(images) > 0 {
		imageDir := filepath.Join(s.workDir, ".cc-connect", "images")
		if err := os.MkdirAll(imageDir, 0o755); err != nil {
			return "", fmt.Errorf("create Codex Desktop image directory: %w", err)
		}
		for i, image := range images {
			name := fmt.Sprintf("desktop_%d_%d%s", time.Now().UnixMilli(), i, codexImageExt(image.MimeType))
			path := filepath.Join(imageDir, name)
			if err := os.WriteFile(path, image.Data, 0o644); err != nil {
				return "", fmt.Errorf("save Codex Desktop image: %w", err)
			}
			paths = append(paths, path)
		}
	}
	return core.AppendFileRefs(prompt, paths), nil
}

func (s *desktopSession) attach(record codexDesktopThread, cursor int64) {
	s.stateMu.Lock()
	s.threadID = record.ID
	s.rolloutPath = record.RolloutPath
	if record.RootPath != "" {
		s.workDir = record.RootPath
	}
	if s.watching {
		s.stateMu.Unlock()
		return
	}
	s.watching = true
	s.stateMu.Unlock()

	s.wg.Add(1)
	go s.watchRollout(record.RolloutPath, cursor)
}

func (s *desktopSession) watchRollout(path string, cursor int64) {
	defer s.wg.Done()
	ticker := time.NewTicker(desktopRolloutPollInterval)
	defer ticker.Stop()
	for {
		var err error
		cursor, err = s.readRollout(path, cursor)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.emit(core.Event{Type: core.EventError, Error: err})
		}
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *desktopSession) readRollout(path string, cursor int64) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return cursor, err
	}
	defer f.Close()
	if info, statErr := f.Stat(); statErr == nil && info.Size() < cursor {
		cursor = 0
	}
	if _, err := f.Seek(cursor, io.SeekStart); err != nil {
		return cursor, fmt.Errorf("seek Codex Desktop conversation log: %w", err)
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		lineStart := cursor
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			cursor += int64(len(line))
			s.handleRolloutLine(line)
		} else {
			cursor = lineStart
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return cursor, nil
			}
			return cursor, fmt.Errorf("read Codex Desktop conversation log: %w", readErr)
		}
	}
}

func (s *desktopSession) handleRolloutLine(line []byte) {
	var entry struct {
		Type    string `json:"type"`
		Payload struct {
			Type             string `json:"type"`
			Message          string `json:"message"`
			Phase            string `json:"phase"`
			LastAgentMessage string `json:"last_agent_message"`
			Reason           string `json:"reason"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &entry); err != nil || entry.Type != "event_msg" {
		return
	}
	switch entry.Payload.Type {
	case "task_started":
		s.turnMu.Lock()
		s.finalText = ""
		s.finalEmitted = false
		s.turnMu.Unlock()
	case "agent_message":
		message := strings.TrimSpace(entry.Payload.Message)
		if message == "" {
			return
		}
		if entry.Payload.Phase == "commentary" {
			s.emit(core.Event{Type: core.EventThinking, Content: message})
			return
		}
		s.turnMu.Lock()
		s.finalText = message
		if !s.finalEmitted {
			s.finalEmitted = true
			s.emit(core.Event{Type: core.EventText, Content: message})
		}
		s.turnMu.Unlock()
	case "task_complete":
		message := strings.TrimSpace(entry.Payload.LastAgentMessage)
		s.turnMu.Lock()
		if !s.finalEmitted && message != "" {
			s.finalText = message
			s.finalEmitted = true
			s.emit(core.Event{Type: core.EventText, Content: message})
		}
		s.turnMu.Unlock()
		s.emit(core.Event{Type: core.EventResult, SessionID: s.CurrentSessionID(), Done: true})
	case "turn_aborted":
		reason := strings.TrimSpace(entry.Payload.Reason)
		if reason == "" {
			reason = "Codex Desktop turn was aborted"
		}
		s.emit(core.Event{Type: core.EventError, Error: errors.New(reason)})
	}
}

func (s *desktopSession) RespondPermission(string, core.PermissionResult) error {
	return fmt.Errorf("Codex Desktop permission prompts must be handled in the Desktop app: %w", core.ErrNotSupported)
}

func (s *desktopSession) Events() <-chan core.Event { return s.events }

func (s *desktopSession) CurrentSessionID() string {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.threadID
}

func (s *desktopSession) Alive() bool { return s.alive.Load() }

func (s *desktopSession) GetWorkDir() string {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.workDir
}

func (s *desktopSession) Close() error {
	s.closeOnce.Do(func() {
		s.alive.Store(false)
		s.cancel()
		s.wg.Wait()
		close(s.events)
	})
	return nil
}

func (s *desktopSession) emit(event core.Event) {
	select {
	case s.events <- event:
	case <-s.ctx.Done():
	}
}

func rolloutFileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("read Codex Desktop conversation log %s: %w", path, err)
	}
	if info.IsDir() {
		return 0, fmt.Errorf("Codex Desktop conversation log is a directory: %s", path)
	}
	return info.Size(), nil
}
