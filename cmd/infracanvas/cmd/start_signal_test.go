package cmd

import (
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// syncBuffer is a concurrency-safe io.Writer used to observe log lines emitted
// by the agent's goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// TestRunStartSignalShutdown drives start's configuration-resolution path and
// interrupts its connection retries with a SIGINT. The WebSocket dial targets
// a closed local port, so no backend or network is involved.
func TestRunStartSignalShutdown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("INFRACANVAS_BACKEND", "")
	t.Setenv("INFRACANVAS_TOKEN", "")
	t.Setenv("INFRACANVAS_SCOPE", "")
	t.Setenv("INFRACANVAS_DISCOVER_LOCAL_KUBECONFIG", "")

	oldScope, oldQuiet := scope, quiet
	oldBackend, oldToken := backendURL, agentToken
	oldRefresh, oldInsecure := refreshSeconds, tlsInsecure
	oldNoRedact, oldDiscover := noRedact, startDiscoverLocalKubeconfig
	defer func() {
		scope, quiet = oldScope, oldQuiet
		backendURL, agentToken = oldBackend, oldToken
		refreshSeconds, tlsInsecure = oldRefresh, oldInsecure
		noRedact, startDiscoverLocalKubeconfig = oldNoRedact, oldDiscover
	}()
	scope, quiet = []string{"host"}, false
	backendURL, agentToken = "ws://127.0.0.1:1", "tok"
	refreshSeconds, tlsInsecure = 30, false
	noRedact, startDiscoverLocalKubeconfig = false, true

	var logs syncBuffer
	oldLogWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldLogWriter)

	done := make(chan error, 1)
	go func() { done <- runStart(nil, nil) }()

	// Wait until the agent has registered its signal handler and begun
	// connecting before sending the interrupt.
	deadline := time.Now().Add(8 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), "Connecting to") {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		t.Fatal("agent never began connecting")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "context canceled") {
			t.Errorf("runStart after SIGINT = %v, want context canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runStart did not stop after SIGINT")
	}

	if !strings.Contains(logs.String(), "Connecting to") {
		t.Errorf("no connection log line: %q", logs.String())
	}
}
