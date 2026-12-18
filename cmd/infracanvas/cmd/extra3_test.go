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
	"time"

	"github.com/spf13/cobra"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestVersionCommandOutput(t *testing.T) {
	oldVersion, oldCommit, oldDate := Version, GitCommit, BuildDate
	defer func() { Version, GitCommit, BuildDate = oldVersion, oldCommit, oldDate }()
	Version, GitCommit, BuildDate = "v1.2.3", "abc123", "2026-01-01"

	out, _ := captureOutput(t, func() { versionCmd.Run(versionCmd, nil) })
	for _, want := range []string{"infracanvas version v1.2.3", "Git commit: abc123", "Build date: 2026-01-01"} {
		if !strings.Contains(out, want) {
			t.Errorf("version output missing %q: %q", want, out)
		}
	}
}

func TestRunLogsAllDispatchBranches(t *testing.T) {
	oldUnit, oldFollow := logsUnit, logsFollow
	defer func() { logsUnit, logsFollow = oldUnit, oldFollow }()
	logsUnit, logsFollow = "", false

	// Container: client creation fails before any daemon contact.
	t.Setenv("DOCKER_HOST", "://invalid")
	if err := runLogs(nil, []string{"container", "x"}); err == nil {
		t.Error("container logs with invalid host should fail")
	}

	// Pod: invalid kubeconfig fails during config loading.
	bad := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(bad, []byte("bad: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", bad)
	if err := runLogs(nil, []string{"pod", "x"}); err == nil {
		t.Error("pod logs with invalid kubeconfig should fail")
	}
}

func TestScrapeJournalURLNoMatches(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte("#!/bin/sh\necho 'nothing useful here'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if got := scrapeJournalURL(); got != "" {
		t.Errorf("scrapeJournalURL with no matches = %q", got)
	}

	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := scrapeJournalURL(); got != "" {
		t.Errorf("scrapeJournalURL with failing journalctl = %q", got)
	}
}

func TestDiscoverWarningsFromSnapshotErrors(t *testing.T) {
	oldScope, oldQuiet, oldFormat := scope, quiet, outputFormat
	defer func() { scope, quiet, outputFormat = oldScope, oldQuiet, oldFormat }()
	quiet, outputFormat = false, "json"
	// Docker client creation fails immediately (no daemon contact).
	t.Setenv("DOCKER_HOST", "://invalid")
	scope = []string{"docker"}

	out, stderr := captureOutput(t, func() {
		if err := runDiscover(nil, nil); err != nil {
			t.Errorf("runDiscover with docker errors: %v", err)
		}
	})
	if !strings.Contains(stderr, "Warnings:") || !strings.Contains(stderr, "[docker]") {
		t.Errorf("warning block missing: %q", stderr)
	}
	if strings.TrimSpace(out) == "" {
		t.Error("no JSON output produced")
	}
}

func TestServeEnvOverridesAndReadOnly(t *testing.T) {
	t.Setenv("INFRACANVAS_TUNNEL", "false")
	t.Setenv("INFRACANVAS_PRIVATE", "true")
	t.Setenv("INFRACANVAS_READONLY", "true")
	t.Setenv("INFRACANVAS_SCOPE", "")
	t.Setenv("INFRACANVAS_UI_TOKEN", "")
	t.Setenv("INFRACANVAS_AGENT_TOKEN", "")
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())

	oldPort, oldPrivate, oldNoTunnel, oldReadOnly := servePort, servePrivate, serveNoTunnel, serveReadOnly
	defer func() {
		servePort, servePrivate, serveNoTunnel, serveReadOnly = oldPort, oldPrivate, oldNoTunnel, oldReadOnly
	}()
	servePrivate, serveNoTunnel, serveReadOnly = false, false, false

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	servePort = l.Addr().(*net.TCPAddr).Port

	cmd := &cobra.Command{}
	cmd.Flags().Int("port", servePort, "")
	cmd.Flags().Bool("no-tunnel", false, "")
	cmd.Flags().Bool("private", false, "")
	if err := cmd.Flags().Set("port", fmt.Sprint(servePort)); err != nil {
		t.Fatal(err)
	}

	oldLogWriter := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldLogWriter) })

	if err := runServe(cmd, nil); err == nil {
		t.Error("occupied port should fail")
	}
	if !serveNoTunnel || !servePrivate {
		t.Errorf("env overrides not applied: noTunnel=%v private=%v", serveNoTunnel, servePrivate)
	}
	if !strings.Contains(logBuf.String(), "Read-only mode") {
		t.Errorf("read-only message missing: %q", logBuf.String())
	}
}

func TestBindWithFallbackExhaustsAllPorts(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	start := first.Addr().(*net.TCPAddr).Port

	listeners := []net.Listener{first}
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for i := 1; i < portFallbackTries; i++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", start+i))
		if err != nil {
			t.Skipf("could not reserve consecutive port %d: %v", start+i, err)
		}
		listeners = append(listeners, l)
	}
	l, port, err := bindWithFallback("127.0.0.1", start, true)
	if err == nil || l != nil || port != 0 || !strings.Contains(err.Error(), "all in use") {
		t.Fatalf("exhausted fallback result = (%v,%d,%v)", l, port, err)
	}
}

func TestApplyFiltersLabelMismatch(t *testing.T) {
	oldNS, oldStatus, oldLabels := getNamespace, getStatus, getLabels
	defer func() { getNamespace, getStatus, getLabels = oldNS, oldStatus, oldLabels }()
	getNamespace, getStatus = "", ""
	getLabels = []string{"app=api", "env=prod"}
	pod := &models.Pod{BaseEntity: models.BaseEntity{
		ID: "p", Type: models.EntityTypePod,
		Labels: map[string]string{"app": "api"},
	}}
	if got := applyFilters([]models.Entity{pod}); len(got) != 0 {
		t.Errorf("entity missing second label should be filtered: %#v", got)
	}
}

func TestRunAgentUntilRegistrationFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("no"))
	}))
	defer srv.Close()

	oldConfig, oldQuiet := configFile, quiet
	defer func() { configFile, quiet = oldConfig, oldQuiet }()
	quiet = false

	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	contents := fmt.Sprintf("backend_url: %s\nauth_token: tok\nscope: [host]\n", srv.URL)
	if err := os.WriteFile(cfg, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	configFile = cfg

	oldLogWriter := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldLogWriter) })

	started := time.Now()
	if err := runAgent(nil, nil); err == nil {
		t.Fatal("registration failure should surface as an error")
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Errorf("registration retries took too long: %v", elapsed)
	}
	if !strings.Contains(logBuf.String(), "Backend URL:") || !strings.Contains(logBuf.String(), "Starting infrastructure discovery agent") {
		t.Errorf("agent log output incomplete: %q", logBuf.String())
	}
}
