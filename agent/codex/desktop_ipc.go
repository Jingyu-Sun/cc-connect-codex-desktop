package codex

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	desktopIPCFrameHeaderBytes = 4
	desktopIPCMaxFrameBytes    = 256 * 1024 * 1024
	desktopIPCRequestTimeout   = 10 * time.Second

	desktopIPCInitializeMethod = "initialize"
	desktopIPCStartTurnMethod  = "thread-follower-start-turn"
)

var desktopIPCMethodVersions = map[string]int{
	desktopIPCInitializeMethod: 1,
	desktopIPCStartTurnMethod:  1,
}

type codexDesktopTurnRequest struct {
	ThreadID        string
	Prompt          string
	SenderRequestID string
}

type codexDesktopTurnSender interface {
	StartTurn(ctx context.Context, request codexDesktopTurnRequest) (string, error)
}

type desktopIPCDialContext func(ctx context.Context, network, address string) (net.Conn, error)

// desktopIPCTurnSender uses Codex Desktop's local IPC follower route. A fresh
// connection is used for each turn: cc-connect reads replies from the rollout
// file and therefore does not need to retain Desktop's high-volume state
// broadcasts between sends.
type desktopIPCTurnSender struct {
	codexHome      string
	requestTimeout time.Duration
	dialContext    desktopIPCDialContext
	mu             sync.Mutex
}

func newCodexDesktopIPCTurnSender(codexHome string) codexDesktopTurnSender {
	dialer := &net.Dialer{}
	return &desktopIPCTurnSender{
		codexHome:      strings.TrimSpace(codexHome),
		requestTimeout: desktopIPCRequestTimeout,
		dialContext:    dialer.DialContext,
	}
}

func (s *desktopIPCTurnSender) StartTurn(ctx context.Context, request codexDesktopTurnRequest) (string, error) {
	threadID := strings.TrimSpace(request.ThreadID)
	if threadID == "" {
		return "", errors.New("Codex Desktop IPC chat id is empty")
	}
	prompt := request.Prompt
	if strings.TrimSpace(prompt) == "" {
		return "", errors.New("Codex Desktop IPC message is empty")
	}
	senderRequestID := strings.TrimSpace(request.SenderRequestID)
	if senderRequestID == "" {
		senderRequestID = uuid.NewString()
	}

	// A single session serializes sends already, but keep the transport safe if
	// it is reused directly by tests or future session implementations.
	s.mu.Lock()
	defer s.mu.Unlock()

	conn, socketPath, err := s.connect(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	clientID, err := s.initialize(ctx, conn)
	if err != nil {
		return "", fmt.Errorf("initialize Codex Desktop IPC at %s: %w", socketPath, err)
	}

	turnStartParams := map[string]any{
		"threadId": threadID,
		"input": []map[string]any{{
			"type":          "text",
			"text":          prompt,
			"text_elements": []any{},
		}},
	}
	params := map[string]any{
		"conversationId":  threadID,
		"senderRequestId": senderRequestID,
		"turnStartParams": turnStartParams,
	}
	result, err := s.request(ctx, conn, clientID, desktopIPCStartTurnMethod, params)
	if err != nil {
		return "", fmt.Errorf("continue Codex Desktop chat %s through IPC: %w", threadID, err)
	}
	var started struct {
		TurnID string `json:"turnId"`
		Turn   struct {
			ID string `json:"id"`
		} `json:"turn"`
		Result struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		} `json:"result"`
	}
	if err := json.Unmarshal(result, &started); err != nil {
		return "", fmt.Errorf("decode Codex Desktop start-turn response after delivery: %w", err)
	}
	turnID := strings.TrimSpace(started.TurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(started.Turn.ID)
	}
	if turnID == "" {
		turnID = strings.TrimSpace(started.Result.Turn.ID)
	}
	if turnID == "" {
		return "", errors.New("Codex Desktop accepted the turn but returned no turn ID")
	}
	return turnID, nil
}

