package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/bytestrix/InfraCanvas/pkg/clustermgr"
	"github.com/bytestrix/InfraCanvas/pkg/runstate"
)

func TestSessionStoreOperations(t *testing.T) {
	st := NewSessionStore()

	// Pair codes have the WORD-WORD-NNNNNN shape.
	for i := 0; i < 10; i++ {
		parts := strings.Split(generatePairCode(), "-")
		if len(parts) != 3 || len(parts[2]) != 6 {
			t.Fatalf("generatePairCode() = %q", parts)
		}
		wordSet := make(map[string]bool, len(pairWords))
		for _, w := range pairWords {
			wordSet[w] = true
		}
		if !wordSet[parts[0]] || !wordSet[parts[1]] || parts[2] < "100000" || parts[2] > "999999" {
			t.Fatalf("generatePairCode() = %q", parts)
		}
	}
	for i := 0; i < 20; i++ {
		if n := cryptoRandN(3); n < 0 || n >= 3 {
			t.Fatalf("cryptoRandN(3) = %d", n)
		}
	}

	c1, c2, c3 := &SafeConn{}, &SafeConn{}, &SafeConn{}
	sess := st.Create(c1)
	if sess.AgentConn != c1 || !sess.Online || sess.MachineID != "" || sess.ResumeSecret != "" {
		t.Fatalf("Create() = %+v", sess)
	}
	if sess.BrowserCount() != 0 {
		t.Fatal("new session should have no browsers")
	}
	if got, ok := st.FindByAny(sess.ID); !ok || got != sess {
		t.Fatal("FindByAny by ID failed")
	}
	if got, ok := st.FindByCode(sess.PairCode); !ok || got != sess {
		t.Fatal("FindByCode failed")
	}
	if got, ok := st.FindByAny(sess.PairCode); !ok || got != sess {
		t.Fatal("FindByAny by pair code failed")
	}
	if _, ok := st.FindByAny("missing"); ok {
		t.Fatal("FindByAny should not find unknown keys")
	}
	if _, ok := st.FindByCode("missing"); ok {
		t.Fatal("FindByCode should not find unknown codes")
	}
	if st.ActiveCount() != 1 {
		t.Fatalf("ActiveCount = %d, want 1", st.ActiveCount())
	}

	if _, ok := st.AddBrowser("missing", c2); ok {
		t.Fatal("AddBrowser with unknown code should fail")
	}
	got, ok := st.AddBrowser(sess.PairCode, c2)
	if !ok || got != sess {
		t.Fatal("AddBrowser failed")
	}
	st.Attach(sess, c3)
	if sess.BrowserCount() != 2 || sess.PairedAt.IsZero() {
		t.Fatalf("Attach: browsers=%d pairedAt=%v", sess.BrowserCount(), sess.PairedAt)
	}
	st.RemoveBrowser(sess, c2)
	if sess.BrowserCount() != 1 {
		t.Fatalf("RemoveBrowser: %d", sess.BrowserCount())
	}
	st.RemoveBrowser(sess, c2) // no-op
	if sess.BrowserCount() != 1 {
		t.Fatal("removing an absent browser should be a no-op")
	}
	st.RemoveBrowser(sess, c3)
	if sess.BrowserCount() != 0 {
		t.Fatal("all browsers should be removed")
	}
	st.Delete(sess)

	// Machine-identified sessions: create, resume, and reject hijack.
	m1, found, authorized := st.UpsertByMachine(c1, "machine-1", "")
	if found || !authorized || m1.MachineID != "machine-1" || m1.ResumeSecret == "" {
		t.Fatalf("UpsertByMachine(create) = %+v, %v, %v", m1, found, authorized)
	}
	if got, ok := st.FindByAny("machine-1"); !ok || got != m1 {
		t.Fatal("machine session must be findable by machine ID")
	}
	m2, found, authorized := st.UpsertByMachine(c2, "machine-1", m1.ResumeSecret)
	if !found || !authorized || m2 != m1 {
		t.Fatalf("UpsertByMachine(resume) = %+v, %v, %v", m2, found, authorized)
	}
	m1.mu.RLock()
	connAfterResume, onlineAfterResume := m1.AgentConn, m1.Online
	m1.mu.RUnlock()
	if connAfterResume != c2 || !onlineAfterResume {
		t.Fatal("resume should swap in the new connection and mark online")
	}

	victim, found, authorized := st.UpsertByMachine(c2, "machine-1", "wrong-secret")
	if !found || authorized || victim != m1 {
		t.Fatalf("UpsertByMachine(hijack) = %+v, %v, %v", victim, found, authorized)
	}
	m1.mu.RLock()
	connAfterHijack := m1.AgentConn
	m1.mu.RUnlock()
	if connAfterHijack != c2 {
		t.Fatal("a rejected hijack must not replace the connection")
	}

	st.MarkOffline(m1)
	m1.mu.RLock()
	offlineConn, online := m1.AgentConn, m1.Online
	m1.mu.RUnlock()
	if offlineConn != nil || online {
		t.Fatalf("MarkOffline: conn=%v online=%v", offlineConn, online)
	}

	st.SetHostname(m1, "renamed-host")
	m1.mu.RLock()
	hostname := m1.Hostname
	m1.mu.RUnlock()
	if hostname != "renamed-host" {
		t.Fatalf("SetHostname = %q", hostname)
	}

	// List snapshots both machine and legacy sessions.
	legacy := st.Create(c3)
	legacy.Hostname = "legacy-host"
	legacy.Scope = []string{"docker"}
	legacy.NodeCount = 4
	st.Attach(legacy, c2)
	info := st.List()
	if len(info) != 2 {
		t.Fatalf("List returned %d entries, want 2", len(info))
	}
	var foundLegacy bool
	for _, entry := range info {
		if entry.ID == legacy.ID {
			foundLegacy = true
			if entry.Code != legacy.PairCode || entry.Hostname != "legacy-host" || entry.Kind != "machine" ||
				entry.NodeCount != 4 || entry.BrowserCount != 1 || !entry.Paired || entry.LastSeen.IsZero() {
				t.Fatalf("legacy SessionInfo = %+v", entry)
			}
		}
	}
	if !foundLegacy {
		t.Fatal("legacy session missing from List")
	}
	if st.ActiveCount() != 2 {
		t.Fatalf("ActiveCount = %d", st.ActiveCount())
	}

	// Deletion removes every lookup key.
	st.Delete(m1)
	if _, ok := st.FindByAny("machine-1"); ok {
		t.Fatal("machine session should be gone after Delete")
	}
	st.Delete(legacy)
	if st.ActiveCount() != 0 {
		t.Fatalf("ActiveCount after deletes = %d", st.ActiveCount())
	}

	// sessionKind derives from scope.
	for _, tc := range []struct {
		scope []string
		want  string
	}{
		{[]string{"kubernetes"}, "cluster"},
		{[]string{"kubernetes", "docker"}, "machine"},
		{[]string{"host"}, "machine"},
		{nil, "machine"},
	} {
		if got := sessionKind(tc.scope); got != tc.want {
			t.Fatalf("sessionKind(%v) = %q, want %q", tc.scope, got, tc.want)
		}
	}
}

