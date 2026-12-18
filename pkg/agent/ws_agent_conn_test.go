package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/bytestrix/InfraCanvas/pkg/output"
)

// wsPeer is a minimal in-process WebSocket peer. It records every envelope
// the agent sends and lets the test push envelopes back to the agent.
type wsPeer struct {
	server     *httptest.Server
	received   chan wsEnvelope
	connCh     chan *websocket.Conn
	authHeader string
	mu         sync.Mutex
	onMessage  func(wsEnvelope)
}

func newWSPeer(t *testing.T) *wsPeer {
	t.Helper()
	p := &wsPeer{
		received: make(chan wsEnvelope, 256),
		connCh:   make(chan *websocket.Conn, 1),
	}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.authHeader = r.Header.Get("Authorization")
		onMessage := p.onMessage
		p.mu.Unlock()

		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		p.connCh <- c
		defer c.Close()
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var env wsEnvelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			select {
			case p.received <- env:
			default:
			}
			if onMessage != nil {
				onMessage(env)
			}
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *wsPeer) wsURL() string {
	return strings.Replace(p.server.URL, "http://", "ws://", 1)
}

// serverConn returns the server-side connection without consuming it from the
// channel, so repeated calls and writes all share the same connection.
func (p *wsPeer) serverConn(t *testing.T) *websocket.Conn {
	t.Helper()
	select {
	case c := <-p.connCh:
		p.connCh <- c
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("server did not accept a websocket connection")
		return nil
	}
}

func (p *wsPeer) setOnMessage(fn func(wsEnvelope)) {
	p.mu.Lock()
	p.onMessage = fn
	p.mu.Unlock()
}

func (p *wsPeer) authorization(t *testing.T) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.authHeader
}

func (p *wsPeer) send(t *testing.T, env wsEnvelope) {
	t.Helper()
	c := p.serverConn(t)
	if err := c.WriteJSON(env); err != nil {
		t.Fatalf("server write: %v", err)
	}
}

func (p *wsPeer) sendRawText(t *testing.T, text string) {
	t.Helper()
	c := p.serverConn(t)
	if err := c.WriteMessage(websocket.TextMessage, []byte(text)); err != nil {
		t.Fatalf("server raw write: %v", err)
	}
}

func (p *wsPeer) next(t *testing.T) wsEnvelope {
	t.Helper()
	select {
	case env := <-p.received:
		return env
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an envelope from the agent")
		return wsEnvelope{}
	}
}

func (p *wsPeer) write(env wsEnvelope) {
	// Used from the onMessage callback running in the server's read loop.
	select {
	case c := <-p.connCh:
		p.connCh <- c
		_ = c.WriteJSON(env)
	default:
	}
}

