package cmd

import (
	"bytes"
	"fmt"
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
	"github.com/bytestrix/InfraCanvas/pkg/health"
	"github.com/bytestrix/InfraCanvas/pkg/runstate"
)

// captureOutput runs fn while replacing os.Stdout (and optionally os.Stderr)
// with pipes, so commands that print banners/summaries don't pollute test logs.
func captureOutput(t *testing.T, fn func()) (string, string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	done := make(chan struct{})
	go func() {
		fn()
		_ = outW.Close()
		_ = errW.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = outW.Close()
		_ = errW.Close()
		t.Fatal("captureOutput timed out")
	}
	os.Stdout, os.Stderr = oldOut, oldErr
	var out, errout bytes.Buffer
	_, _ = out.ReadFrom(outR)
	_, _ = errout.ReadFrom(errR)
	_ = outR.Close()
	_ = errR.Close()
	return out.String(), errout.String()
}

func childCommand(parent *cobra.Command, name string) *cobra.Command {
	for _, c := range parent.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

func TestCommandTreeConstruction(t *testing.T) {
	want := []string{"agent", "diagnose", "discover", "export", "get", "logs", "serve", "start", "url", "version"}
	for _, name := range want {
		c := childCommand(rootCmd, name)
		if c == nil {
			t.Errorf("root command is missing subcommand %q", name)
			continue
		}
		if c.Use == "" || c.Short == "" {
			t.Errorf("subcommand %q has empty Use/Short", name)
		}
		if name != "version" && name != "get" && c.RunE == nil {
			t.Errorf("subcommand %q has no RunE", name)
		}
	}
	get := childCommand(rootCmd, "get")
	if get == nil {
		t.Fatal("missing get command")
	}
	for _, name := range []string{"pods", "containers", "services", "nodes", "deployments", "images"} {
		c := childCommand(get, name)
		if c == nil || c.RunE == nil {
			t.Errorf("get subcommand %q missing or has no RunE", name)
		}
	}

	// Global flags.
	for _, tc := range []struct{ name, short, def string }{
		{"output", "o", "table"},
		{"scope", "s", "[host,docker,lxd,kubernetes]"},
		{"verbose", "v", "false"},
		{"quiet", "q", "false"},
	} {
		f := rootCmd.PersistentFlags().Lookup(tc.name)
		if f == nil {
			t.Errorf("missing persistent flag %q", tc.name)
			continue
		}
		if f.Shorthand != tc.short {
			t.Errorf("flag %q shorthand = %q, want %q", tc.name, f.Shorthand, tc.short)
		}
		if f.DefValue != tc.def {
			t.Errorf("flag %q default = %q, want %q", tc.name, f.DefValue, tc.def)
		}
	}

	// Per-command flags and defaults.
	type flagCase struct {
		cmd      *cobra.Command
		name     string
		short    string
		defValue string
	}
	flags := []flagCase{
		{serveCmd, "port", "", "7777"},
		{serveCmd, "private", "", "false"},
		{serveCmd, "no-tunnel", "", "false"},
		{serveCmd, "read-only", "", "false"},
		{serveCmd, "token", "", ""},
		{serveCmd, "agent-token", "", ""},
		{serveCmd, "refresh", "", "30"},
		{serveCmd, "discover-local-kubeconfig", "", "true"},
		{logsCmd, "namespace", "n", "default"},
		{logsCmd, "container", "c", ""},
		{logsCmd, "since", "", ""},
		{logsCmd, "tail", "", "100"},
		{logsCmd, "follow", "f", "false"},
		{logsCmd, "previous", "p", "false"},
		{logsCmd, "unit", "", ""},
		{logsCmd, "priority", "", ""},
		{discoverCmd, "namespace", "n", ""},
		{discoverCmd, "labels", "l", "[]"},
		{discoverCmd, "no-redaction", "", "false"},
		{exportCmd, "output", "o", ""},
		{exportCmd, "format", "f", "json"},
		{startCmd, "backend", "", ""},
		{startCmd, "token", "", ""},
		{startCmd, "refresh", "", "30"},
		{startCmd, "tls-insecure", "", "false"},
		{startCmd, "no-redact", "", "false"},
		{startCmd, "discover-local-kubeconfig", "", "true"},
		{urlCmd, "no-token", "", "false"},
		{urlCmd, "raw", "", "false"},
		{agentCmd, "config", "c", ""},
	}
	for _, tc := range flags {
		f := tc.cmd.Flags().Lookup(tc.name)
		if f == nil {
			t.Errorf("%s: missing flag %q", tc.cmd.Name(), tc.name)
			continue
		}
		if f.Shorthand != tc.short {
			t.Errorf("%s --%s shorthand = %q, want %q", tc.cmd.Name(), tc.name, f.Shorthand, tc.short)
		}
		if f.DefValue != tc.defValue {
			t.Errorf("%s --%s default = %q, want %q", tc.cmd.Name(), tc.name, f.DefValue, tc.defValue)
		}
	}
	if f := get.PersistentFlags().Lookup("namespace"); f == nil || f.Shorthand != "n" {
		t.Errorf("get --namespace persistent flag missing or bad shorthand")
	}
	if f := get.PersistentFlags().Lookup("labels"); f == nil || f.Shorthand != "l" {
		t.Errorf("get --labels persistent flag missing or bad shorthand")
	}
	if f := get.PersistentFlags().Lookup("status"); f == nil {
		t.Error("get --status persistent flag missing")
	}

	// Argument validation for logs.
	if err := logsCmd.Args(logsCmd, []string{"host"}); err == nil {
		t.Error("logs with one arg should fail")
	}
	if err := logsCmd.Args(logsCmd, []string{"host", "name"}); err != nil {
		t.Errorf("logs with two args should pass: %v", err)
	}
}

func TestFlagValueBinding(t *testing.T) {
	// Each subtest restores both the bound global and the flag.Changed bit so
	// later tests see a pristine command tree.
	type tc struct {
		cmd   *cobra.Command
		name  string
		value string
		check func() bool
		reset func()
	}
	oldPort, oldRefresh, oldPrivate := servePort, serveRefresh, servePrivate
	oldNS, oldTail, oldFollow := logsNamespace, logsTail, logsFollow
	oldFormat, oldOut, oldFmt := exportFormat, exportOutput, exportFormat
	oldRaw, oldNoToken := urlRaw, urlNoToken
	oldConfigFile := configFile

	cases := []tc{
		{serveCmd, "port", "9123", func() bool { return servePort == 9123 }, func() { servePort = oldPort }},
		{serveCmd, "refresh", "45", func() bool { return serveRefresh == 45 }, func() { serveRefresh = oldRefresh }},
		{serveCmd, "private", "true", func() bool { return servePrivate }, func() { servePrivate = oldPrivate }},
		{logsCmd, "namespace", "kube-system", func() bool { return logsNamespace == "kube-system" }, func() { logsNamespace = oldNS }},
		{logsCmd, "tail", "7", func() bool { return logsTail == 7 }, func() { logsTail = oldTail }},
		{logsCmd, "follow", "true", func() bool { return logsFollow }, func() { logsFollow = oldFollow }},
		{exportCmd, "format", "yaml", func() bool { return exportFormat == "yaml" }, func() { exportFormat = oldFmt }},
		{exportCmd, "output", "/tmp/out.yaml", func() bool { return exportOutput == "/tmp/out.yaml" }, func() { exportOutput = oldOut }},
		{urlCmd, "raw", "true", func() bool { return urlRaw }, func() { urlRaw = oldRaw }},
		{urlCmd, "no-token", "true", func() bool { return urlNoToken }, func() { urlNoToken = oldNoToken }},
		{agentCmd, "config", "/tmp/agent.yaml", func() bool { return configFile == "/tmp/agent.yaml" }, func() { configFile = oldConfigFile }},
	}
	for _, c := range cases {
		t.Run(c.cmd.Name()+"_"+c.name, func(t *testing.T) {
			f := c.cmd.Flags().Lookup(c.name)
			if f == nil {
				t.Fatalf("flag %q not found", c.name)
			}
			oldChanged, oldValue := f.Changed, f.Value.String()
			t.Cleanup(func() {
				_ = f.Value.Set(oldValue)
				f.Changed = oldChanged
				c.reset()
			})
			if err := c.cmd.Flags().Set(c.name, c.value); err != nil {
				t.Fatal(err)
			}
			if !c.check() {
				t.Errorf("setting --%s=%s did not update bound variable", c.name, c.value)
			}
			if !f.Changed {
				t.Errorf("flag --%s not marked changed", c.name)
			}
		})
	}
	_ = oldFormat
}

func TestHTTPGetWithTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ip":
			_, _ = w.Write([]byte("203.0.113.9\n"))
		case "/bad":
			_, _ = w.Write([]byte("not-an-ip"))
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/ip", "203.0.113.9"},
		{"/bad", ""},
		{"/fail", ""},
		{"/missing", ""},
	} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := httpGetWithTimeout(req, 2*time.Second); got != tc.want {
			t.Errorf("httpGetWithTimeout(%s) = %q, want %q", tc.path, got, tc.want)
		}
	}
	req, err := http.NewRequest(http.MethodGet, "http://[::1", nil)
	if err == nil {
		if got := httpGetWithTimeout(req, 10*time.Millisecond); got != "" {
			t.Errorf("unreachable URL returned %q", got)
		}
	}
}

