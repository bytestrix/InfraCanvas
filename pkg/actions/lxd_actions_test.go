package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// ── Fake LXD HTTP transport ──────────────────────────────────────────────────

type fakeLXDTransport struct {
	fn func(*http.Request) (*http.Response, error)
}

func (f fakeLXDTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f.fn(r) }

func lxdTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newLXDActionTestExecutor(t *testing.T, fn func(*http.Request) (*http.Response, error)) *LXDExecutor {
	t.Helper()
	return &LXDExecutor{
		client:       &http.Client{Transport: fakeLXDTransport{fn: fn}},
		controlConns: map[string]*websocket.Conn{},
	}
}

func lxdSyncResponse(extra string) *http.Response {
	return lxdTestResponse(http.StatusOK, `{"type":"sync","status_code":200,"metadata":{}`+extra+`}`)
}

// ── doJSON ────────────────────────────────────────────────────────────────────

func TestLXDDoJSONTableDriven(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       interface{}
		response   *http.Response
		transport  error
		wantErr    string
		wantMethod string
		wantPath   string
		wantHeader bool
	}{
		{
			name: "success", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(200, `{"type":"sync","status_code":200,"metadata":{"x":1}}`),
			wantMethod: http.MethodGet, wantPath: "http://lxd/1.0",
		},
		{
			name: "post sets json header", method: http.MethodPost, path: "/1.0/instances/c/exec",
			body: map[string]string{"a": "b"}, response: lxdSyncResponse(""),
			wantMethod: http.MethodPost, wantPath: "http://lxd/1.0/instances/c/exec", wantHeader: true,
		},
		{
			name: "transport error", method: http.MethodGet, path: "/1.0",
			transport: errors.New("dial failed"), wantErr: "dial failed",
		},
		{
			name: "status with body", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(400, "bad request"), wantErr: "status 400: bad request",
		},
		{
			name: "status without body", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(500, ""), wantErr: "status 500",
		},
		{
			name: "invalid json", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(200, "{not json"), wantErr: "invalid character",
		},
		{
			name: "envelope error field", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(200, `{"type":"error","error":"boom"}`), wantErr: "boom",
		},
		{
			name: "envelope nonzero status", method: http.MethodGet, path: "/1.0",
			response: lxdTestResponse(200, `{"type":"sync","status_code":400}`), wantErr: "lxd api sync (status_code=400)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath string
			var gotHeader bool
			l := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
				gotMethod, gotPath = r.Method, r.URL.String()
				gotHeader = r.Header.Get("Content-Type") == "application/json"
				if tt.transport != nil {
					return nil, tt.transport
				}
				return tt.response, nil
			})
			out := &map[string]interface{}{}
			err := l.doJSON(context.Background(), tt.method, tt.path, tt.body, out)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("doJSON() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("doJSON() error = %v", err)
			}
			if gotMethod != tt.wantMethod || gotPath != tt.wantPath || gotHeader != tt.wantHeader {
				t.Errorf("request = (%s, %s, header=%v)", gotMethod, gotPath, gotHeader)
			}
		})
	}

	t.Run("marshal error", func(t *testing.T) {
		l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
			t.Fatal("transport should not be called")
			return nil, nil
		})
		if err := l.doJSON(context.Background(), http.MethodPost, "/1.0", make(chan int), nil); err == nil {
			t.Fatal("expected marshal error")
		}
	})

	t.Run("invalid method", func(t *testing.T) {
		l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
			t.Fatal("transport should not be called")
			return nil, nil
		})
		if err := l.doJSON(context.Background(), "BAD METHOD", "/1.0", nil, nil); err == nil {
			t.Fatal("expected request construction error")
		}
	})
}

// ── state changes ────────────────────────────────────────────────────────────