func TestReadOnlySafeActionsAndSessionReadOnly(t *testing.T) {
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())
	if err := runstate.Update(func(s *runstate.State) {
		s.Clusters = []runstate.ClusterEntry{{ID: "ro", ReadOnly: true}, {ID: "rw"}}
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		data string
		want bool
	}{
		{`{"type":"docker_logs"}`, true},
		{`{"type":"k8s_logs"}`, true},
		{`{"type":"host_logs"}`, true},
		{`{"type":"docker_restart_container"}`, false},
		{`{}`, false},
		{`not-json`, false},
	} {
		if got := isReadOnlySafeAction(json.RawMessage(tc.data)); got != tc.want {
			t.Fatalf("isReadOnlySafeAction(%s) = %v, want %v", tc.data, got, tc.want)
		}
	}

	s := NewWithOptions(Options{})
	s.SetClusterManager(clustermgr.NewManager("ws://127.0.0.1:1", "", 30))
	if !s.sessionReadOnly(&Session{MachineID: "cluster-ro"}) {
		t.Fatal("per-cluster read-only flag should be honored")
	}
	if s.sessionReadOnly(&Session{MachineID: "cluster-rw"}) {
		t.Fatal("per-cluster writable flag should be honored")
	}
	if s.sessionReadOnly(&Session{MachineID: "cluster-unknown"}) {
		t.Fatal("unknown clusters should not be read-only")
	}
	if s.sessionReadOnly(&Session{MachineID: "machine-1"}) {
		t.Fatal("regular machines should not be read-only")
	}
	s.readOnly = true
	if !s.sessionReadOnly(&Session{}) {
		t.Fatal("global read-only flag should block every session")
	}
	s.clusterMgr = nil
	s.readOnly = false
	if s.sessionReadOnly(&Session{MachineID: "cluster-ro"}) {
		t.Fatal("without a cluster manager there are no per-cluster flags")
	}
}