func TestWSConnectionAndMessaging(t *testing.T) {
	p := newWSPeer(t)
	a := newTestWSAgent(t)
	a.cfg.BackendURL = p.wsURL()
	a.cfg.AuthToken = "agent-token"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.connectWithRetry(ctx); err != nil {
		t.Fatalf("connectWithRetry: %v", err)
	}
	if a.conn == nil {
		t.Fatal("agent connection was not stored")
	}
	if got := p.authorization(t); got != "Bearer agent-token" {
		t.Fatalf("Authorization header = %q", got)
	}
	_ = p.serverConn(t)

	if err := a.send("PING", map[string]string{"hello": "world"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if env := p.next(t); env.Type != "PING" || !strings.Contains(string(env.Data), `"hello":"world"`) {
		t.Fatalf("sent envelope = %#v", env)
	}

	raw, err := marshalEnvelope("RAW", map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.sendRaw(raw); err != nil {
		t.Fatalf("sendRaw: %v", err)
	}
	if env := p.next(t); env.Type != "RAW" {
		t.Fatalf("raw envelope = %#v", env)
	}

	// readLoop forwards valid envelopes and skips malformed ones.
	out := make(chan wsEnvelope, 4)
	go a.readLoop(ctx, out)
	p.send(t, wsEnvelope{Type: "FROM_SERVER", Data: json.RawMessage(`{"k":"v"}`)})
	select {
	case env := <-out:
		if env.Type != "FROM_SERVER" || !strings.Contains(string(env.Data), `"k":"v"`) {
			t.Fatalf("readLoop delivered %#v", env)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("readLoop did not deliver server message")
	}
	p.sendRawText(t, "{not json")
	p.send(t, wsEnvelope{Type: "AFTER_BAD", Data: json.RawMessage(`{}`)})
	select {
	case env := <-out:
		if env.Type != "AFTER_BAD" {
			t.Fatalf("expected AFTER_BAD, got %#v", env)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("readLoop stalled after malformed message")
	}

	a.disconnect()
	if a.conn != nil {
		t.Fatal("disconnect did not clear the connection")
	}
}

func TestWSConnectWithRetryCancellation(t *testing.T) {
	a := newTestWSAgent(t)
	a.cfg.BackendURL = "ws://127.0.0.1:1" // nothing listening

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.connectWithRetry(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled context: got %v", err)
	}

	// Cancel while waiting for the retry backoff.
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel2()
	}()
	start := time.Now()
	if err := a.connectWithRetry(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatalf("backoff cancellation: got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancellation during backoff took too long")
	}
}

func TestWSHandleServerCommand(t *testing.T) {
	p := newWSPeer(t)
	a := newTestWSAgent(t)
	a.cfg.BackendURL = p.wsURL()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.connectWithRetry(ctx); err != nil {
		t.Fatal(err)
	}
	_ = p.serverConn(t)

	// PAIRED with a cached graph re-sends the snapshot.
	a.setLastGraph(nil, &output.GraphOutput{Stats: output.GraphStats{TotalNodes: 1}})
	a.handleServerCommand(ctx, wsEnvelope{Type: "PAIRED", Data: json.RawMessage(`{"browserCount":2}`)})
	if env := p.next(t); env.Type != "GRAPH_SNAPSHOT" {
		t.Fatalf("PAIRED should resend snapshot, got %#v", env)
	}

	// PAIRED with no cached graph is a no-op.
	a.setLastGraph(nil, nil)
	a.handleServerCommand(ctx, wsEnvelope{Type: "PAIRED", Data: json.RawMessage(`{}`)})

	// A refresh command re-collects and sends a snapshot.
	a.handleServerCommand(ctx, wsEnvelope{Type: "COMMAND", Data: json.RawMessage(`{"action":"refresh"}`)})
	if env := p.next(t); env.Type != "GRAPH_SNAPSHOT" {
		t.Fatalf("refresh command should send snapshot, got %#v", env)
	}
	// Non-refresh commands and unknown envelope types are ignored.
	a.handleServerCommand(ctx, wsEnvelope{Type: "COMMAND", Data: json.RawMessage(`{"action":"other"}`)})
	a.handleServerCommand(ctx, wsEnvelope{Type: "WHATEVER", Data: json.RawMessage(`{}`)})

	// Action request with no executor reports a result.
	a.handleServerCommand(ctx, wsEnvelope{Type: "ACTION_REQUEST", Data: json.RawMessage(`{"action_id":"a1","type":"x"}`)})
	seenResult := false
	for i := 0; i < 4; i++ {
		if env := p.next(t); env.Type == "ACTION_RESULT" {
			seenResult = true
			break
		}
	}
	if !seenResult {
		t.Fatal("ACTION_REQUEST did not produce ACTION_RESULT")
	}

	// Exec-related commands dispatch to goroutines; malformed payloads return
	// immediately, so these are safe with no active sessions.
	a.handleServerCommand(ctx, wsEnvelope{Type: "EXEC_START", Data: json.RawMessage(`{bad`)})
	a.handleServerCommand(ctx, wsEnvelope{Type: "EXEC_RESIZE", Data: json.RawMessage(`{bad`)})
}

func TestWSRefreshLoopSendsSnapshotAndDiff(t *testing.T) {
	tests := []struct {
		name     string
		seedGraph bool
		wantType string
	}{
		{name: "no last graph sends snapshot", wantType: "GRAPH_SNAPSHOT"},
		{name: "changed graph sends diff", seedGraph: true, wantType: "GRAPH_DIFF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newWSPeer(t)
			a := newTestWSAgent(t)
			a.cfg.BackendURL = p.wsURL()
			a.cfg.RefreshSeconds = 1 // bypasses the NewWSAgent clamp on purpose
			if tt.seedGraph {
				a.setLastGraph(nil, &output.GraphOutput{
					Nodes: []output.GraphNode{{ID: "old", Label: "old"}},
				})
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := a.connectWithRetry(ctx); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				a.refreshLoop(ctx)
				close(done)
			}()

			if env := p.next(t); env.Type != tt.wantType {
				t.Fatalf("refresh sent %s, want %s (%#v)", env.Type, tt.wantType, env)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("refreshLoop did not stop on cancellation")
			}
		})
	}
}

func TestWSAgentRun(t *testing.T) {
	p := newWSPeer(t)
	a := newTestWSAgent(t)
	a.cfg.BackendURL = p.wsURL()

	var mu sync.Mutex
	var discoveryErrs []error
	a.cfg.OnDiscoveryResult = func(err error) {
		mu.Lock()
		discoveryErrs = append(discoveryErrs, err)
		mu.Unlock()
	}
	var resumeSecrets []string
	a.cfg.OnResumeSecret = func(s string) {
		mu.Lock()
		resumeSecrets = append(resumeSecrets, s)
		mu.Unlock()
	}

	var commandsOnce sync.Once
	p.setOnMessage(func(env wsEnvelope) {
		switch env.Type {
		case "HELLO":
			p.write(wsEnvelope{Type: "PAIR_CODE", Data: json.RawMessage(`{"code":"PAIR1","resumeSecret":"srv-secret"}`)})
		case "GRAPH_SNAPSHOT":
			commandsOnce.Do(func() {
				p.write(wsEnvelope{Type: "PAIRED", Data: json.RawMessage(`{"browserCount":1}`)})
				p.write(wsEnvelope{Type: "COMMAND", Data: json.RawMessage(`{"action":"refresh"}`)})
				p.write(wsEnvelope{Type: "ACTION_REQUEST", Data: json.RawMessage(`{"action_id":"a1","type":"x"}`)})
				p.write(wsEnvelope{Type: "UNKNOWN_COMMAND", Data: json.RawMessage(`{}`)})
				p.write(wsEnvelope{Type: "EXEC_START", Data: json.RawMessage(`{"session_id":""}`)})
				p.write(wsEnvelope{Type: "EXEC_INPUT", Data: json.RawMessage(`{"session_id":"unknown","data":""}`)})
				p.write(wsEnvelope{Type: "EXEC_END", Data: json.RawMessage(`{"session_id":"unknown"}`)})
			})
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx) }()

	// Verify the HELLO payload and that discovery/pairing proceeded.
	hello := p.next(t)
	if hello.Type != "HELLO" {
		t.Fatalf("first envelope = %s, want HELLO", hello.Type)
	}
	var helloData struct {
		Hostname     string   `json:"hostname"`
		Scope        []string `json:"scope"`
		MachineID    string   `json:"machineId"`
		ResumeSecret string   `json:"resumeSecret"`
	}
	if err := json.Unmarshal(hello.Data, &helloData); err != nil {
		t.Fatal(err)
	}
	if helloData.MachineID != "test-machine-id" || helloData.ResumeSecret != "test-resume-secret" ||
		helloData.Hostname == "" {
		t.Fatalf("unexpected HELLO: %#v", helloData)
	}

	seenSnapshot, seenResult := false, false
	deadline := time.After(5 * time.Second)
	for !seenResult {
		select {
		case env := <-p.received:
			switch env.Type {
			case "GRAPH_SNAPSHOT":
				seenSnapshot = true
			case "ACTION_RESULT":
				seenResult = true
			}
		case <-deadline:
			t.Fatalf("Run did not complete the expected flow (snapshot=%v result=%v)", seenSnapshot, seenResult)
		}
	}

	mu.Lock()
	dErrs := append([]error(nil), discoveryErrs...)
	rSecrets := append([]string(nil), resumeSecrets...)
	mu.Unlock()
	for _, err := range dErrs {
		if err != nil {
			t.Fatalf("discovery callback reported error: %v", err)
		}
	}
	if len(dErrs) == 0 {
		t.Error("OnDiscoveryResult was never called")
	}
	if len(rSecrets) != 1 || rSecrets[0] != "srv-secret" {
		t.Fatalf("resume secret callbacks = %#v", rSecrets)
	}
	if a.getResumeSecret() != "srv-secret" {
		t.Fatalf("agent did not store issued secret: %q", a.getResumeSecret())
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

func TestWSAgentRunConnectFailure(t *testing.T) {
	a := newTestWSAgent(t)
	a.cfg.BackendURL = "ws://127.0.0.1:1"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run with cancelled context = %v", err)
	}
}
