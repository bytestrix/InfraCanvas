package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestBackendClientServerFailurePaths(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	defer server.Close()
	c := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})

	if _, err := c.Register(&RegistrationRequest{AgentID: "a"}); err == nil {
		t.Error("500 registration response should be an error")
	}
	if err := c.SendSnapshot(&models.InfraSnapshot{}); err == nil {
		t.Error("500 snapshot response should be an error")
	}
	if err := c.SendDelta(&models.Delta{}); err == nil {
		t.Error("500 delta response should be an error")
	}
	if err := c.SendEvent(&Event{}); err == nil {
		t.Error("500 event response should be an error")
	}
	if err := c.SendHeartbeat(&AgentHealth{}); err == nil {
		t.Error("500 heartbeat response should be an error")
	}
}

func TestBackendClientDecodeFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json"))
	}))
	defer server.Close()
	c := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	if _, err := c.Register(&RegistrationRequest{}); err == nil {
		t.Error("malformed registration response should be an error")
	}
}

func TestBackendClientCommandAndTransportFailures(t *testing.T) {
	// An unreachable backend makes the polling goroutine hit its error path;
	// cancellation ends it after the retry sleep.
	c := NewBackendClient(&Config{BackendURL: "http://127.0.0.1:1", AuthToken: "token"})
	ctx, cancel := context.WithCancel(context.Background())
	_, err := c.ReceiveCommands(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()

	// A malformed base URL fails request construction inside the poll loop.
	bad := NewBackendClient(&Config{BackendURL: "://bad", AuthToken: "token"})
	ctx2, cancel2 := context.WithCancel(context.Background())
	_, err = bad.ReceiveCommands(ctx2)
	if err != nil {
		t.Fatal(err)
	}
	cancel2()

	if _, err := c.doRequest(http.MethodGet, "", nil); err == nil {
		t.Error("unreachable backend should fail the transport")
	}
}
