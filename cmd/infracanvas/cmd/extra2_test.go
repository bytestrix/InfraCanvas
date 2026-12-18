package cmd

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestRunServeTunnelStartupFailure exercises serve's setup path up to the
// tunnel hand-off. A short-lived local HTTP listener is opened and closed by
// runServe itself; the fake cloudflared fails immediately so nothing long-lived
// is left running and no external network is contacted.
func TestRunServeTunnelStartupFailure(t *testing.T) {
	t.Setenv("INFRACANVAS_TUNNEL", "")
	t.Setenv("INFRACANVAS_PRIVATE", "")
	t.Setenv("INFRACANVAS_READONLY", "")
	t.Setenv("INFRACANVAS_SCOPE", "")
	t.Setenv("INFRACANVAS_UI_TOKEN", "")
	t.Setenv("INFRACANVAS_AGENT_TOKEN", "")
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "cloudflared"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldPort, oldPrivate, oldNoTunnel, oldReadOnly := servePort, servePrivate, serveNoTunnel, serveReadOnly
	oldUI, oldAgent := serveUIToken, serveAgentToken
	defer func() {
		servePort, servePrivate, serveNoTunnel, serveReadOnly = oldPort, oldPrivate, oldNoTunnel, oldReadOnly
		serveUIToken, serveAgentToken = oldUI, oldAgent
	}()
	servePort, servePrivate, serveNoTunnel, serveReadOnly = 0, false, false, false
	serveUIToken, serveAgentToken = "", ""

	cmd := &cobra.Command{}
	cmd.Flags().Int("port", 0, "")
	cmd.Flags().Bool("no-tunnel", false, "")
	cmd.Flags().Bool("private", false, "")

	// log.Println writes to the logger's writer captured at init time, so
	// redirect that explicitly (and restore it) rather than swapping os.Stderr.
	oldLogWriter := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldLogWriter) })

	captureOutput(t, func() {
		if err := runServe(cmd, nil); err == nil || !strings.Contains(err.Error(), "start tunnel") {
			t.Errorf("runServe with failing tunnel: %v", err)
		}
	})
	if !strings.Contains(logBuf.String(), "Starting Cloudflare quick-tunnel") {
		t.Errorf("tunnel startup message missing: %q", logBuf.String())
	}
}

func TestGetSubcommandsWithUnavailableBackends(t *testing.T) {
	oldScope, oldQuiet, oldFormat := scope, quiet, outputFormat
	oldNS, oldLabels, oldStatus := getNamespace, getLabels, getStatus
	defer func() {
		scope, quiet, outputFormat = oldScope, oldQuiet, oldFormat
		getNamespace, getLabels, getStatus = oldNS, oldLabels, oldStatus
	}()
	quiet = true
	outputFormat = "json"
	getNamespace, getLabels, getStatus = "", nil, ""

	// Keep discovery strictly local: no kubeconfig contexts, no Docker daemon.
	t.Setenv("HOME", t.TempDir())
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "missing.sock"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")

	for _, sub := range []struct {
		name string
		run  func(*cobra.Command, []string) error
	}{
		{"pods", runGetPods},
		{"containers", runGetContainers},
		{"services", runGetServices},
		{"nodes", runGetNodes},
		{"deployments", runGetDeployments},
		{"images", runGetImages},
	} {
		t.Run(sub.name, func(t *testing.T) {
			out, stderr := captureOutput(t, func() {
				if err := sub.run(nil, nil); err != nil {
					t.Errorf("get %s: %v", sub.name, err)
				}
			})
			if strings.TrimSpace(out) == "" || strings.TrimSpace(stderr) != "" {
				t.Errorf("get %s output: %q / %q", sub.name, out, stderr)
			}
		})
	}

	// Non-list formats reject entity slices.
	outputFormat = "table"
	if err := runGetPods(nil, nil); err == nil || !strings.Contains(err.Error(), "invalid data type") {
		t.Errorf("get pods with table format should fail: %v", err)
	}
}

func TestGetContainerLogsFromLocalAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.44")
			w.Header().Set("Docker-Experimental", "false")
			_, _ = w.Write([]byte("OK"))
			return
		}
		if strings.Contains(r.URL.Path, "/logs") {
			w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
			_, _ = w.Write([]byte("hello from container\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", strings.Replace(srv.URL, "http://", "tcp://", 1))
	t.Setenv("DOCKER_API_VERSION", "1.44")

	oldSince, oldTail, oldFollow := logsSince, logsTail, logsFollow
	defer func() { logsSince, logsTail, logsFollow = oldSince, oldTail, oldFollow }()

	logsFollow, logsTail = false, 10
	logsSince = "10m" // valid duration
	out, _ := captureOutput(t, func() {
		if err := getContainerLogs("container-1"); err != nil {
			t.Errorf("getContainerLogs duration: %v", err)
		}
	})
	if !strings.Contains(out, "hello from container") {
		t.Errorf("container logs missing: %q", out)
	}

	logsSince = "2020-01-01T00:00:00Z" // valid timestamp, not a duration
	out, _ = captureOutput(t, func() {
		if err := getContainerLogs("container-1"); err != nil {
			t.Errorf("getContainerLogs timestamp: %v", err)
		}
	})
	if !strings.Contains(out, "hello from container") {
		t.Errorf("container logs missing: %q", out)
	}
}

func TestGetPodLogsFromLocalAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("line one\nline two\n"))
	}))
	defer srv.Close()

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`, srv.URL)
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	t.Setenv("HOME", t.TempDir())

	oldSince, oldContainer, oldPrevious, oldFollow, oldNS := logsSince, logsContainer, logsPrevious, logsFollow, logsNamespace
	defer func() {
		logsSince, logsContainer, logsPrevious, logsFollow, logsNamespace = oldSince, oldContainer, oldPrevious, oldFollow, oldNS
	}()
	logsNamespace, logsContainer, logsPrevious, logsFollow = "default", "app", true, false

	logsSince = "10m"
	out, _ := captureOutput(t, func() {
		if err := getPodLogs("pod-1"); err != nil {
			t.Errorf("getPodLogs duration: %v", err)
		}
	})
	if !strings.Contains(out, "line one") || !strings.Contains(out, "line two") {
		t.Errorf("pod logs missing: %q", out)
	}

	logsSince = "2020-01-01T00:00:00Z"
	out, _ = captureOutput(t, func() {
		if err := getPodLogs("pod-1"); err != nil {
			t.Errorf("getPodLogs timestamp: %v", err)
		}
	})
	if !strings.Contains(out, "line one") {
		t.Errorf("pod logs missing: %q", out)
	}

	logsSince = "not-a-time"
	out, _ = captureOutput(t, func() {
		if err := getPodLogs("pod-1"); err != nil {
			t.Errorf("getPodLogs unparsed since: %v", err)
		}
	})
	if !strings.Contains(out, "line one") {
		t.Errorf("pod logs missing: %q", out)
	}
}

func TestBindWithFallbackRejectsUnavailableHost(t *testing.T) {
	l, port, err := bindWithFallback("256.256.256.256", 12345, false)
	if err == nil || l != nil || port != 0 {
		t.Fatalf("unresolvable host result = (%v,%d,%v), want error", l, port, err)
	}
	// A port already bound by this process must not be usable again.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port = listener.Addr().(*net.TCPAddr).Port
	if l, got, err := bindWithFallback("127.0.0.1", port, false); err == nil || l != nil || got != 0 {
		t.Fatalf("explicit occupied port result = (%v,%d,%v)", l, got, err)
	}
}
