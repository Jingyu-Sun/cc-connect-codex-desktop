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
)

type codexDesktopUI interface {
	OpenThread(ctx context.Context, threadID string) error
}

type desktopNewThreadFactory func(context.Context) (core.AgentSession, error)

type desktopSession struct {
	ctx        context.Context
	cancel     context.CancelFunc
	workDir    string
	codexHome  string
	store      codexDesktopThreadStore
	ui         codexDesktopUI
	turnSender codexDesktopTurnSender
	newThread  desktopNewThreadFactory

	events chan core.Event
	alive  atomic.Bool

	stateMu      sync.RWMutex
	threadID     string
	rolloutPath  string
	childSession core.AgentSession

	turnMu       sync.Mutex
	finalText    string
	finalEmitted bool

	sendMu    sync.Mutex
	watchMu   sync.Mutex
	watchStop context.CancelFunc
	watchDone chan struct{}
	tempMu    sync.Mutex
	tempPaths []string
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func newDesktopSession(ctx context.Context, workDir, resumeID, codexHome string, newThread desktopNewThreadFactory) (*desktopSession, error) {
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
		newThread,
	)
	if err == nil {
		s.codexHome = codexHome
	}
	return s, err
}

func newDesktopSessionWithDeps(ctx context.Context, workDir, resumeID string, store codexDesktopThreadStore, ui codexDesktopUI, turnSender codexDesktopTurnSender, newThread desktopNewThreadFactory) (*desktopSession, error) {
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
		newThread:  newThread,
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
		if _, err := rolloutFileSize(record.RolloutPath); err != nil {
			cancel()
			return nil, err
		}
		s.attach(record)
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
		return s.startNewThread(prompt, messageID)
	}

	s.stateMu.RLock()
	child := s.childSession
	rolloutPath := s.rolloutPath
	s.stateMu.RUnlock()
	if child != nil {
		return child.Send(prompt, messageID, nil, nil)
	}

	cursor, err := rolloutFileSize(rolloutPath)
	if err != nil {
		return err
	}
	request := codexDesktopTurnRequest{
		ThreadID:        threadID,
		Prompt:          prompt,
		SenderRequestID: strings.TrimSpace(messageID),
	}
	turnID, err := s.turnSender.StartTurn(s.ctx, request)
	if err != nil {
		// A no-handler response proves that no Desktop owner received the turn.
		// Reopen once to remount the conversation, then retry with the same
		// senderRequestId so Desktop can deduplicate it if ownership raced.
		if !isDesktopIPCNoClientError(err) {
			return fmt.Errorf("send through Codex Desktop IPC: %w", err)
		}
		if openErr := s.ui.OpenThread(s.ctx, threadID); openErr != nil {
			return fmt.Errorf("remount Codex Desktop chat after IPC owner was not found: %w", openErr)
		}
		turnID, err = s.turnSender.StartTurn(s.ctx, request)
		if err != nil {
			return fmt.Errorf("send through Codex Desktop IPC after remount: %w", err)
		}
	}
	s.startWatcher(rolloutPath, cursor, turnID)
	return nil
}

func (s *desktopSession) forwardChildEvents(child core.AgentSession) {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case event, ok := <-child.Events():
			if !ok {
				return
			}
			if event.Type == core.EventResult && event.SessionID == "" {
				event.SessionID = child.CurrentSessionID()
			}
			transitioned := event.Type == core.EventResult && event.Done && s.transitionChildToDesktop(child)
			s.emit(event)
			if transitioned {
				return
			}
		}
	}
}

func (s *desktopSession) transitionChildToDesktop(child core.AgentSession) bool {
	threadID := strings.TrimSpace(child.CurrentSessionID())
	if threadID == "" {
		return false
	}
	record, err := s.store.Lookup(s.ctx, threadID)
	if err != nil || strings.TrimSpace(record.RolloutPath) == "" {
		return false
	}
	s.stateMu.Lock()
	if s.childSession != child {
		s.stateMu.Unlock()
		return false
	}
	s.childSession = nil
	s.threadID = record.ID
	s.rolloutPath = record.RolloutPath
	if record.RootPath != "" {
		s.workDir = record.RootPath
	}
	s.stateMu.Unlock()
	_ = child.Close()
	return true
}

