package server

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/bytestrix/InfraCanvas/pkg/audit"
	"github.com/bytestrix/InfraCanvas/pkg/clustermgr"
	"github.com/bytestrix/InfraCanvas/pkg/runstate"
)

// ---------------------------------------------------------------------------
// Configuration / constructors / origin checks
// ---------------------------------------------------------------------------

func TestNewConstructorsAndOriginCheck(t *testing.T) {
	t.Setenv("INFRACANVAS_TOKEN", "env-agent-token")
	t.Setenv("INFRACANVAS_ALLOWED_ORIGINS", "https://a.example, https://b.example,,")

	s := New()
	if s.agentToken != "env-agent-token" {
		t.Fatalf("New() agentToken = %q", s.agentToken)
	}
	if !s.allowedOrigins["https://a.example"] || !s.allowedOrigins["https://b.example"] || len(s.allowedOrigins) != 2 {
		t.Fatalf("New() allowedOrigins = %#v", s.allowedOrigins)
	}
	if s.localMode || s.readOnly || s.uiToken != "" {
		t.Fatalf("New() should be a shared-relay server: %+v", s)
	}

	t.Setenv("INFRACANVAS_TOKEN", "")
	t.Setenv("INFRACANVAS_ALLOWED_ORIGINS", "")
	s2 := New()
	if s2.agentToken != "" || len(s2.allowedOrigins) != 0 {
		t.Fatalf("New() with empty env: %+v", s2)
	}

	local := NewLocal("ui-secret")
	if !local.localMode || local.uiToken != "ui-secret" || local.agentToken != "" {
		t.Fatalf("NewLocal() = %+v", local)
	}

	opts := NewWithOptions(Options{LocalMode: true, LocalMachineID: "m1", UIToken: "u", AgentToken: "a", ReadOnly: true})
	if !opts.localMode || opts.localMachineID != "m1" || opts.uiToken != "u" || opts.agentToken != "a" || !opts.readOnly {
		t.Fatalf("NewWithOptions() = %+v", opts)
	}

	allowlist := NewWithOptions(Options{AllowedOrigins: []string{"https://allowed.example"}})
	sameOrigin := NewWithOptions(Options{})

	check := func(srv *Server, origin, host string) bool {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return srv.upgrader.CheckOrigin(req)
	}

	cases := []struct {
		name   string
		srv    *Server
		origin string
		host   string
		want   bool
	}{
		{"empty origin allowed", allowlist, "", "any.example", true},
		{"allowlisted origin", allowlist, "https://allowed.example", "other.example", true},
		{"origin not allowlisted", allowlist, "https://evil.example", "allowed.example", false},
		{"default same origin scheme stripped", sameOrigin, "https://host.example", "host.example", true},
		{"default different host", sameOrigin, "http://other.example", "host.example", false},
		{"default http origin", sameOrigin, "http://host.example:8080", "host.example:8080", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := check(tc.srv, tc.origin, tc.host); got != tc.want {
				t.Fatalf("CheckOrigin(%q, host %q) = %v, want %v", tc.origin, tc.host, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Auth helpers: constant-time compare, token checks, client IP, rate limiting
// ---------------------------------------------------------------------------

func TestSecureEqualsAndTokenChecks(t *testing.T) {
	if !secureEquals("secret", "secret") || secureEquals("secret", "secreT") || secureEquals("short", "longer") {
		t.Fatal("secureEquals should compare exactly and in constant time")
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	noAgent := NewWithOptions(Options{})
	if !noAgent.checkAgentToken(r) {
		t.Fatal("empty agent token should disable agent auth")
	}
	withAgent := NewWithOptions(Options{AgentToken: "agent-tok"})
	if withAgent.checkAgentToken(r) {
		t.Fatal("missing authorization should be rejected")
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if withAgent.checkAgentToken(r) {
		t.Fatal("wrong bearer token should be rejected")
	}
	r.Header.Set("Authorization", "Bearer agent-tok")
	if !withAgent.checkAgentToken(r) {
		t.Fatal("correct bearer token should be accepted")
	}

	noUI := NewWithOptions(Options{})
	if !noUI.checkUIToken(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("empty UI token should disable UI auth")
	}
	ui := NewWithOptions(Options{UIToken: "ui-tok"})
	if ui.checkUIToken(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("missing UI token should be rejected")
	}
	if !ui.checkUIToken(httptest.NewRequest(http.MethodGet, "/?token=ui-tok", nil)) {
		t.Fatal("query token should be accepted")
	}
	if ui.checkUIToken(httptest.NewRequest(http.MethodGet, "/?token=wrong", nil)) {
		t.Fatal("wrong query token should be rejected")
	}
	cookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	cookieReq.AddCookie(&http.Cookie{Name: "infracanvas_token", Value: "ui-tok"})
	if !ui.checkUIToken(cookieReq) {
		t.Fatal("cookie token should be accepted")
	}
	badCookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badCookieReq.AddCookie(&http.Cookie{Name: "infracanvas_token", Value: "bad"})
	if ui.checkUIToken(badCookieReq) {
		t.Fatal("wrong cookie token should be rejected")
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		cfIP       string
		want       string
	}{
		{"plain ipv4", "10.1.2.3:1234", "", "10.1.2.3"},
		{"malformed remote addr", "not-an-address", "", "not-an-address"},
		{"loopback trusts cf header", "127.0.0.1:1234", "203.0.113.9", "203.0.113.9"},
		{"loopback ignores invalid cf header", "127.0.0.1:1234", "nope", "127.0.0.1"},
		{"loopback without header", "127.0.0.1:1234", "", "127.0.0.1"},
		{"ipv6 loopback trusts cf", "[::1]:1234", "198.51.100.7", "198.51.100.7"},
		{"non-loopback ignores cf", "10.1.2.3:1234", "203.0.113.9", "10.1.2.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remoteAddr
			if tc.cfIP != "" {
				r.Header.Set("Cf-Connecting-Ip", tc.cfIP)
			}
			if got := clientIP(r); got != tc.want {
				t.Fatalf("clientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAuthRateLimiter(t *testing.T) {
	l := newAuthRateLimiter()
	if !l.allow("1.2.3.4") {
		t.Fatal("new IP should be allowed")
	}
	for i := 0; i < authRateLimitMaxFailures; i++ {
		l.recordFailure("1.2.3.4", "test failure")
	}
	if l.allow("1.2.3.4") {
		t.Fatal("IP at failure limit should be blocked")
	}
	if !l.allow("5.6.7.8") {
		t.Fatal("other IPs must not be affected")
	}
	// Old failures fall outside the sliding window and are pruned.
	l.failures["1.2.3.4"] = []time.Time{time.Now().Add(-2 * authRateLimitWindow)}
	if !l.allow("1.2.3.4") {
		t.Fatal("expired failures should not block")
	}
	if len(l.failures["1.2.3.4"]) != 0 {
		t.Fatalf("expired failures should be pruned, got %d", len(l.failures["1.2.3.4"]))
	}
}

func TestAuthMiddlewares(t *testing.T) {
	const ip = "192.0.2.10"
	newReq := func(target string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.RemoteAddr = ip + ":1234"
		return r
	}
	next := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

	t.Run("requireUIToken", func(t *testing.T) {
		open := NewWithOptions(Options{})
		rec := httptest.NewRecorder()
		open.requireUIToken(next)(rec, newReq("/api/sessions"))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("open route: %d", rec.Code)
		}

		secured := NewWithOptions(Options{UIToken: "ui", AgentToken: "agent"})
		cases := []struct {
			name string
			req  *http.Request
			want int
		}{
			{"missing token", newReq("/api/sessions"), http.StatusUnauthorized},
			{"query token", newReq("/api/sessions?token=ui"), http.StatusNoContent},
			{"cookie token", func() *http.Request {
				r := newReq("/api/sessions")
				r.AddCookie(&http.Cookie{Name: "infracanvas_token", Value: "ui"})
				return r
			}(), http.StatusNoContent},
			{"agent token rejected", func() *http.Request {
				r := newReq("/api/sessions")
				r.Header.Set("Authorization", "Bearer agent")
				return r
			}(), http.StatusUnauthorized},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				secured.requireUIToken(next)(rec, tc.req)
				if rec.Code != tc.want {
					t.Fatalf("status = %d, want %d", rec.Code, tc.want)
				}
			})
		}

		blocked := NewWithOptions(Options{UIToken: "ui"})
		for i := 0; i < authRateLimitMaxFailures; i++ {
			blocked.authLimiter.recordFailure(ip, "test")
		}
		rec = httptest.NewRecorder()
		blocked.requireUIToken(next)(rec, newReq("/api/sessions?token=ui"))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("rate-limited status = %d", rec.Code)
		}
	})

	t.Run("requireUIOrAgentToken", func(t *testing.T) {
		open := NewWithOptions(Options{})
		rec := httptest.NewRecorder()
		open.requireUIOrAgentToken(next)(rec, newReq("/api/join-info"))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("open route: %d", rec.Code)
		}

		secured := NewWithOptions(Options{UIToken: "ui", AgentToken: "agent"})
		cases := []struct {
			name string
			req  *http.Request
			want int
		}{
			{"missing", newReq("/api/join-info"), http.StatusUnauthorized},
			{"ui token", newReq("/api/join-info?token=ui"), http.StatusNoContent},
			{"agent token", func() *http.Request {
				r := newReq("/api/join-info")
				r.Header.Set("Authorization", "Bearer agent")
				return r
			}(), http.StatusNoContent},
			{"wrong token", newReq("/api/join-info?token=nope"), http.StatusUnauthorized},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				secured.requireUIOrAgentToken(next)(rec, tc.req)
				if rec.Code != tc.want {
					t.Fatalf("status = %d, want %d", rec.Code, tc.want)
				}
			})
		}

		blocked := NewWithOptions(Options{AgentToken: "agent"})
		for i := 0; i < authRateLimitMaxFailures; i++ {
			blocked.authLimiter.recordFailure(ip, "test")
		}
		rec = httptest.NewRecorder()
		blocked.requireUIOrAgentToken(next)(rec, newReq("/api/join-info"))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("rate-limited status = %d", rec.Code)
		}
	})
}

func TestRequireUIAuthAndMountUI(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<h1>dashboard</h1>")},
	}

	// Without a UI token the static UI is open.
	open := NewWithOptions(Options{})
	open.MountUI(fsys)
	rec := httptest.NewRecorder()
	open.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dashboard") {
		t.Fatalf("open UI: %d %q", rec.Code, rec.Body.String())
	}

	s := NewWithOptions(Options{UIToken: "ui-tok"})
	s.MountUI(fsys)

	t.Run("token query sets cookie and redirects", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/?token=ui-tok&foo=bar", nil)
		r.RemoteAddr = "192.0.2.20:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/?foo=bar" {
			t.Fatalf("redirect = %q, want /?foo=bar", loc)
		}
		var cookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == "infracanvas_token" {
				cookie = c
			}
		}
		if cookie == nil || cookie.Value != "ui-tok" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 60*60*24*30 {
			t.Fatalf("cookie = %+v", cookie)
		}
	})

	t.Run("https header marks cookie secure", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/?token=ui-tok", nil)
		r.RemoteAddr = "192.0.2.21:1"
		r.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		for _, c := range rec.Result().Cookies() {
			if c.Name == "infracanvas_token" && !c.Secure {
				t.Fatal("cookie should be Secure behind https proxy")
			}
		}
	})

	t.Run("invalid token query", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/?token=bad", nil)
		r.RemoteAddr = "192.0.2.22:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Invalid token.") {
			t.Fatalf("invalid token: %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("cookie grants access", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.23:1"
		r.AddCookie(&http.Cookie{Name: "infracanvas_token", Value: "ui-tok"})
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dashboard") {
			t.Fatalf("cookie auth: %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing cookie returns html", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.24:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Auth token required.") {
			t.Fatalf("missing cookie: %d %q", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("content type = %q", ct)
		}
	})

	t.Run("rate limited", func(t *testing.T) {
		for i := 0; i < authRateLimitMaxFailures; i++ {
			s.authLimiter.recordFailure("192.0.2.25", "test")
		}
		r := httptest.NewRequest(http.MethodGet, "/?token=ui-tok", nil)
		r.RemoteAddr = "192.0.2.25:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("rate limited UI: %d", rec.Code)
		}
	})
}

