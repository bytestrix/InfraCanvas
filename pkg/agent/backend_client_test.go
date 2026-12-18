package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestBackendClientSendsAuthenticatedPayloads(t *testing.T) {
	paths := map[string]bool{
		"/api/v1/agents/register": false,
		"/api/v1/snapshots":       false,
		"/api/v1/deltas":          false,
		"/api/v1/events":          false,
		"/api/v1/heartbeat":       false,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("%s method = %s, want POST", r.URL.Path, r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("authorization header = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		if _, ok := paths[r.URL.Path]; !ok {
			t.Errorf("unexpected endpoint %q", r.URL.Path)
		} else {
			paths[r.URL.Path] = true
		}
		if r.URL.Path == "/api/v1/agents/register" {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"agent_id":"agent-1","message":"registered"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	c := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "test-token"})
	registered, err := c.Register(&RegistrationRequest{AgentID: "agent-1", Hostname: "node-a", Scope: []string{"host"}})
	if err != nil || registered.AgentID != "agent-1" || registered.Message != "registered" {
		t.Fatalf("Register() = (%#v, %v)", registered, err)
	}
	if err := c.SendSnapshot(&models.InfraSnapshot{HostID: "node-a", Entities: map[string]models.Entity{}}); err != nil {
		t.Fatalf("SendSnapshot() error: %v", err)
	}
	if err := c.SendDelta(&models.Delta{Added: map[string]models.Entity{}, Modified: map[string]models.Entity{}}); err != nil {
		t.Fatalf("SendDelta() error: %v", err)
	}
	if err := c.SendEvent(&Event{Timestamp: time.Unix(10, 0), Type: "discovery", Source: "agent-1"}); err != nil {
		t.Fatalf("SendEvent() error: %v", err)
	}
	if err := c.SendHeartbeat(&AgentHealth{Status: "healthy", Uptime: 60}); err != nil {
		t.Fatalf("SendHeartbeat() error: %v", err)
	}
	for path, seen := range paths {
		if !seen {
			t.Errorf("endpoint %q was not called", path)
		}
	}
}

func TestBackendClientHeartbeatAndMarshalErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	c := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	if err := c.SendHeartbeat(&AgentHealth{}); err == nil {
		t.Fatal("non-200 heartbeat response should be an error")
	}
	if err := c.SendEvent(&Event{Data: map[string]interface{}{"invalid": make(chan int)}}); err == nil {
		t.Fatal("unmarshalable event payload should be rejected before HTTP request")
	}

	bad := NewBackendClient(&Config{BackendURL: "://bad", AuthToken: "token"})
	if _, err := bad.doRequest(http.MethodGet, "/path", nil); err == nil {
		t.Fatal("malformed backend URL should fail request construction")
	}
	if _, err := bad.doRequest(http.MethodGet, "http://127.0.0.1:1", nil); err == nil {
		t.Fatal("unreachable backend should fail transport")
	}
}

func TestBackendClientReceiveCommandsStopsOnContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/commands" || r.Header.Get("Authorization") != "Bearer cmd-token" {
			t.Errorf("unexpected command poll request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode([]Command{{ID: "c1", Type: "refresh", Parameters: map[string]interface{}{"layer": "host"}}})
	}))
	defer server.Close()
	c := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "cmd-token"})
	ctx, cancel := context.WithCancel(context.Background())
	commands, err := c.ReceiveCommands(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-commands:
		if got.ID != "c1" || got.Type != "refresh" || got.Parameters["layer"] != "host" {
			t.Fatalf("received command = %#v", got)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("command poll did not deliver response")
	}
	cancel()
	select {
	case _, ok := <-commands:
		if ok {
			// A second poll may have started before cancellation; wait for close.
			select {
			case _, ok = <-commands:
			case <-time.After(3 * time.Second):
				t.Fatal("command channel did not close after context cancellation")
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("command channel did not close after context cancellation")
	}
}