func (s *desktopSession) startNewThread(prompt, messageID string) error {
	if s.newThread == nil {
		return errors.New("Codex App Server new-chat factory is unavailable")
	}
	child, err := s.newThread(s.ctx)
	if err != nil {
		return fmt.Errorf("create Codex chat through App Server: %w", err)
	}
	threadID := strings.TrimSpace(child.CurrentSessionID())
	if threadID == "" {
		_ = child.Close()
		return errors.New("Codex App Server created a chat without an ID")
	}

	s.stateMu.Lock()
	s.threadID = threadID
	s.childSession = child
	if runtime, ok := child.(interface{ GetWorkDir() string }); ok {
		if childDir := strings.TrimSpace(runtime.GetWorkDir()); childDir != "" {
			s.workDir = childDir
		}
	}
	s.stateMu.Unlock()

	s.wg.Add(1)
	go s.forwardChildEvents(child)
	if err := child.Send(prompt, messageID, nil, nil); err != nil {
		_ = child.Close()
		s.stateMu.Lock()
		if s.childSession == child {
			s.childSession = nil
			s.threadID = ""
		}
		s.stateMu.Unlock()
		return fmt.Errorf("send first Codex App Server turn: %w", err)
	}
	return nil
}

func (s *desktopSession) stageAttachments(prompt, messageID string, images []core.ImageAttachment, files []core.FileAttachment) (string, error) {
	var paths []string
	if len(files) > 0 {
		filePaths := core.SaveFilesToDisk(s.workDir, messageID, files)
		for _, path := range filePaths {
			if err := secureTemporaryPath(path); err != nil {
				return "", err
			}
		}
		paths = append(paths, filePaths...)
		s.recordTemporaryPaths(filePaths)
	}
	if len(images) > 0 {
		imageDir := filepath.Join(s.workDir, ".cc-connect", "images")
		if err := os.MkdirAll(imageDir, 0o700); err != nil {
			return "", fmt.Errorf("create Codex Desktop image directory: %w", err)
		}
		if err := os.Chmod(imageDir, 0o700); err != nil {
			return "", fmt.Errorf("secure Codex Desktop image directory: %w", err)
		}
		for i, image := range images {
			name := fmt.Sprintf("desktop_%d_%d%s", time.Now().UnixMilli(), i, codexImageExt(image.MimeType))
			path := filepath.Join(imageDir, name)
			if err := os.WriteFile(path, image.Data, 0o600); err != nil {
				return "", fmt.Errorf("save Codex Desktop image: %w", err)
			}
			paths = append(paths, path)
			s.recordTemporaryPaths([]string{path})
		}
	}
	return core.AppendFileRefs(prompt, paths), nil
}

func (s *desktopSession) recordTemporaryPaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	s.tempMu.Lock()
	s.tempPaths = append(s.tempPaths, paths...)
	s.tempMu.Unlock()
}

func secureTemporaryPath(path string) error {
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("secure Codex temporary attachment %s: %w", path, err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("secure Codex temporary attachment directory %s: %w", filepath.Dir(path), err)
	}
	return nil
}

func (s *desktopSession) attach(record codexDesktopThread) {
	s.stateMu.Lock()
	s.threadID = record.ID
	s.rolloutPath = record.RolloutPath
	if record.RootPath != "" {
		s.workDir = record.RootPath
	}
	s.stateMu.Unlock()
}

func (s *desktopSession) startWatcher(path string, cursor int64, turnID string) {
	s.stopWatcher()
	watchCtx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	s.watchMu.Lock()
	s.watchStop = cancel
	s.watchDone = done
	s.watchMu.Unlock()
	s.wg.Add(1)
	go s.watchRollout(watchCtx, done, path, cursor, turnID)
}