func TestBindWithFallbackChoosesNextFreePort(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	port := first.Addr().(*net.TCPAddr).Port

	second, chosen, err := bindWithFallback("127.0.0.1", port, true)
	if err != nil {
		t.Fatalf("fallback binding failed: %v", err)
	}
	defer second.Close()
	if chosen == port {
		t.Fatalf("fallback reused occupied port %d", chosen)
	}
	if chosen != port+1 {
		t.Errorf("chosen port = %d, want %d", chosen, port+1)
	}

	// A non-conflict error must be returned immediately even with fallback on.
	l, p, err := bindWithFallback("127.0.0.1", -1, true)
	if err == nil || l != nil || p != 0 {
		t.Fatalf("invalid port result = (%v,%d,%v), want error", l, p, err)
	}
}

func TestBannersAndJoinAddress(t *testing.T) {
	oldPrivate := servePrivate
	defer func() { servePrivate = oldPrivate }()

	servePrivate = false
	out, _ := captureOutput(t, func() { printServeBanner("0.0.0.0", 7777, "tok", "", "https://abc.trycloudflare.com") })
	if !strings.Contains(out, "https://abc.trycloudflare.com/?token=tok") || !strings.Contains(out, "Auth token: tok") {
		t.Errorf("tunnel banner missing URL/token: %q", out)
	}

	servePrivate = true
	out, _ = captureOutput(t, func() { printServeBanner("127.0.0.1", 7777, "tok", "", "") })
	if !strings.Contains(out, "Bound to 127.0.0.1:7777") {
		t.Errorf("private banner missing bind info: %q", out)
	}

	servePrivate = false
	out, _ = captureOutput(t, func() { printServeBanner("0.0.0.0", 7777, "tok", "203.0.113.4", "") })
	if !strings.Contains(out, "http://203.0.113.4:7777/?token=tok") {
		t.Errorf("public IP banner missing URL: %q", out)
	}

	out, _ = captureOutput(t, func() { printServeBanner("0.0.0.0", 7777, "tok", "", "") })
	if !strings.Contains(out, "no public IP detected") {
		t.Errorf("default banner missing message: %q", out)
	}

	// Join banner: unreachable, public IP (no caveat), tunnel (with caveat).
	servePrivate = true
	out, _ = captureOutput(t, func() { printJoinBanner(7777, "agenttok", "", "") })
	if !strings.Contains(out, "--token agenttok") || !strings.Contains(out, "expose this port") {
		t.Errorf("unreachable join banner wrong: %q", out)
	}
	servePrivate = false
	out, _ = captureOutput(t, func() { printJoinBanner(7777, "agenttok", "203.0.113.4", "") })
	if !strings.Contains(out, "http://203.0.113.4:7777") {
		t.Errorf("public join banner wrong: %q", out)
	}
	out, _ = captureOutput(t, func() { printJoinBanner(7777, "agenttok", "", "https://abc.trycloudflare.com") })
	if !strings.Contains(out, "https://abc.trycloudflare.com") || !strings.Contains(out, "change on restart") {
		t.Errorf("tunnel join banner wrong: %q", out)
	}
	out, _ = captureOutput(t, func() { printJoinBanner(7777, "agenttok", "", "") })
	if strings.TrimSpace(out) == "" {
		t.Error("default join banner produced no output")
	}

	// detectInternalIP is a pure local route lookup; it must not panic.
	_ = detectInternalIP()
}

