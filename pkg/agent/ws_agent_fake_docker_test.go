package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/pkg/actions"
)

// newFakeDockerServer serves just enough of the Docker Engine API for the
// agent's log-fetch and exec-create/attach paths. The hijacked exec stream is
// closed immediately after writing, so no goroutine blocks waiting for input.
func newFakeDockerServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/_ping":
			w.Header().Set("API-Version", "1.41")
			_, _ = io.WriteString(w, "OK")
		case strings.Contains(path, "/logs"):
			var body strings.Builder
			for i := 0; i < 60; i++ {
				if i%2 == 0 {
					// Docker's 8-byte stdout multiplex header.
					body.WriteString("\x01\x00\x00\x00\x00\x00\x00\x00")
				}
				fmt.Fprintf(&body, "log-line-%d\n", i)
			}
			w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
			_, _ = io.WriteString(w, body.String())
		case strings.HasSuffix(path, "/exec") && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Id":"exec-1"}`)
		case strings.Contains(path, "/exec/") && strings.HasSuffix(path, "/start"):
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, bufrw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = bufrw.WriteString("HTTP/1.1 101 UPGRADED\r\n" +
				"Content-Type: application/vnd.docker.raw-stream\r\n" +
				"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = bufrw.Flush()
			_, _ = conn.Write([]byte("exec output\n"))
			_ = conn.Close()
		case strings.Contains(path, "/resize"):
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func newFakeDockerAgent(t *testing.T) *WSAgent {
	t.Helper()
	server := newFakeDockerServer(t)
	t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(server.URL, "http://"))
	ex, err := actions.NewActionExecutorWithLocalKubeconfigAutoDiscovery(false)
	if err != nil {
		t.Fatal(err)
	}
	a := newTestWSAgent(t)
	a.actionExecutor = ex
	return a
}

func TestHandleDockerLogsStreaming(t *testing.T) {
	a := newFakeDockerAgent(t)
	a.handleDockerLogs(context.Background(), "logs-1", "container/abc", map[string]string{"tail": "60"})
}

func TestStartDockerExecSuccess(t *testing.T) {
	a := newFakeDockerAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a.startDockerExec(ctx, cancel, "exec-session", "container/abc", []string{"/bin/sh"}, 24, 80)

	// The session is registered briefly, then the hijacked stream reaches EOF
	// and the goroutine unregisters it.
	deadline := time.Now().Add(3 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		if _, ok := a.execSessions.Load("exec-session"); ok {
			seen = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !seen {
		t.Fatal("exec session was never registered")
	}
	for time.Now().Before(deadline) {
		if _, ok := a.execSessions.Load("exec-session"); !ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("exec session was not cleaned up after stream EOF")
}
