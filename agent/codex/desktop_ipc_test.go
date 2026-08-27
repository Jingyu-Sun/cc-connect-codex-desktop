package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDesktopIPCStartTurnUsesDesktopFollowerProtocol(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()

	sender := &desktopIPCTurnSender{
		requestTimeout: time.Second,
		dialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientConn, nil
		},
	}
	serverDone := make(chan error, 1)
	go func() {
		initialize, err := readDesktopIPCFrame(serverConn)
		if err != nil {
			serverDone <- err
			return
		}
		if initialize.Type != "request" || initialize.Method != "initialize" || initialize.SourceClientID != "initializing-client" || initialize.Version != 1 {
			serverDone <- errors.New("invalid initialize envelope")
			return
		}
		initializeParams, _ := json.Marshal(initialize.Params)
		if !strings.Contains(string(initializeParams), `"clientType":"cc-connect-bridge"`) {
			serverDone <- errors.New("initialize clientType is missing")
			return
		}
		if err := writeDesktopIPCFrame(serverConn, desktopIPCEnvelope{
			Type:       "response",
			RequestID:  initialize.RequestID,
			ResultType: "success",
			Result:     json.RawMessage(`{"clientId":"ipc-client-1"}`),
		}); err != nil {
			serverDone <- err
			return
		}

		startTurn, err := readDesktopIPCFrame(serverConn)
		if err != nil {
			serverDone <- err
			return
		}
		if startTurn.Type != "request" || startTurn.Method != "thread-follower-start-turn" || startTurn.SourceClientID != "ipc-client-1" || startTurn.Version != 1 {
			serverDone <- errors.New("invalid follower start-turn envelope")
			return
		}
		params, _ := json.Marshal(startTurn.Params)
		payload := string(params)
		for _, want := range []string{
			`"conversationId":"thread-123"`,
			`"senderRequestId":"feishu-message-123"`,
			`"threadId":"thread-123"`,
			`"type":"text"`,
			`"text":"Hello Codex"`,
			`"text_elements":[]`,
		} {
			if !strings.Contains(payload, want) {
				serverDone <- errors.New("missing follower payload field: " + want)
				return
			}
		}
		serverDone <- writeDesktopIPCFrame(serverConn, desktopIPCEnvelope{
			Type:       "response",
			RequestID:  startTurn.RequestID,
			ResultType: "success",
			Result:     json.RawMessage(`{"result":{"turn":{"id":"turn-1"}}}`),
		})
	}()

	turnID, err := sender.StartTurn(context.Background(), codexDesktopTurnRequest{
		ThreadID:        "thread-123",
		Prompt:          "Hello Codex",
		SenderRequestID: "feishu-message-123",
	})
	if err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	if turnID != "turn-1" {
		t.Fatalf("turn ID = %q, want turn-1", turnID)
	}
	if err := <-serverDone; err != nil {
		t.Fatalf("fake Desktop IPC server: %v", err)
	}
}

func TestDesktopIPCStartTurnClassifiesNoOwnerForSafeRemount(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()
	sender := &desktopIPCTurnSender{
		requestTimeout: time.Second,
		dialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientConn, nil
		},
	}
	go func() {
		initialize, _ := readDesktopIPCFrame(serverConn)
		_ = writeDesktopIPCFrame(serverConn, desktopIPCEnvelope{
			Type: "response", RequestID: initialize.RequestID, ResultType: "success",
			Result: json.RawMessage(`{"clientId":"ipc-client-2"}`),
		})
		startTurn, _ := readDesktopIPCFrame(serverConn)
		_ = writeDesktopIPCFrame(serverConn, desktopIPCEnvelope{
			Type: "response", RequestID: startTurn.RequestID, ResultType: "error",
			Error: json.RawMessage(`"no-client-found: no Codex IPC client can handle this request"`),
		})
	}()

	_, err := sender.StartTurn(context.Background(), codexDesktopTurnRequest{
		ThreadID: "thread-without-owner", Prompt: "hello", SenderRequestID: "message-1",
	})
	if !isDesktopIPCNoClientError(err) {
		t.Fatalf("error = %v, want desktopIPCNoClientError", err)
	}
}

func TestDesktopIPCSocketCandidatesPreferCodexHome(t *testing.T) {
	candidates := desktopIPCSocketCandidates("/custom/codex-home")
	if len(candidates) != 2 {
		t.Fatalf("candidates = %#v, want current and legacy paths", candidates)
	}
	if candidates[0] != "/custom/codex-home/ipc/ipc.sock" {
		t.Fatalf("first candidate = %q", candidates[0])
	}
	if !strings.Contains(candidates[1], "codex-ipc") || !strings.HasSuffix(candidates[1], ".sock") {
		t.Fatalf("legacy candidate = %q", candidates[1])
	}
}

func TestDesktopIPCRealInitialize(t *testing.T) {
	if os.Getenv("CC_CONNECT_TEST_DESKTOP_IPC") != "1" {
		t.Skip("set CC_CONNECT_TEST_DESKTOP_IPC=1 to probe the local Codex Desktop IPC bus")
	}
	sender := newCodexDesktopIPCTurnSender("").(*desktopIPCTurnSender)
	conn, socketPath, err := sender.connect(context.Background())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close()
	clientID, err := sender.initialize(context.Background(), conn)
	if err != nil {
		t.Fatalf("initialize %s: %v", socketPath, err)
	}
	if clientID == "" {
		t.Fatal("Desktop IPC returned an empty client id")
	}
	t.Logf("initialized Codex Desktop IPC at %s as %s", socketPath, clientID)
}