// ---------------------------------------------------------------------------
// HTTP endpoints
// ---------------------------------------------------------------------------

func TestHealthAndSecurityHeaders(t *testing.T) {
	s := NewWithOptions(Options{})
	s.sessions.Create(&SafeConn{})
	s.sessions.Create(&SafeConn{})

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
	for k, v := range map[string]string{
		"X-Frame-Options":         "DENY",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
		"Content-Security-Policy": "default-src 'self'",
	} {
		if got := rec.Header().Get(k); !strings.Contains(got, v) {
			t.Fatalf("header %s = %q, want to contain %q", k, got, v)
		}
	}
	if rec.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("plain HTTP should not set HSTS")
	}
	var body struct {
		Status   string `json:"status"`
		Sessions int    `json:"sessions"`
		Time     string `json:"time"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" || body.Sessions != 2 {
		t.Fatalf("health body = %+v", body)
	}
	if _, err := time.Parse(time.RFC3339, body.Time); err != nil {
		t.Fatalf("health time %q: %v", body.Time, err)
	}

	for _, tc := range []struct {
		name string
		mut  func(*http.Request)
	}{
		{"tls", func(r *http.Request) { r.TLS = &tls.ConnectionState{} }},
		{"forwarded proto", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			tc.mut(req)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if got := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=63072000") {
				t.Fatalf("HSTS = %q", got)
			}
		})
	}
}

func TestJoinInfoEndpoint(t *testing.T) {
	s := NewWithOptions(Options{UIToken: "ui", AgentToken: "agent"})
	s.SetJoinInfo("https://join.example", "caveat")
	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{"ui token", httptest.NewRequest(http.MethodGet, "/api/join-info?token=ui", nil), http.StatusOK},
		{"agent token", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/join-info", nil)
			r.Header.Set("Authorization", "Bearer agent")
			return r
		}(), http.StatusOK},
		{"no token", httptest.NewRequest(http.MethodGet, "/api/join-info", nil), http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, tc.req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want != http.StatusOK {
				return
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["joinUrl"] != "https://join.example" || body["token"] != "agent" || body["caveat"] != "caveat" {
				t.Fatalf("join info = %#v", body)
			}
		})
	}

	// Updating join info is reflected immediately.
	s.SetJoinInfo("", "")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/join-info?token=ui", nil))
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["joinUrl"] != "" || body["caveat"] != "" {
		t.Fatalf("updated join info = %#v", body)
	}
}

func TestSessionsEndpoint(t *testing.T) {
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())
	if err := runstate.Update(func(s *runstate.State) {
		s.Clusters = []runstate.ClusterEntry{
			{ID: "c-ro", Name: "ro", ReadOnly: true},
			{ID: "c-rw", Name: "rw"},
		}
	}); err != nil {
		t.Fatal(err)
	}

	s := NewWithOptions(Options{UIToken: "ui"})
	s.SetClusterManager(clustermgr.NewManager("ws://127.0.0.1:1", "", 30))

	zeta := s.sessions.Create(&SafeConn{})
	zeta.ID = "sess-zeta"
	zeta.MachineID = "cluster-c-ro"
	zeta.Hostname = "zeta"

	alpha := s.sessions.Create(&SafeConn{})
	alpha.ID = "sess-alpha"
	alpha.MachineID = "machine-alpha"
	alpha.Hostname = "alpha"

	local := s.sessions.Create(&SafeConn{})
	local.ID = "sess-local"
	local.Hostname = "local-host"
	s.localMu.Lock()
	s.localSession = local
	s.localMu.Unlock()

	get := func() []SessionInfo {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sessions?token=ui", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var info []SessionInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		return info
	}

	info := get()
	if len(info) != 3 {
		t.Fatalf("got %d sessions, want 3", len(info))
	}
	if info[0].ID != "sess-local" || !info[0].Local {
		t.Fatalf("local session should sort first: %+v", info)
	}
	if info[1].Hostname != "alpha" || info[2].Hostname != "zeta" {
		t.Fatalf("sessions should sort by hostname: %+v", info)
	}
	for _, entry := range info {
		if entry.ID == "sess-zeta" && (!entry.ReadOnly || entry.Kind != "machine") {
			t.Fatalf("cluster-c-ro session flags = %+v", entry)
		}
	}

	// Global read-only flag marks every session read-only.
	s.readOnly = true
	for _, entry := range get() {
		if !entry.ReadOnly {
			t.Fatalf("session %s should be read-only: %+v", entry.ID, entry)
		}
	}
}

func TestAuditEndpoint(t *testing.T) {
	s := NewWithOptions(Options{UIToken: "ui"})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/audit?token=ui", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST audit = %d, want 405", rec.Code)
	}

	audit.LogActionRequested("audit-test", "docker_logs", "machine-x", "host-x", "e1", "ns1")
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"default limit", "/api/audit?token=ui"},
		{"invalid limit", "/api/audit?token=ui&limit=not-a-number"},
		{"negative limit", "/api/audit?token=ui&limit=-5"},
		{"explicit limit", "/api/audit?token=ui&limit=3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			var entries []audit.Entry
			if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
				t.Fatalf("invalid audit JSON: %v", err)
			}
			if len(entries) == 0 {
				t.Fatal("expected at least the logged action")
			}
		})
	}
}

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: test-cluster
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: test-context
  context:
    cluster: test-cluster
    user: test-user
current-context: test-context
users:
- name: test-user
  user:
    token: test-token
`

func TestClusterHandlers(t *testing.T) {
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())
	s := NewWithOptions(Options{UIToken: "ui"})
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path+"?token=ui", nil)
		} else {
			req = httptest.NewRequest(method, path+"?token=ui", strings.NewReader(body))
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	// No manager wired up yet.
	if rec := do(http.MethodGet, "/api/clusters", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("clusters without manager = %d", rec.Code)
	}
	if rec := do(http.MethodDelete, "/api/clusters/x", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cluster by id without manager = %d", rec.Code)
	}

	mgr := clustermgr.NewManager("ws://127.0.0.1:1", "", 30)
	s.SetClusterManager(mgr)

	if rec := do(http.MethodGet, "/api/clusters", ""); rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body.String())
	} else if body := strings.TrimSpace(rec.Body.String()); !strings.HasPrefix(body, "[") {
		t.Fatalf("list body = %q", body)
	}

	if rec := do(http.MethodPut, "/api/clusters", "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT clusters = %d, want 405", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters", "not-json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid body = %d, want 400", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters", `{"kubeconfig":"   "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty kubeconfig = %d, want 400", rec.Code)
	}

	// Parse-only path: no context means return the context picker.
	body, _ := json.Marshal(addClusterRequest{Kubeconfig: testKubeconfig})
	rec := do(http.MethodPost, "/api/clusters", string(body))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "test-context") {
		t.Fatalf("context picker = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/clusters", `{"kubeconfig":"garbage","context":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad kubeconfig with context = %d, want 400", rec.Code)
	}
	// Add actually pings the API server: 127.0.0.1:1 refuses immediately.
	body, _ = json.Marshal(addClusterRequest{Kubeconfig: testKubeconfig, Context: "test-context"})
	if rec := do(http.MethodPost, "/api/clusters", string(body)); rec.Code != http.StatusBadRequest {
		t.Fatalf("add unreachable cluster = %d, want 400", rec.Code)
	}

	// Preview.
	if rec := do(http.MethodGet, "/api/clusters/preview", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET preview = %d, want 405", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters/preview", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("preview invalid body = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters/preview", `{"kubeconfig":" "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("preview empty kubeconfig = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters/preview", `{"kubeconfig":"garbage","context":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("preview bad kubeconfig = %d", rec.Code)
	}

	// Cluster-by-ID error paths.
	if rec := do(http.MethodDelete, "/api/clusters/", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing id = %d, want 400", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/clusters/x", "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST by id = %d, want 405", rec.Code)
	}
	if rec := do(http.MethodPatch, "/api/clusters/x", "bad json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH bad json = %d", rec.Code)
	}
	if rec := do(http.MethodPatch, "/api/clusters/x", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH empty = %d", rec.Code)
	}
	if rec := do(http.MethodPatch, "/api/clusters/x", `{"name":"n"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH unknown name = %d", rec.Code)
	}
	if rec := do(http.MethodPatch, "/api/clusters/x", `{"readOnly":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("PATCH unknown readOnly = %d, want 404", rec.Code)
	}

	// Successful PATCH / DELETE against a seeded entry.
	if err := runstate.Update(func(st *runstate.State) {
		st.Clusters = []runstate.ClusterEntry{{ID: "cid", Name: "old-name", ContextName: "ctx"}}
	}); err != nil {
		t.Fatal(err)
	}
	sess, _, _ := s.sessions.UpsertByMachine(&SafeConn{}, "cluster-cid", "")
	sess.Hostname = "old-name"

	rec = do(http.MethodPatch, "/api/clusters/cid", `{"name":"new-name"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "new-name") {
		t.Fatalf("rename = %d: %s", rec.Code, rec.Body.String())
	}
	sess.mu.RLock()
	gotName := sess.Hostname
	sess.mu.RUnlock()
	if gotName != "new-name" {
		t.Fatalf("live session hostname = %q, want new-name", gotName)
	}

	rec = do(http.MethodPatch, "/api/clusters/cid", `{"readOnly":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"read_only":true`) {
		t.Fatalf("set readonly = %d: %s", rec.Code, rec.Body.String())
	}
	if !mgr.IsReadOnly("cid") {
		t.Fatal("cluster should now be read-only")
	}

	rec = do(http.MethodDelete, "/api/clusters/cid", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", rec.Code)
	}
	if _, ok := s.sessions.FindByAny("cluster-cid"); ok {
		t.Fatal("deleting a cluster should drop its session")
	}

	// Read-only server blocks cluster mutation.
	s.readOnly = true
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/clusters", fmt.Sprintf(`{"kubeconfig":%q,"context":"x"}`, testKubeconfig)},
		{http.MethodPost, "/api/clusters/preview", fmt.Sprintf(`{"kubeconfig":%q}`, testKubeconfig)},
		{http.MethodDelete, "/api/clusters/cid", ""},
		{http.MethodPatch, "/api/clusters/cid", `{"name":"x"}`},
	} {
		if rec := do(tc.method, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s in read-only mode = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}
}

func TestListenAndServeInvalidAddr(t *testing.T) {
	s := NewWithOptions(Options{})
	if err := s.ListenAndServe("definitely-not-an-address"); err == nil {
		t.Fatal("ListenAndServe on an invalid address should return an error")
	}
}