func TestRunServeFailsOnOccupiedPort(t *testing.T) {
	t.Setenv("INFRACANVAS_TUNNEL", "")
	t.Setenv("INFRACANVAS_PRIVATE", "")
	t.Setenv("INFRACANVAS_READONLY", "")
	t.Setenv("INFRACANVAS_SCOPE", "")
	t.Setenv("INFRACANVAS_UI_TOKEN", "")
	t.Setenv("INFRACANVAS_AGENT_TOKEN", "")
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())

	oldPort, oldPrivate, oldNoTunnel, oldReadOnly := servePort, servePrivate, serveNoTunnel, serveReadOnly
	oldUI, oldAgent := serveUIToken, serveAgentToken
	defer func() {
		servePort, servePrivate, serveNoTunnel, serveReadOnly = oldPort, oldPrivate, oldNoTunnel, oldReadOnly
		serveUIToken, serveAgentToken = oldUI, oldAgent
	}()
	serveUIToken, serveAgentToken = "ui", "agent"
	servePrivate, serveNoTunnel, serveReadOnly = false, false, false

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	servePort = port

	cmd := &cobra.Command{}
	cmd.Flags().Int("port", port, "")
	cmd.Flags().Bool("no-tunnel", false, "")
	cmd.Flags().Bool("private", false, "")
	if err := cmd.Flags().Set("port", fmt.Sprint(port)); err != nil {
		t.Fatal(err)
	}
	if err := runServe(cmd, nil); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("runServe with occupied explicit port: %v", err)
	}
}