func (s *desktopIPCTurnSender) connect(ctx context.Context) (net.Conn, string, error) {
	var failures []string
	for _, socketPath := range desktopIPCSocketCandidates(s.codexHome) {
		conn, err := s.dialContext(ctx, "unix", socketPath)
		if err == nil {
			return conn, socketPath, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", socketPath, err))
	}
	return nil, "", fmt.Errorf("connect to Codex Desktop IPC (is Codex Desktop running?): %s", strings.Join(failures, "; "))
}

func (s *desktopIPCTurnSender) initialize(ctx context.Context, conn net.Conn) (string, error) {
	result, err := s.request(ctx, conn, "", desktopIPCInitializeMethod, map[string]any{
		"clientType": "cc-connect-bridge",
	})
	if err != nil {
		return "", err
	}
	var initialized struct {
		ClientID string `json:"clientId"`
	}
	if err := json.Unmarshal(result, &initialized); err != nil {
		return "", fmt.Errorf("decode initialize response: %w", err)
	}
	initialized.ClientID = strings.TrimSpace(initialized.ClientID)
	if initialized.ClientID == "" {
		return "", errors.New("initialize response has no client id")
	}
	return initialized.ClientID, nil
}

func (s *desktopIPCTurnSender) request(ctx context.Context, conn net.Conn, clientID, method string, params any) (json.RawMessage, error) {
	requestID := "cc-connect-" + uuid.NewString()
	version := desktopIPCMethodVersions[method]
	if version == 0 {
		version = 1
	}
	sourceClientID := strings.TrimSpace(clientID)
	if method == desktopIPCInitializeMethod {
		sourceClientID = "initializing-client"
	} else if sourceClientID == "" {
		sourceClientID = "cc-connect-bridge"
	}

	envelope := desktopIPCEnvelope{
		Type:           "request",
		RequestID:      requestID,
		SourceClientID: sourceClientID,
		Version:        version,
		Method:         method,
		Params:         params,
	}
	deadline := time.Now().Add(s.requestTimeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fmt.Errorf("set IPC request deadline: %w", err)
	}
	if err := writeDesktopIPCFrame(conn, envelope); err != nil {
		return nil, fmt.Errorf("write IPC request %s: %w", method, err)
	}

	for {
		response, err := readDesktopIPCFrame(conn)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				return nil, fmt.Errorf("IPC request %s timed out after delivery; it was not retried to avoid a duplicate Codex turn", method)
			}
			return nil, fmt.Errorf("read IPC response for %s after delivery: %w", method, err)
		}

		switch response.Type {
		case "client-discovery-request":
			if err := writeDesktopIPCFrame(conn, desktopIPCEnvelope{
				Type:      "client-discovery-response",
				RequestID: response.RequestID,
				Response: map[string]any{
					"canHandle": false,
				},
			}); err != nil {
				return nil, fmt.Errorf("answer Codex Desktop IPC discovery: %w", err)
			}
		case "response":
			if response.RequestID != requestID {
				continue
			}
			if response.ResultType == "error" {
				message := desktopIPCErrorMessage(response.Error)
				if message == "" {
					message = "Codex Desktop IPC request failed: " + method
				}
				if desktopIPCNoClientMessage(message) {
					return nil, &desktopIPCNoClientError{message: message}
				}
				return nil, errors.New(message)
			}
			if len(response.Result) == 0 {
				return json.RawMessage("null"), nil
			}
			return response.Result, nil
		}
	}
}

type desktopIPCEnvelope struct {
	Type           string          `json:"type"`
	RequestID      string          `json:"requestId,omitempty"`
	SourceClientID string          `json:"sourceClientId,omitempty"`
	Version        int             `json:"version,omitempty"`
	Method         string          `json:"method,omitempty"`
	Params         any             `json:"params,omitempty"`
	ResultType     string          `json:"resultType,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	Error          json.RawMessage `json:"error,omitempty"`
	Response       any             `json:"response,omitempty"`
}

type desktopIPCNoClientError struct {
	message string
}

func (e *desktopIPCNoClientError) Error() string { return e.message }

func isDesktopIPCNoClientError(err error) bool {
	var target *desktopIPCNoClientError
	return errors.As(err, &target)
}

func desktopIPCNoClientMessage(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "no-client-found") || strings.Contains(lower, "no codex ipc client can handle")
}

func desktopIPCErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var message string
	if json.Unmarshal(raw, &message) == nil {
		return strings.TrimSpace(message)
	}
	var object struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &object) == nil && strings.TrimSpace(object.Message) != "" {
		return strings.TrimSpace(object.Message)
	}
	return strings.TrimSpace(string(raw))
}

func desktopIPCSocketCandidates(codexHome string) []string {
	home := strings.TrimSpace(codexHome)
	if home == "" {
		if configured := strings.TrimSpace(os.Getenv("CODEX_HOME")); configured != "" {
			home = configured
		} else if userHome, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(userHome, ".codex")
		}
	}
	candidates := make([]string, 0, 2)
	if home != "" {
		candidates = append(candidates, filepath.Join(home, "ipc", "ipc.sock"))
	}
	uid := "0"
	if currentUser, err := user.Current(); err == nil && strings.TrimSpace(currentUser.Uid) != "" {
		uid = strings.TrimSpace(currentUser.Uid)
	}
	legacy := filepath.Join(os.TempDir(), "codex-ipc", "ipc-"+uid+".sock")
	for _, candidate := range candidates {
		if candidate == legacy {
			return candidates
		}
	}
	return append(candidates, legacy)
}

func writeDesktopIPCFrame(w io.Writer, envelope desktopIPCEnvelope) error {
	body, err := json.Marshal(envelope)
	if err != nil {
		return fmt.Errorf("encode IPC envelope: %w", err)
	}
	if len(body) > desktopIPCMaxFrameBytes {
		return fmt.Errorf("IPC frame is too large: %d bytes", len(body))
	}
	frame := make([]byte, desktopIPCFrameHeaderBytes+len(body))
	binary.LittleEndian.PutUint32(frame[:desktopIPCFrameHeaderBytes], uint32(len(body)))
	copy(frame[desktopIPCFrameHeaderBytes:], body)
	for len(frame) > 0 {
		written, err := w.Write(frame)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		frame = frame[written:]
	}
	return nil
}

func readDesktopIPCFrame(r io.Reader) (desktopIPCEnvelope, error) {
	var envelope desktopIPCEnvelope
	header := make([]byte, desktopIPCFrameHeaderBytes)
	if _, err := io.ReadFull(r, header); err != nil {
		return envelope, err
	}
	length := binary.LittleEndian.Uint32(header)
	if length > desktopIPCMaxFrameBytes {
		return envelope, fmt.Errorf("IPC frame exceeds %d bytes: %d", desktopIPCMaxFrameBytes, length)
	}
	body := make([]byte, int(length))
	if _, err := io.ReadFull(r, body); err != nil {
		return envelope, err
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return envelope, fmt.Errorf("decode IPC envelope: %w", err)
	}
	return envelope, nil
}
