package cmd

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/bytestrix/InfraCanvas/pkg/runstate"
)

// TestRunServeStartupAndSignalShutdown exercises serve's full startup path.
// The fake cloudflared publishes a URL and then blocks; runServe writes that
// URL to a temp state file. Once observed, a SIGINT to this process triggers
// the normal shutdown path. No external network or long-lived server remains.
func TestRunServeStartupAndSignalShutdown(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", stateDir)
	t.Setenv("INFRACANVAS_TUNNEL", "")
	t.Setenv("INFRACANVAS_PRIVATE", "")
	t.Setenv("INFRACANVAS_READONLY", "")
	t.Setenv("INFRACANVAS_SCOPE", "")
	t.Setenv("INFRACANVAS_UI_TOKEN", "ui-token")
	t.Setenv("INFRACANVAS_AGENT_TOKEN", "agent-token")

	bin := t.TempDir()
	fake := "#!/bin/sh\necho 'https://startup.trycloudflare.com' >&2\nexec /bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "cloudflared"), []byte(fake), 0o755); err != nil {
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

	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		_ = outW.Close()
		_ = errW.Close()
		_ = outR.Close()
		_ = errR.Close()
	}()

	oldLogWriter := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldLogWriter)

	done := make(chan error, 1)
	go func() { done <- runServe(cmd, nil) }()

	// Wait until the state file shows the tunnel URL: by that point signal
	// handling is definitely registered and the HTTP server is listening.
	deadline := time.Now().Add(8 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		state, readErr := runstate.Read()
		if readErr == nil && state.TunnelURL != "" {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		t.Fatal("serve did not publish a tunnel URL in time")
	}

	// Graceful shutdown through the signal handler.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runServe shutdown returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runServe did not shut down after SIGINT")
	}

	_ = outW.Close()
	_ = errW.Close()
	var out, stderr bytes.Buffer
	_, _ = out.ReadFrom(outR)
	_, _ = stderr.ReadFrom(errR)
	if !strings.Contains(out.String(), "InfraCanvas is running") {
		t.Errorf("startup banner missing: %q", out.String())
	}
	if !strings.Contains(logBuf.String(), "Shutting down") {
		t.Errorf("shutdown log missing: %q", logBuf.String())
	}
}