func TestLXDActionValidateAndExecuteStateChanges(t *testing.T) {
	l := &LXDExecutor{}
	if err := l.ValidateAction(&Action{Target: ActionTarget{EntityID: "c"}}); err != nil {
		t.Fatalf("ValidateAction() = %v", err)
	}
	if err := l.ValidateAction(&Action{}); err == nil {
		t.Fatal("expected error for empty entity ID")
	}

	tests := []struct {
		name          string
		typ           ActionType
		wantAction    string
		wantMsg       string
		operationResp string
		wantErr       bool
	}{
		{name: "restart", typ: ActionRestartContainer, wantAction: "restart", wantMsg: "Successfully restarted container web"},
		{name: "stop", typ: ActionStopContainer, wantAction: "stop", wantMsg: "Successfully stopped container web"},
		{name: "start", typ: ActionStartContainer, wantAction: "start", wantMsg: "Successfully started container web"},
		{name: "with operation", typ: ActionRestartContainer, wantAction: "restart", wantMsg: "Successfully restarted container web", operationResp: `,"operation":"/1.0/operations/op-1"`},
		{name: "operation failure", typ: ActionRestartContainer, wantAction: "restart", wantMsg: "Failed to restart container web", operationResp: `,"operation":"/1.0/operations/op-1"`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotBody map[string]interface{}
			var waitCalled bool
			l := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/wait") {
					waitCalled = true
					if strings.Contains(tt.name, "failure") {
						return lxdTestResponse(200, `{"type":"sync","status_code":200,"error":"operation failed"}`), nil
					}
					return lxdSyncResponse(""), nil
				}
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Errorf("decode body: %v", err)
				}
				if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/1.0/instances/web/state") {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				return lxdTestResponse(200, `{"type":"sync","status_code":200`+tt.operationResp+`,"metadata":{}}`), nil
			})

			r, err := l.ExecuteAction(context.Background(), &Action{Type: tt.typ, Target: ActionTarget{EntityID: "web"}})
			if (err != nil) != tt.wantErr || r.Success == tt.wantErr || r.Message != tt.wantMsg {
				t.Fatalf("ExecuteAction() = (%#v, %v)", r, err)
			}
			if gotBody["action"] != tt.wantAction || gotBody["timeout"] != float64(30) {
				t.Errorf("body = %#v", gotBody)
			}
			wantForce := tt.wantAction != "start"
			if gotBody["force"] != wantForce {
				t.Errorf("force = %v, want %v", gotBody["force"], wantForce)
			}
			if tt.operationResp != "" && !waitCalled {
				t.Error("expected operation wait")
			}
		})
	}

	t.Run("unsupported", func(t *testing.T) {
		l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
			t.Fatal("transport should not be called")
			return nil, nil
		})
		r, err := l.ExecuteAction(context.Background(), &Action{Type: ActionType("nope"), Target: ActionTarget{EntityID: "web"}})
		if err == nil || r.Success || r.Message != "Unsupported action type" {
			t.Fatalf("ExecuteAction() = (%#v, %v)", r, err)
		}
	})

	t.Run("state request failure", func(t *testing.T) {
		l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
			return lxdTestResponse(500, "daemon down"), nil
		})
		r, err := l.changeState(context.Background(), "web", "stop", time.Now())
		if err == nil || r.Success || !strings.Contains(r.Message, "Failed to stop container web") {
			t.Fatalf("changeState() = (%#v, %v)", r, err)
		}
	})
}

func TestLXDWaitOperation(t *testing.T) {
	l := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/1.0/operations/op/wait") || r.URL.Query().Get("timeout") != "12" {
			t.Errorf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		return lxdSyncResponse(""), nil
	})
	if err := l.waitOperation(context.Background(), "/1.0/operations/op/", 12); err != nil {
		t.Fatalf("waitOperation() = %v", err)
	}

	bad := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
		return lxdTestResponse(200, `{"error":"failed"}`), nil
	})
	if err := bad.waitOperation(context.Background(), "/1.0/operations/op", 5); err == nil || err.Error() != "failed" {
		t.Fatalf("waitOperation() = %v", err)
	}

	transportErr := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	})
	if err := transportErr.waitOperation(context.Background(), "/1.0/operations/op", 5); err == nil {
		t.Fatal("expected transport error")
	}
}

// ── WebSockets ───────────────────────────────────────────────────────────────

func startActionEchoWebsocketServer(t *testing.T, unixSocket string) string {
	t.Helper()
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			msgType, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(msgType, msg); err != nil {
				return
			}
		}
	})

	if unixSocket != "" {
		listener, err := net.Listen("unix", unixSocket)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		server := &http.Server{Handler: handler}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
		return "http://unix"
	}

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func dialActionWebsocket(t *testing.T, wsURL string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestLXDWSStreamConn(t *testing.T) {
	wsBase := startActionEchoWebsocketServer(t, "")
	conn := dialActionWebsocket(t, wsBase)
	c := &lxdWSStreamConn{ws: conn}
	defer c.Close()

	payload := []byte("hello-over-websocket")
	n, err := c.Write(payload)
	if err != nil || n != len(payload) {
		t.Fatalf("Write() = (%d, %v)", n, err)
	}
	buf := make([]byte, 128)
	n, err = c.Read(buf)
	if err != nil || string(buf[:n]) != string(payload) {
		t.Fatalf("Read() = (%q, %v)", buf[:n], err)
	}
	// A second read exercises the NextReader loop after the first message is
	// fully consumed.
	if _, err := c.Write([]byte("second")); err != nil {
		t.Fatal(err)
	}
	n, err = c.Read(buf)
	if err != nil || string(buf[:n]) != "second" {
		t.Fatalf("second Read() = (%q, %v)", buf[:n], err)
	}

	if c.LocalAddr() == nil || c.RemoteAddr() == nil {
		t.Error("addresses must be non-nil")
	}
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Errorf("SetDeadline() = %v", err)
	}
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Errorf("SetReadDeadline() = %v", err)
	}
	if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		t.Errorf("SetWriteDeadline() = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
}