func TestRunLogsErrorPathsAndDispatch(t *testing.T) {
	oldUnit, oldPriority, oldSince, oldTail := logsUnit, logsPriority, logsSince, logsTail
	oldFollow, oldPrevious, oldContainer := logsFollow, logsPrevious, logsContainer
	defer func() {
		logsUnit, logsPriority, logsSince, logsTail = oldUnit, oldPriority, oldSince, oldTail
		logsFollow, logsPrevious, logsContainer = oldFollow, oldPrevious, oldContainer
	}()

	if err := runLogs(nil, []string{"bogus", "name"}); err == nil || !strings.Contains(err.Error(), "unsupported log type") {
		t.Fatalf("unsupported log type: %v", err)
	}

	bin := t.TempDir()
	argsFile := filepath.Join(bin, "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	logsUnit, logsPriority, logsSince, logsTail, logsFollow = "docker.service", "err", "10m", 50, false
	if err := runLogs(nil, []string{"host", "ignored"}); err != nil {
		t.Fatalf("host logs: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-u", "docker.service", "-p", "err", "--since", "10m", "-n", "50"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("journalctl args missing %q: %q", want, args)
		}
	}
	if strings.Contains(string(args), "-f") {
		t.Errorf("non-follow mode passed -f: %q", args)
	}

	logsFollow = true
	if err := runLogs(nil, []string{"host", "ignored"}); err != nil {
		t.Fatalf("host logs follow: %v", err)
	}
	args, _ = os.ReadFile(argsFile)
	if !strings.Contains(string(args), "-f") || strings.Contains(string(args), "-n") {
		t.Errorf("follow mode args wrong: %q", args)
	}

	// A failing journalctl must surface as an error.
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := getHostLogs(); err == nil {
		t.Error("failing journalctl should return an error")
	}

	// Docker: invalid DOCKER_HOST fails while constructing the client.
	t.Setenv("DOCKER_HOST", "://bad-host")
	if err := getContainerLogs("some-container"); err == nil {
		t.Error("invalid DOCKER_HOST should fail client creation")
	}

	// Kubernetes: an unparsable kubeconfig fails before any API call.
	badCfg := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(badCfg, []byte("::: not: valid: yaml: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", badCfg)
	logsNamespace, logsContainer, logsPrevious, logsSince = "default", "app", true, "10m"
	if err := getPodLogs("some-pod"); err == nil {
		t.Error("invalid kubeconfig should fail config loading")
	}
}

func TestRunURLLocalState(t *testing.T) {
	oldNoToken, oldRaw := urlNoToken, urlRaw
	defer func() { urlNoToken, urlRaw = oldNoToken, oldRaw }()
	urlNoToken, urlRaw = false, false

	dir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", dir)
	t.Setenv("PATH", t.TempDir()) // no journalctl fallback available

	if err := runURL(nil, nil); err == nil || !strings.Contains(err.Error(), "no public URL") {
		t.Fatalf("missing state should error: %v", err)
	}

	if err := runstate.Update(func(s *runstate.State) {
		s.TunnelURL = "https://abc.trycloudflare.com/"
		s.Token = "secret-token"
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := captureOutput(t, func() {
		if err := runURL(nil, nil); err != nil {
			t.Errorf("runURL: %v", err)
		}
	})
	if !strings.Contains(out, "https://abc.trycloudflare.com/?token=secret-token") {
		t.Errorf("URL output missing token: %q", out)
	}

	urlRaw, urlNoToken = true, true
	out, _ = captureOutput(t, func() {
		if err := runURL(nil, nil); err != nil {
			t.Errorf("runURL raw: %v", err)
		}
	})
	if strings.TrimSpace(out) != "https://abc.trycloudflare.com/" {
		t.Errorf("raw no-token URL = %q", out)
	}

	urlNoToken = false
	out, _ = captureOutput(t, func() {
		if err := runURL(nil, nil); err != nil {
			t.Errorf("runURL raw with token: %v", err)
		}
	})
	if strings.TrimSpace(out) != "https://abc.trycloudflare.com/?token=secret-token" {
		t.Errorf("raw URL with token = %q", out)
	}

	// Fallback to the journal when the state file has no tunnel URL.
	if err := runstate.Update(func(s *runstate.State) { s.TunnelURL = "" }); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	journal := "#!/bin/sh\necho 'https://journal.trycloudflare.com'\n"
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	urlRaw = true
	out, _ = captureOutput(t, func() {
		if err := runURL(nil, nil); err != nil {
			t.Errorf("runURL journal fallback: %v", err)
		}
	})
	if strings.TrimSpace(out) != "https://journal.trycloudflare.com/?token=secret-token" {
		t.Errorf("journal fallback URL = %q", out)
	}
	urlNoToken = true
	out, _ = captureOutput(t, func() {
		if err := runURL(nil, nil); err != nil {
			t.Errorf("runURL journal fallback raw: %v", err)
		}
	})
	if strings.TrimSpace(out) != "https://journal.trycloudflare.com" {
		t.Errorf("journal fallback raw URL = %q", out)
	}
	if got := scrapeJournalURL(); got != "https://journal.trycloudflare.com" {
		t.Errorf("scrapeJournalURL() = %q", got)
	}

	// Unreadable and malformed state files are errors.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFRACANVAS_STATE_DIR", blocked)
	if err := runURL(nil, nil); err == nil || !strings.Contains(err.Error(), "read state") {
		t.Fatalf("unreadable state dir should error: %v", err)
	}
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFRACANVAS_STATE_DIR", badDir)
	if err := runURL(nil, nil); err == nil || !strings.Contains(err.Error(), "read state") {
		t.Fatalf("malformed state should error: %v", err)
	}
}

func TestRunAgentErrorPaths(t *testing.T) {
	oldConfig, oldQuiet := configFile, quiet
	defer func() { configFile, quiet = oldConfig, oldQuiet }()
	quiet = true

	configFile = filepath.Join(t.TempDir(), "does-not-exist.yaml")
	if err := runAgent(nil, nil); err == nil || !strings.Contains(err.Error(), "failed to load configuration") {
		t.Fatalf("missing config file: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("backend_url: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	configFile = bad
	if err := runAgent(nil, nil); err == nil || !strings.Contains(err.Error(), "failed to load configuration") {
		t.Fatalf("invalid yaml: %v", err)
	}
	invalidScope := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(invalidScope, []byte("backend_url: http://localhost:8080\nauth_token: tok\nscope: [bogus]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configFile = invalidScope
	if err := runAgent(nil, nil); err == nil || !strings.Contains(err.Error(), "invalid configuration") {
		t.Fatalf("invalid config: %v", err)
	}
}

func TestFormatOutputAllFormats(t *testing.T) {
	oldFormat, oldQuiet := outputFormat, quiet
	defer func() { outputFormat, quiet = oldFormat, oldQuiet }()
	quiet = true

	snapshot := &models.InfraSnapshot{
		Timestamp: time.Now(),
		HostID:    "h1",
		Entities: map[string]models.Entity{
			"h1": &models.Host{BaseEntity: models.BaseEntity{ID: "h1", Type: models.EntityTypeHost, Health: models.HealthHealthy}, Hostname: "host"},
		},
		Relations: []models.Relation{},
	}
	for _, format := range []string{"json", "yaml", "table", "graph"} {
		outputFormat = format
		out, _ := captureOutput(t, func() {
			if err := formatOutput(snapshot); err != nil {
				t.Errorf("formatOutput(%s): %v", format, err)
			}
		})
		if strings.TrimSpace(out) == "" {
			t.Errorf("formatOutput(%s) produced no output", format)
		}
	}
	for _, format := range []string{"table", "graph"} {
		outputFormat = format
		if err := formatOutput([]models.Entity{}); err == nil {
			t.Errorf("formatOutput(%s) should reject non-snapshot data", format)
		}
	}
	outputFormat = "bogus"
	if err := formatOutput(snapshot); err == nil || !strings.Contains(err.Error(), "unsupported output format") {
		t.Fatalf("unsupported format: %v", err)
	}
}

func TestEmptyScopeCommands(t *testing.T) {
	oldScope, oldQuiet, oldFormat := scope, quiet, outputFormat
	oldOutput, oldExportFormat := exportOutput, exportFormat
	defer func() {
		scope, quiet, outputFormat = oldScope, oldQuiet, oldFormat
		exportOutput, exportFormat = oldOutput, oldExportFormat
	}()
	scope, quiet = []string{}, true

	// Discover with no layers is a fast, fully offline path.
	for _, format := range []string{"json", "yaml", "table", "graph"} {
		outputFormat = format
		out, stderr := captureOutput(t, func() {
			if err := runDiscover(nil, nil); err != nil {
				t.Errorf("runDiscover(%s): %v", format, err)
			}
		})
		if strings.TrimSpace(out) == "" || strings.TrimSpace(stderr) != "" {
			t.Errorf("runDiscover(%s): stdout=%q stderr=%q", format, out, stderr)
		}
	}
	quiet = false
	outputFormat = "json"
	out, stderr := captureOutput(t, func() {
		if err := runDiscover(nil, nil); err != nil {
			t.Errorf("runDiscover verbose: %v", err)
		}
	})
	if !strings.Contains(stderr, "Starting infrastructure discovery") || !strings.Contains(stderr, "Discovery completed") {
		t.Errorf("runDiscover verbose messages missing: %q / %q", out, stderr)
	}
	quiet = true

	// Export to temp files in each format, plus stdout and error paths.
	dir := t.TempDir()
	for i, format := range []string{"json", "yaml", "graph"} {
		exportFormat, exportOutput = format, filepath.Join(dir, fmt.Sprintf("out%d", i))
		if err := runExport(nil, nil); err != nil {
			t.Fatalf("runExport(%s): %v", format, err)
		}
		b, err := os.ReadFile(exportOutput)
		if err != nil || len(b) == 0 {
			t.Errorf("export %s wrote nothing: %v", format, err)
		}
	}
	if !quiet {
		t.Fatal("test precondition broken")
	}
	quiet = false
	exportFormat, exportOutput = "json", ""
	out, stderr = captureOutput(t, func() {
		if err := runExport(nil, nil); err != nil {
			t.Errorf("runExport stdout: %v", err)
		}
	})
	if strings.TrimSpace(out) == "" || !strings.Contains(stderr, "Exporting infrastructure data") || strings.Contains(stderr, "Data exported to") {
		t.Errorf("runExport stdout/verbose wrong: %q / %q", out, stderr)
	}
	exportOutput = filepath.Join(dir, "verbose.json")
	_, stderr = captureOutput(t, func() {
		if err := runExport(nil, nil); err != nil {
			t.Errorf("runExport verbose file: %v", err)
		}
	})
	if !strings.Contains(stderr, "Data exported to") {
		t.Errorf("runExport verbose file message missing: %q", stderr)
	}
	quiet = true

	exportFormat, exportOutput = "bogus", filepath.Join(dir, "bad")
	if err := runExport(nil, nil); err == nil || !strings.Contains(err.Error(), "unsupported export format") {
		t.Fatalf("unsupported export format: %v", err)
	}
	exportFormat, exportOutput = "json", filepath.Join(dir, "missing", "out.json")
	if err := runExport(nil, nil); err == nil || !strings.Contains(err.Error(), "failed to create output file") {
		t.Fatalf("unwritable export path: %v", err)
	}

	// Diagnose with no layers.
	out, stderr = captureOutput(t, func() {
		if err := runDiagnose(nil, nil); err != nil {
			t.Errorf("runDiagnose: %v", err)
		}
	})
	if !strings.Contains(out, "Infrastructure Health Summary") || strings.TrimSpace(stderr) != "" {
		t.Errorf("runDiagnose output wrong: %q / %q", out, stderr)
	}
	quiet = false
	_, stderr = captureOutput(t, func() {
		if err := runDiagnose(nil, nil); err != nil {
			t.Errorf("runDiagnose verbose: %v", err)
		}
	})
	if !strings.Contains(stderr, "Running infrastructure diagnostics") {
		t.Errorf("runDiagnose verbose message missing: %q", stderr)
	}
	quiet = true

	// Targeted discovery helper with no layers.
	snap, err := executeTargetedDiscovery([]string{})
	if err != nil || snap == nil {
		t.Fatalf("executeTargetedDiscovery: %#v, %v", snap, err)
	}
}

func TestDisplayEntityHealthAndRecommendations(t *testing.T) {
	healthCalc := health.NewCalculator()
	entities := []models.Entity{
		&models.Host{BaseEntity: models.BaseEntity{ID: "h", Type: models.EntityTypeHost, Health: models.HealthDegraded}, Hostname: "host-a", CPUUsagePercent: 95},
		&models.Container{BaseEntity: models.BaseEntity{ID: "c", Type: models.EntityTypeContainer, Health: models.HealthUnhealthy}, Name: "web", State: "exited"},
		&models.Deployment{BaseEntity: models.BaseEntity{ID: "d", Type: models.EntityTypeDeployment, Health: models.HealthDegraded}, Name: "api", Namespace: "prod", Replicas: 3, AvailableReplicas: 1},
	}
	for _, e := range entities {
		out, _ := captureOutput(t, func() { displayEntityHealth(e, healthCalc) })
		if !strings.Contains(out, e.GetID()) || !strings.Contains(out, "Status:") || !strings.Contains(out, "Reasons:") {
			t.Errorf("displayEntityHealth(%s) missing detail: %q", e.GetID(), out)
		}
	}

	unhealthy := []models.Entity{
		&models.Container{BaseEntity: models.BaseEntity{ID: "c1"}, Name: "web", State: "exited"},
		&models.Container{BaseEntity: models.BaseEntity{ID: "c2"}, Name: "db", State: "dead"},
		&models.Pod{BaseEntity: models.BaseEntity{ID: "p1"}, Name: "api", Namespace: "prod", Phase: "Failed"},
		&models.Deployment{BaseEntity: models.BaseEntity{ID: "d1"}, Name: "worker", Namespace: "prod", Replicas: 2, AvailableReplicas: 0},
		&models.Node{BaseEntity: models.BaseEntity{ID: "n1"}, Name: "node-a", Status: "NotReady"},
	}
	degraded := []models.Entity{
		&models.Host{BaseEntity: models.BaseEntity{ID: "h1"}, Hostname: "host-a"},
		&models.Deployment{BaseEntity: models.BaseEntity{ID: "d2"}, Name: "scaled", Namespace: "prod", Replicas: 3, AvailableReplicas: 2},
	}
	out, _ := captureOutput(t, func() { displayRecommendations(unhealthy, degraded) })
	for _, want := range []string{
		"Restart container: web", "Remove and recreate container: db",
		"Check pod logs: kubectl logs api -n prod",
		"Check deployment status: kubectl describe deployment worker -n prod",
		"Investigate node: kubectl describe node node-a",
		"Review host resource usage on host-a",
		"Scale deployment or investigate pod failures: scaled",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("recommendation %q missing from %q", want, out)
		}
	}

	// No recommendations should be printed for unrelated states.
	out, _ = captureOutput(t, func() {
		displayRecommendations(
			[]models.Entity{&models.Container{BaseEntity: models.BaseEntity{ID: "ok"}, State: "running"}},
			[]models.Entity{&models.Deployment{BaseEntity: models.BaseEntity{ID: "ok2"}, Replicas: 1, AvailableReplicas: 1}},
		)
	})
	if strings.TrimSpace(out) != "" {
		t.Errorf("unexpected recommendations: %q", out)
	}
}

func TestRootExecuteSuccess(t *testing.T) {
	rootCmd.SetArgs([]string{"--help"})
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	captureOutput(t, func() {
		Execute()
	})
}

func TestApplyFiltersContainerStatusMismatch(t *testing.T) {
	oldNS, oldStatus, oldLabels := getNamespace, getStatus, getLabels
	defer func() { getNamespace, getStatus, getLabels = oldNS, oldStatus, oldLabels }()
	getNamespace, getStatus, getLabels = "", "running", nil
	container := &models.Container{BaseEntity: models.BaseEntity{ID: "c", Type: models.EntityTypeContainer}, Name: "web", State: "exited"}
	if got := applyFilters([]models.Entity{container}); len(got) != 0 {
		t.Errorf("container with wrong state should be filtered, got %#v", got)
	}
	if got := applyFilters(nil); len(got) != 0 {
		t.Errorf("nil input should produce no entities, got %#v", got)
	}
}