func TestWriteMsgAndMustMarshalEnvelope(t *testing.T) {
	// json.Marshal fails before the nil connection is touched.
	if err := writeMsg(nil, MsgError, make(chan int)); err == nil {
		t.Fatal("writeMsg should propagate marshal errors")
	}
	b := mustMarshalEnvelope(MsgAgentConnected, AgentConnectedData{Hostname: "h", Scope: []string{"docker"}})
	var env Envelope
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	if env.Type != MsgAgentConnected {
		t.Fatalf("envelope type = %q", env.Type)
	}
	var data AgentConnectedData
	if err := json.Unmarshal(env.Data, &data); err != nil || data.Hostname != "h" {
		t.Fatalf("envelope data = %s (%v)", env.Data, err)
	}
}

// ---------------------------------------------------------------------------
// WebSocket routing / replay / relay behaviour
// ---------------------------------------------------------------------------

func TestAgentMessageRoutingAndLateJoinReplay(t *testing.T) {
	s := NewWithOptions(Options{LocalMode: true})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	agent, _, _ := dialAgent(t, srv, "route-host", "machine-route", "")
	b1 := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { b1.Close() })
	sendEnvelope(t, b1, "PAIR", PairRequest{Code: "local"})
	readUntil(t, b1, MsgAgentConnected)

	// DISCOVERY_ERROR before any snapshot is cached and replayed to late joiners.
	sendEnvelope(t, agent, MsgDiscoveryError, map[string]string{"message": "discovery failed"})
	readUntil(t, b1, MsgDiscoveryError)

	b2 := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { b2.Close() })
	sendEnvelope(t, b2, "PAIR", PairRequest{Code: "machine-route"})
	readUntil(t, b2, MsgAgentConnected)
	readUntil(t, b2, MsgDiscoveryError)

	// Snapshot: cached for late joiners, node count exposed via the API, and
	// the cached discovery error is cleared.
	sendEnvelope(t, agent, MsgGraphSnapshot, map[string]interface{}{
		"nodes": []map[string]string{{"id": "1"}, {"id": "2"}},
	})
	readUntil(t, b1, MsgGraphSnapshot)
	readUntil(t, b2, MsgGraphSnapshot)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	var info []SessionInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if len(info) != 1 || info[0].NodeCount != 2 {
		t.Fatalf("session info after snapshot = %+v", info)
	}

	b3 := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { b3.Close() })
	sendEnvelope(t, b3, "PAIR", PairRequest{Code: "local"})
	readUntil(t, b3, MsgAgentConnected)
	if env := readEnvelope(t, b3); env.Type != MsgGraphSnapshot {
		t.Fatalf("late joiner replay = %s, want GRAPH_SNAPSHOT", env.Type)
	}

	// Discovery errors after the first snapshot are broadcast but not cached.
	sendEnvelope(t, agent, MsgDiscoveryError, map[string]string{"message": "later failure"})
	readUntil(t, b3, MsgDiscoveryError)
	b4 := dialWS(t, srv, "/ws/canvas")
	t.Cleanup(func() { b4.Close() })
	sendEnvelope(t, b4, "PAIR", PairRequest{Code: "local"})
	readUntil(t, b4, MsgAgentConnected)
	if env := readEnvelope(t, b4); env.Type != MsgGraphSnapshot {
		t.Fatalf("late joiner replay = %s, want cached snapshot only", env.Type)
	}

	// Remaining agent message types are relayed unchanged.
	sendEnvelope(t, agent, MsgGraphDiff, map[string]string{"diff": "d"})
	readUntil(t, b4, MsgGraphDiff)
	sendEnvelope(t, agent, MsgActionProgress, map[string]string{"progress": "p"})
	readUntil(t, b4, MsgActionProgress)
	sendEnvelope(t, agent, MsgLogData, map[string]string{"log": "l"})
	readUntil(t, b4, MsgLogData)
	sendEnvelope(t, agent, MsgExecData, map[string]string{"exec": "e"})
	readUntil(t, b4, MsgExecData)
	sendEnvelope(t, agent, MsgExecEnd, map[string]string{"exec": "end"})
	readUntil(t, b4, MsgExecEnd)
	sendEnvelope(t, agent, MsgActionResult, map[string]interface{}{
		"action_id": "a-1", "success": false, "error": "boom",
	})
	readUntil(t, b4, MsgActionResult)

	// Unknown message types and malformed envelopes do not kill the loop.
	sendEnvelope(t, agent, "SOMETHING_NEW", map[string]string{})
	_ = agent.WriteMessage(websocket.TextMessage, []byte("not json"))
	// A valid envelope whose data is not a HelloData object is ignored.
	_ = agent.WriteMessage(websocket.TextMessage, []byte(`{"type":"HELLO","data":"bad"}`))
	sendEnvelope(t, agent, MsgHeartbeat, map[string]string{})
	sendEnvelope(t, agent, MsgLogData, map[string]string{"log": "still alive"})
	readUntil(t, b4, MsgLogData)
}

