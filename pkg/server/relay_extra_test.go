package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestSafeConnEnqueueErrorPaths(t *testing.T) {
	// enqueue uses a non-blocking select, so when the outbox still has room a
	// send is accepted even if `closed` is also signalled. Only a *full* outbox
	// forces the error path.
	t.Run("closed connection with full queue", func(t *testing.T) {
		sc := &SafeConn{
			outbox: make(chan wsFrame, 1),
			closed: make(chan struct{}),
		}
		close(sc.closed)
		sc.outbox <- wsFrame{json: "filler"} // fill the only slot
		if err := sc.WriteJSON(map[string]string{"x": "y"}); err == nil || err.Error() != "connection closed" {
			t.Fatalf("WriteJSON on closed+full conn = %v", err)
		}
		if err := sc.WriteMessage(websocket.TextMessage, []byte("x")); err == nil {
			t.Fatal("WriteMessage on closed+full conn should fail")
		}
	})

	t.Run("full queue closes slow connection", func(t *testing.T) {
		upgrader := websocket.Upgrader{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			<-r.Context().Done()
		}))
		defer srv.Close()
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		sc := &SafeConn{
			conn:   conn,
			outbox: make(chan wsFrame, 1),
			closed: make(chan struct{}),
		}
		// Fill the queue so the next enqueue takes the default branch.
		sc.outbox <- wsFrame{msgType: websocket.TextMessage, data: []byte("fill")}
		if err := sc.WriteJSON(map[string]string{"x": "y"}); err == nil {
			t.Fatal("WriteJSON with a full queue should fail")
		}
		waitFor(t, func() bool {
			select {
			case <-sc.closed:
				return true
			default:
				return false
			}
		})
	})
}

func TestBrowserMessageForwarding(t *testing.T) {
	s := NewWithOptions(Options{LocalMode: true})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	agent, _, _ := dialAgent(t, srv, "forward-host", "machine-forward", "")
	browser := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { browser.Close() })
	sendEnvelope(t, browser, "PAIR", PairRequest{Code: "local"})
	readUntil(t, browser, MsgAgentConnected)

	cases := []struct {
		name string
		msg  string
		data interface{}
	}{
		{"browser action", MsgBrowserAction, map[string]interface{}{
			"action_id": "f-1", "type": "docker_restart_container",
			"target": map[string]string{"entity_id": "ctr-1", "namespace": "ns-1"},
		}},
		{"command", MsgCommand, map[string]string{"cmd": "ping"}},
		{"exec start with container id", MsgExecStart, map[string]string{
			"session_id": "s-1", "container_id": "ctr-2", "namespace": "ns-2",
		}},
		{"exec start with pod name", MsgExecStart, map[string]string{
			"session_id": "s-2", "pod_name": "pod-2", "namespace": "ns-2",
		}},
		{"exec input", MsgExecInput, map[string]string{"session_id": "s-1", "data": "AA=="}},
		{"exec resize", MsgExecResize, map[string]string{"session_id": "s-1", "rows": "40", "cols": "80"}},
		{"exec end", MsgExecEnd, map[string]string{"session_id": "s-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sendEnvelope(t, browser, tc.msg, tc.data)
			want := tc.msg
			if want == MsgBrowserAction {
				want = MsgActionRequest
			}
			env := readUntil(t, agent, want)
			if env.Type != want {
				t.Fatalf("forwarded %s, want %s", env.Type, want)
			}
		})
	}

	// With no agent connected, forwarding is a no-op (but must not panic).
	agent.Close()
	sendEnvelope(t, browser, MsgCommand, map[string]string{"cmd": "after-disconnect"})
}

func TestReadOnlyBlocksExecInputAndResize(t *testing.T) {
	s := NewWithOptions(Options{LocalMode: true, ReadOnly: true})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	agent, _, _ := dialAgent(t, srv, "ro-host", "machine-ro-exec", "")
	browser := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { browser.Close() })
	sendEnvelope(t, browser, "PAIR", PairRequest{Code: "local"})
	readUntil(t, browser, MsgAgentConnected)

	sendEnvelope(t, browser, MsgExecInput, map[string]string{"session_id": "s", "data": "AA=="})
	sendEnvelope(t, browser, MsgExecResize, map[string]string{"session_id": "s"})
	// A safe action still reaches the agent, proving the relay kept running.
	sendEnvelope(t, browser, MsgBrowserAction, map[string]interface{}{
		"action_id": "ro-1", "type": "k8s_logs",
	})
	env := readUntil(t, agent, MsgActionRequest)
	var req struct {
		ActionID string `json:"action_id"`
	}
	_ = json.Unmarshal(env.Data, &req)
	if req.ActionID != "ro-1" {
		t.Fatalf("safe action not forwarded: %s", env.Data)
	}
}
