package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
	"github.com/bytestrix/InfraCanvas/pkg/orchestrator"
)

type backendRequest struct {
	Path string
	Body json.RawMessage
}

func newAgentBackend(t *testing.T, commands []Command) (*httptest.Server, chan backendRequest) {
	t.Helper()
	requests := make(chan backendRequest, 128)
	var commandsOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- backendRequest{Path: r.URL.Path, Body: body}
		switch r.URL.Path {
		case "/api/v1/agents/register":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"agent_id":"assigned-id","message":"ok"}`))
		case "/api/v1/commands":
			commandsOnce.Do(func() {
				_ = json.NewEncoder(w).Encode(commands)
			})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func drainRequests(t *testing.T, ch chan backendRequest, path string) backendRequest {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case req := <-ch:
			if req.Path == path {
				return req
			}
		case <-deadline:
			t.Fatalf("no request to %s", path)
			return backendRequest{}
		}
	}
}

func validAgentConfig(url string) *Config {
	return &Config{
		BackendURL:         url,
		AuthToken:          "token",
		HostInterval:       3600,
		DockerInterval:     3600,
		KubernetesInterval: 3600,
		LxdInterval:        3600,
		HeartbeatInterval:  3600,
		Scope:              []string{"host"},
		EnableRedaction:    true,
		EnableWatchers:     false,
	}
}

func TestNewAgent(t *testing.T) {
	cfg := validAgentConfig("http://127.0.0.1:1")
	a, err := NewAgent(cfg)
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	if a.config != cfg || a.backendClient == nil || a.strategyManager == nil ||
		a.watcherManager == nil || a.orchestrator == nil || a.startTime.IsZero() {
		t.Fatalf("incomplete agent: %#v", a)
	}

	if _, err := NewAgent(&Config{}); err == nil {
		t.Error("invalid config should be rejected")
	}
}

func TestAgentRegister(t *testing.T) {
	server, requests := newAgentBackend(t, nil)
	cfg := validAgentConfig(server.URL)
	cfg.AgentID = ""
	a := &Agent{config: cfg, backendClient: NewBackendClient(cfg)}

	if err := a.register(); err != nil {
		t.Fatalf("register: %v", err)
	}
	if cfg.AgentID != "assigned-id" {
		t.Fatalf("agent id not updated from response: %q", cfg.AgentID)
	}

	req := drainRequests(t, requests, "/api/v1/agents/register")
	var payload RegistrationRequest
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Version != "1.0.0" || payload.Scope[0] != "host" ||
		payload.Metadata["arch"] == "" || payload.Hostname == "" || payload.OS == "" {
		t.Fatalf("registration payload = %#v", payload)
	}
}

func TestAgentHeartbeatAndShutdown(t *testing.T) {
	server, requests := newAgentBackend(t, nil)
	cfg := validAgentConfig(server.URL)
	var cancelled []string
	wm := &WatcherManager{watchers: map[string]context.CancelFunc{
		"w1": func() { cancelled = append(cancelled, "w1") },
	}}
	a := &Agent{
		config:           cfg,
		backendClient:    NewBackendClient(cfg),
		watcherManager:   wm,
		startTime:        time.Now().Add(-5 * time.Second),
		collectionErrors: 3,
	}

	a.sendHeartbeat()
	req := drainRequests(t, requests, "/api/v1/heartbeat")
	var health AgentHealth
	if err := json.Unmarshal(req.Body, &health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "running" || health.Uptime < 4 || health.CollectionErrors != 3 {
		t.Fatalf("heartbeat = %#v", health)
	}

	if err := a.shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	req = drainRequests(t, requests, "/api/v1/heartbeat")
	health = AgentHealth{}
	if err := json.Unmarshal(req.Body, &health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "stopped" {
		t.Fatalf("final heartbeat = %#v", health)
	}
	if len(cancelled) != 1 || cancelled[0] != "w1" || len(wm.watchers) != 0 {
		t.Fatalf("watchers not stopped: %#v %#v", cancelled, wm.watchers)
	}

	// Heartbeat failures (single attempt, no retry) are logged, not returned.
	a.backendClient = NewBackendClient(&Config{BackendURL: "http://127.0.0.1:1", AuthToken: "token"})
	a.sendHeartbeat()
	if err := a.shutdown(); err != nil {
		t.Fatalf("shutdown with unreachable backend: %v", err)
	}
}

func TestAgentRegisterFailure(t *testing.T) {
	a := &Agent{
		config:        &Config{BackendURL: "://bad", AuthToken: "token"},
		backendClient: NewBackendClient(&Config{BackendURL: "://bad", AuthToken: "token"}),
	}
	if err := a.register(); err == nil {
		t.Error("registration against an invalid URL should fail")
	}
}

func TestAgentHandleCommand(t *testing.T) {
	server, requests := newAgentBackend(t, nil)
	cfg := validAgentConfig(server.URL)
	cfg.Scope = []string{} // empty scope keeps discovery local and instant
	orch := orchestrator.NewOrchestrator(false)
	a := &Agent{
		config:          cfg,
		backendClient:   NewBackendClient(cfg),
		strategyManager: NewStrategyManager(cfg, orch),
		startTime:       time.Now(),
	}

	a.handleCommand(context.Background(), Command{Type: "diagnostics"})
	a.handleCommand(context.Background(), Command{Type: "action"})
	a.handleCommand(context.Background(), Command{Type: "unrecognised"})
	a.handleCommand(context.Background(), Command{Type: "refresh"})
	req := drainRequests(t, requests, "/api/v1/snapshots")
	var snap models.InfraSnapshot
	if err := json.Unmarshal(req.Body, &snap); err != nil {
		t.Fatalf("snapshot payload: %v", err)
	}
}

func TestAgentCollectAndSendDelta(t *testing.T) {
	server, requests := newAgentBackend(t, nil)
	cfg := validAgentConfig(server.URL)
	orch := orchestrator.NewOrchestrator(false)
	sm := NewStrategyManager(cfg, orch)
	a := &Agent{
		config:          cfg,
		backendClient:   NewBackendClient(cfg),
		strategyManager: sm,
	}

	// An unknown layer keeps discovery local and instant. With an empty last
	// snapshot the delta is empty, so no delta request is sent, but the whole
	// collect/merge/compare/update path is exercised.
	a.collectAndSendDelta(context.Background(), "unknown-layer")
	if sm.GetLastSnapshot() == nil {
		t.Fatal("last snapshot was not updated")
	}
	select {
	case r := <-requests:
		if r.Path == "/api/v1/deltas" {
			t.Fatal("empty delta should not be sent")
		}
	case <-time.After(100 * time.Millisecond):
	}

	// With a seeded last snapshot, the simplified entitiesEqual comparison
	// (which returns false for identical entities) reports the entity as
	// modified, so a delta is sent. This exercises the send-delta branch.
	sm.UpdateLastSnapshot(&models.InfraSnapshot{Entities: map[string]models.Entity{
		"existing": testEntity("existing", models.EntityTypeHost, models.HealthHealthy),
	}})
	a.collectAndSendDelta(context.Background(), "unknown-layer")
	req := drainRequests(t, requests, "/api/v1/deltas")
	if len(req.Body) == 0 {
		t.Fatal("delta request had no body")
	}
}

func TestAgentRun(t *testing.T) {
	server, requests := newAgentBackend(t, []Command{{ID: "c1", Type: "diagnostics"}})
	cfg := validAgentConfig(server.URL)
	cfg.Scope = []string{} // no real discovery; tick cases still execute
	cfg.HostInterval = 1
	cfg.DockerInterval = 1
	cfg.KubernetesInterval = 1
	cfg.LxdInterval = 1
	cfg.HeartbeatInterval = 1
	cfg.EnableWatchers = true

	orch := orchestrator.NewOrchestrator(false)
	sm := NewStrategyManager(cfg, orch)
	a := &Agent{
		config:          cfg,
		backendClient:   NewBackendClient(cfg),
		strategyManager: sm,
		watcherManager:  &WatcherManager{watchers: make(map[string]context.CancelFunc)},
		orchestrator:    orch,
		startTime:       time.Now(),
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	drainRequests(t, requests, "/api/v1/agents/register")
	drainRequests(t, requests, "/api/v1/snapshots")
	drainRequests(t, requests, "/api/v1/heartbeat") // 1s ticker

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	drainRequests(t, requests, "/api/v1/heartbeat") // final heartbeat on shutdown
}