func TestLXDExecCreateResizeAndClose(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lxd.sock")
	startActionEchoWebsocketServer(t, socket)

	var gotBody map[string]interface{}
	l := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/1.0/instances/web/exec") {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		return lxdTestResponse(200, `{"type":"sync","status_code":200,"operation":"/1.0/operations/op-123","metadata":{"fds":{"0":"data-secret","control":"control-secret"}}}`), nil
	})
	l.socketPath = socket

	sess, err := l.ExecCreate(context.Background(), "web", []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("ExecCreate() = %v", err)
	}
	if sess.ExecID != "op-123" {
		t.Fatalf("ExecID = %q", sess.ExecID)
	}
	defer sess.Attach.Close()

	cmd, _ := gotBody["command"].([]interface{})
	if len(cmd) != 1 || cmd[0] != "/bin/sh" || gotBody["interactive"] != true || gotBody["wait-for-websocket"] != true {
		t.Errorf("body = %#v", gotBody)
	}
	env, _ := gotBody["environment"].(map[string]interface{})
	if env["TERM"] != "xterm-256color" {
		t.Errorf("environment = %#v", env)
	}

	if err := l.ExecResize(context.Background(), sess.ExecID, 24, 80); err != nil {
		t.Fatalf("ExecResize() = %v", err)
	}
	l.CloseExec(sess.ExecID)
	l.mu.Lock()
	_, stillPresent := l.controlConns[sess.ExecID]
	l.mu.Unlock()
	if stillPresent {
		t.Error("CloseExec left control connection in map")
	}
	l.CloseExec("unknown") // must be a no-op
}

func TestLXDExecCreateErrorPaths(t *testing.T) {
	tests := []struct {
		name     string
		response string
		wantErr  string
	}{
		{name: "missing operation", response: `{"type":"sync","status_code":200,"metadata":{}}`, wantErr: "missing operation id"},
		{name: "bad metadata", response: `{"type":"sync","status_code":200,"operation":"/1.0/operations/op","metadata":"bad"}`, wantErr: "decode metadata"},
		{name: "missing secret", response: `{"type":"sync","status_code":200,"operation":"/1.0/operations/op","metadata":{"fds":{"control":"c"}}}`, wantErr: "missing websocket secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.response
			l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
				return lxdTestResponse(200, body), nil
			})
			if _, err := l.ExecCreate(context.Background(), "web", nil); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ExecCreate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}

	t.Run("attach failure", func(t *testing.T) {
		l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) {
			return lxdTestResponse(200, `{"type":"sync","status_code":200,"operation":"/1.0/operations/op","metadata":{"fds":{"0":"data-secret"}}}`), nil
		})
		l.socketPath = filepath.Join(t.TempDir(), "missing.sock")
		if _, err := l.ExecCreate(context.Background(), "web", nil); err == nil || !strings.Contains(err.Error(), "exec attach") {
			t.Fatalf("ExecCreate() error = %v", err)
		}
	})

	t.Run("default command", func(t *testing.T) {
		var gotBody map[string]interface{}
		l := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			return lxdTestResponse(200, `{"type":"sync","status_code":200,"operation":"/1.0/operations/op","metadata":{"fds":{"0":"data-secret"}}}`), nil
		})
		l.socketPath = filepath.Join(t.TempDir(), "missing.sock")
		_, _ = l.ExecCreate(context.Background(), "web", nil)
		cmd, _ := gotBody["command"].([]interface{})
		if len(cmd) != 1 || cmd[0] != "/bin/sh" {
			t.Errorf("default command = %#v", gotBody["command"])
		}
	})
}

func TestLXDExecResizeErrors(t *testing.T) {
	l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) { return nil, nil })
	if err := l.ExecResize(context.Background(), "", 10, 10); err == nil || !strings.Contains(err.Error(), "exec id is required") {
		t.Fatalf("ExecResize(empty) = %v", err)
	}
	if err := l.ExecResize(context.Background(), "unknown", 10, 10); err == nil || !strings.Contains(err.Error(), "control channel not available") {
		t.Fatalf("ExecResize(unknown) = %v", err)
	}

	// A closed control websocket makes WriteJSON fail.
	wsBase := startActionEchoWebsocketServer(t, "")
	conn := dialActionWebsocket(t, wsBase)
	_ = conn.Close()
	l.controlConns["closed"] = conn
	if err := l.ExecResize(context.Background(), "closed", 10, 10); err == nil {
		t.Fatal("expected write error on closed control websocket")
	}
}

func TestLXDDialWebsocketError(t *testing.T) {
	l := newLXDActionTestExecutor(t, func(*http.Request) (*http.Response, error) { return nil, nil })
	l.socketPath = filepath.Join(t.TempDir(), "missing.sock")
	if _, err := l.dialOpWebsocket(context.Background(), "/1.0/operations/op", "secret"); err == nil {
		t.Fatal("expected dial error")
	}
}