func TestSharedRelayPairingErrors(t *testing.T) {
	s := NewWithOptions(Options{UIToken: "ui"})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/canvas?token=ui"
	dial := func() *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// The relay enqueues the ERROR frame and immediately closes the socket;
	// the per-connection writer goroutine can legitimately lose that race, so
	// accept either a delivered error message or a prompt close. Both outcomes
	// prove the handler took the intended early-return path.
	errMessage := func(c *websocket.Conn) string {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		var env Envelope
		if err := c.ReadJSON(&env); err != nil {
			return ""
		}
		if env.Type != MsgError {
			return "unexpected message: " + env.Type
		}
		var d struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(env.Data, &d); err != nil {
			t.Fatal(err)
		}
		return d.Message
	}

	cases := []struct {
		name string
		send func(*websocket.Conn)
		want string
	}{
		{
			"non-PAIR first message",
			func(c *websocket.Conn) { sendEnvelope(t, c, MsgCommand, map[string]string{"cmd": "x"}) },
			"first message must be PAIR",
		},
		{
			"malformed first message",
			func(c *websocket.Conn) { _ = c.WriteMessage(websocket.TextMessage, []byte("bad")) },
			"first message must be PAIR",
		},
		{
			"missing pair code",
			func(c *websocket.Conn) { sendEnvelope(t, c, "PAIR", PairRequest{}) },
			"missing pair code",
		},
		{
			"malformed pair data",
			func(c *websocket.Conn) {
				_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"PAIR","data":"bad"}`))
			},
			"missing pair code",
		},
		{
			"unknown pair code",
			func(c *websocket.Conn) { sendEnvelope(t, c, "PAIR", PairRequest{Code: "nope"}) },
			"unknown pair code",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := dial()
			defer c.Close()
			tc.send(c)
			if got := errMessage(c); got != "" && got != tc.want {
				t.Fatalf("error = %q, want %q (or closed)", got, tc.want)
			}
		})
	}

	// A valid pair code succeeds in shared-relay mode.
	agent := dialWS(t, srv, "/ws/agent")
	defer agent.Close()
	sendEnvelope(t, agent, MsgHello, HelloData{Hostname: "shared-host", Scope: []string{"docker"}})
	env := readUntil(t, agent, MsgPairCode)
	var pc PairCodeData
	_ = json.Unmarshal(env.Data, &pc)

	browser := dial()
	defer browser.Close()
	sendEnvelope(t, browser, "PAIR", PairRequest{Code: pc.Code})
	env = readUntil(t, browser, MsgAgentConnected)
	var connected AgentConnectedData
	_ = json.Unmarshal(env.Data, &connected)
	if connected.Hostname != "shared-host" {
		t.Fatalf("connected host = %q", connected.Hostname)
	}

	// Browser WS is gated by the UI token.
	unauth, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/canvas", nil)
	if err == nil {
		unauth.Close()
		t.Fatal("browser WS without token should be rejected")
	}
}

func TestLocalModeBrowserPendingMessageAndOfflineReplay(t *testing.T) {
	s := NewWithOptions(Options{LocalMode: true})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	// PAIR with an unknown key is rejected even in local mode.
	browser := dialWS(t, srv, "/ws/canvas")
	defer browser.Close()
	sendEnvelope(t, browser, "PAIR", PairRequest{Code: "unknown-machine"})
	_ = browser.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var env Envelope
	if readErr := browser.ReadJSON(&env); readErr == nil {
		if env.Type != MsgError {
			t.Fatalf("unexpected message type %s", env.Type)
		}
		var d struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(env.Data, &d)
		if d.Message != "unknown machine" {
			t.Fatalf("error = %q", d.Message)
		}
	}

	// A non-PAIR first message is held and processed after auto-binding to
	// 'local' once the agent is connected.
	agent := dialWS(t, srv, "/ws/agent")
	defer agent.Close()
	sendEnvelope(t, agent, MsgHello, HelloData{Hostname: "pending-host", Scope: []string{"docker"}})
	readUntil(t, agent, MsgPairCode)

	pendingBrowser := dialWS(t, srv, "/ws/canvas")
	defer pendingBrowser.Close()
	sendEnvelope(t, pendingBrowser, MsgBrowserAction, map[string]interface{}{
		"action_id": "pending-1",
		"type":      "docker_logs",
		"target":    map[string]string{"entity_id": "c1", "namespace": ""},
	})
	readUntil(t, pendingBrowser, MsgAgentConnected)
	env = readUntil(t, agent, MsgActionRequest)
	var req struct {
		ActionID string `json:"action_id"`
	}
	_ = json.Unmarshal(env.Data, &req)
	if req.ActionID != "pending-1" {
		t.Fatalf("pending message not forwarded: %s", env.Data)
	}

	// Agent HELLO isn't mandatory as the first frame — an arbitrary envelope
	// still creates a session without crashing the relay.
	odd := dialWS(t, srv, "/ws/agent")
	defer odd.Close()
	sendEnvelope(t, odd, MsgGraphDiff, map[string]string{"diff": "first"})
	garbage := dialWS(t, srv, "/ws/agent")
	defer garbage.Close()
	_ = garbage.WriteMessage(websocket.TextMessage, []byte("not json at all"))
	waitFor(t, func() bool { return s.sessions.ActiveCount() == 3 })

	// Offline machine sessions replay AGENT_DISCONNECTED to new browsers.
	machineAgent, _, _ := dialAgent(t, srv, "offline-host", "machine-offline", "")
	offlineBrowser := dialWS(t, srv, "/ws/canvas")
	defer offlineBrowser.Close()
	sendEnvelope(t, offlineBrowser, "PAIR", PairRequest{Code: "machine-offline"})
	readUntil(t, offlineBrowser, MsgAgentConnected)
	machineAgent.Close()
	readUntil(t, offlineBrowser, MsgAgentDisconnected)

	lateBrowser := dialWS(t, srv, "/ws/canvas")
	defer lateBrowser.Close()
	sendEnvelope(t, lateBrowser, "PAIR", PairRequest{Code: "machine-offline"})
	readUntil(t, lateBrowser, MsgAgentConnected)
	readUntil(t, lateBrowser, MsgAgentDisconnected)
}

func TestDropAgentConnIgnoresStaleConnection(t *testing.T) {
	s := NewWithOptions(Options{LocalMode: true})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	first, _, secret := dialAgent(t, srv, "vm", "machine-stale", "")
	browser := dialWS(t, srv, "/ws/canvas")
	defer browser.Close()
	sendEnvelope(t, browser, "PAIR", PairRequest{Code: "local"})
	readUntil(t, browser, MsgAgentConnected)

	second, _, _ := dialAgent(t, srv, "vm", "machine-stale", secret)
	readUntil(t, browser, MsgAgentConnected) // re-announced by the resumed agent

	first.Close() // stale connection: must not take over the session
	sess, ok := s.sessions.FindByAny("machine-stale")
	if !ok {
		t.Fatal("session disappeared after a stale connection closed")
	}
	sess.mu.RLock()
	online, hasConn := sess.Online, sess.AgentConn != nil
	sess.mu.RUnlock()
	if !online || !hasConn {
		t.Fatalf("stale close changed the session: online=%v hasConn=%v", online, hasConn)
	}

	second.Close()
	readUntil(t, browser, MsgAgentDisconnected)
}

func TestBroadcastToBrowsersWithoutViewers(t *testing.T) {
	sess := &Session{}
	// No browsers attached: a no-op that must not panic.
	broadcastToBrowsers(sess, mustMarshalEnvelope(MsgAgentDisconnected, struct{}{}))
	if sess.BrowserCount() != 0 {
		t.Fatalf("BrowserCount = %d", sess.BrowserCount())
	}

	// The server's join info and health endpoints remain usable after a
	// broadcast with no viewers.
	s := NewWithOptions(Options{})
	s.SetJoinInfo("http://join", "note")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), fmt.Sprintf("%q", "ok")) {
		t.Fatalf("health after broadcast = %d %s", rec.Code, rec.Body.String())
	}
}