func (s *desktopSession) stopWatcher() {
	s.watchMu.Lock()
	cancel := s.watchStop
	done := s.watchDone
	s.watchStop = nil
	s.watchDone = nil
	s.watchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *desktopSession) watchRollout(ctx context.Context, done chan struct{}, path string, cursor int64, turnID string) {
	defer s.wg.Done()
	defer close(done)
	ticker := time.NewTicker(desktopRolloutPollInterval)
	defer ticker.Stop()
	active := false
	for {
		var err error
		var completed bool
		cursor, completed, err = s.readRolloutTurn(path, cursor, turnID, &active)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.emit(core.Event{Type: core.EventError, Error: err})
		}
		if completed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *desktopSession) readRollout(path string, cursor int64) (int64, bool, error) {
	active := true
	return s.readRolloutTurn(path, cursor, "", &active)
}

func (s *desktopSession) readRolloutTurn(path string, cursor int64, expectedTurnID string, active *bool) (int64, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return cursor, false, err
	}
	defer f.Close()
	if info, statErr := f.Stat(); statErr == nil && info.Size() < cursor {
		cursor = 0
	}
	if _, err := f.Seek(cursor, io.SeekStart); err != nil {
		return cursor, false, fmt.Errorf("seek Codex Desktop conversation log: %w", err)
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		lineStart := cursor
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			cursor += int64(len(line))
			if s.handleRolloutLineForTurn(line, expectedTurnID, active) {
				return cursor, true, nil
			}
		} else {
			cursor = lineStart
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return cursor, false, nil
			}
			return cursor, false, fmt.Errorf("read Codex Desktop conversation log: %w", readErr)
		}
	}
}

func (s *desktopSession) handleRolloutLineForTurn(line []byte, expectedTurnID string, active *bool) bool {
	if expectedTurnID == "" {
		return s.handleRolloutLine(line)
	}
	var entry struct {
		Type    string `json:"type"`
		Payload struct {
			Type   string `json:"type"`
			TurnID string `json:"turn_id"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.Type != "event_msg" {
		return false
	}
	lineTurnID := strings.TrimSpace(entry.Payload.TurnID)
	if entry.Payload.Type == "task_started" {
		*active = lineTurnID == expectedTurnID
	}
	if !*active || (lineTurnID != "" && lineTurnID != expectedTurnID) {
		return false
	}
	return s.handleRolloutLine(line)
}

func (s *desktopSession) handleRolloutLine(line []byte) bool {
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
		return false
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
			return false
		}
		if entry.Payload.Phase == "commentary" {
			s.emit(core.Event{Type: core.EventThinking, Content: message})
			return false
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
		return true
	case "turn_aborted":
		reason := strings.TrimSpace(entry.Payload.Reason)
		if reason == "" {
			reason = "Codex Desktop turn was aborted"
		}
		s.emit(core.Event{Type: core.EventError, Error: errors.New(reason)})
		return true
	}
	return false
}

func (s *desktopSession) RespondPermission(requestID string, result core.PermissionResult) error {
	s.stateMu.RLock()
	child := s.childSession
	s.stateMu.RUnlock()
	if child != nil {
		return child.RespondPermission(requestID, result)
	}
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
		s.stopWatcher()
		s.stateMu.RLock()
		child := s.childSession
		s.stateMu.RUnlock()
		if child != nil {
			_ = child.Close()
		}
		s.wg.Wait()
		s.cleanupTemporaryPaths()
		close(s.events)
	})
	return nil
}

func (s *desktopSession) cleanupTemporaryPaths() {
	s.tempMu.Lock()
	paths := append([]string(nil), s.tempPaths...)
	s.tempPaths = nil
	s.tempMu.Unlock()
	cleanupCodexTemporaryPaths(paths)
}

func cleanupCodexTemporaryPaths(paths []string) {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		// Remove only empty directories that were part of cc-connect's
		// attachment staging hierarchy. Never recurse into user directories.
		dir := filepath.Dir(path)
		_ = os.Remove(dir)
		parent := filepath.Dir(dir)
		if filepath.Base(parent) == ".cc-connect" || filepath.Base(dir) == "images" {
			_ = os.Remove(parent)
		}
	}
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
