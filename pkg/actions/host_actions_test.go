package actions

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeHostFakeScript(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
}

// installHostFakeBinaries places deterministic systemctl/journalctl stand-ins
// at the front of PATH. The real PATH is kept so that sh/df/ps still resolve.
func installHostFakeBinaries(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	systemctl := `case "$1" in
  show)
    case "$2" in
      missing) echo "LoadState=not-found" ;;
      showfail) exit 3 ;;
      *) echo "LoadState=loaded" ;;
    esac ;;
  restart)
    case "$2" in
      restartfail) exit 1 ;;
      *) echo "restarted $2" ;;
    esac ;;
  is-active)
    case "$2" in
      inactive) echo "inactive"; exit 3 ;;
      *) echo "active" ;;
    esac ;;
  stop)
    case "$2" in
      stopfail) exit 1 ;;
      *) echo "stopped $2" ;;
    esac ;;
  start)
    case "$2" in
      startfail) exit 1 ;;
      *) echo "started $2" ;;
    esac ;;
  list-units) echo "running units" ;;
  status) echo "status of $2" ;;
  *) exit 0 ;;
esac
`
	writeHostFakeScript(t, dir, "systemctl", systemctl)
	writeHostFakeScript(t, dir, "journalctl", `echo "journal output for $*"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestHostValidateActionTableDriven(t *testing.T) {
	installHostFakeBinaries(t)
	h := NewHostExecutor()
	tests := []struct {
		name    string
		action  *Action
		wantErr string
	}{
		{name: "restart known service", action: &Action{Type: ActionRestartService, Target: ActionTarget{EntityID: "web"}}},
		{name: "stop known service", action: &Action{Type: ActionStopService, Target: ActionTarget{EntityID: "web"}}},
		{name: "start known service", action: &Action{Type: ActionStartService, Target: ActionTarget{EntityID: "web"}}},
		{name: "restart missing service", action: &Action{Type: ActionRestartService, Target: ActionTarget{EntityID: "missing"}}, wantErr: "service missing not found"},
		{name: "systemctl failure", action: &Action{Type: ActionStopService, Target: ActionTarget{EntityID: "showfail"}}, wantErr: "failed to check service existence"},
		{name: "kill invalid pid", action: &Action{Type: ActionKillProcess, Target: ActionTarget{EntityID: "abc"}}, wantErr: "invalid pid"},
		{name: "kill pid one", action: &Action{Type: ActionKillProcess, Target: ActionTarget{EntityID: "1"}}, wantErr: "invalid pid"},
		{name: "kill self", action: &Action{Type: ActionKillProcess, Target: ActionTarget{EntityID: strconv.Itoa(os.Getpid())}}, wantErr: "refusing to kill"},
		{name: "kill arbitrary pid validates", action: &Action{Type: ActionKillProcess, Target: ActionTarget{EntityID: "999999"}}},
		{name: "update agent", action: &Action{Type: ActionUpdateAgent}},
		{name: "disk usage", action: &Action{Type: ActionHostDiskUsage}},
		{name: "top processes", action: &Action{Type: ActionHostTopProcesses}},
		{name: "journal", action: &Action{Type: ActionHostJournalctl}},
		{name: "service status", action: &Action{Type: ActionHostSvcStatus}},
		{name: "unsupported", action: &Action{Type: ActionType("nope")}, wantErr: "unsupported host action type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := h.ValidateAction(tt.action)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateAction() unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateAction() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestHostExecuteActionTableDriven(t *testing.T) {
	installHostFakeBinaries(t)
	h := NewHostExecutor()
	ctx := context.Background()

	tests := []struct {
		name       string
		action     *Action
		wantOK     bool
		wantMsg    string
		wantErr    bool
		wantOutput string
	}{
		{name: "restart success", action: &Action{Type: ActionRestartService, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully restarted service web", wantOutput: "restarted web"},
		{name: "restart not active", action: &Action{Type: ActionRestartService, Target: ActionTarget{EntityID: "inactive"}}, wantMsg: "Service inactive restarted but is not active (status: inactive)", wantErr: true},
		{name: "restart command failure", action: &Action{Type: ActionRestartService, Target: ActionTarget{EntityID: "restartfail"}}, wantMsg: "Failed to restart service restartfail", wantErr: true},
		{name: "stop success", action: &Action{Type: ActionStopService, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully ran stop on service web"},
		{name: "stop failure", action: &Action{Type: ActionStopService, Target: ActionTarget{EntityID: "stopfail"}}, wantMsg: "Failed to stop service stopfail", wantErr: true},
		{name: "start success", action: &Action{Type: ActionStartService, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully ran start on service web"},
		{name: "start failure", action: &Action{Type: ActionStartService, Target: ActionTarget{EntityID: "startfail"}}, wantMsg: "Failed to start service startfail", wantErr: true},
		{name: "disk usage", action: &Action{Type: ActionHostDiskUsage}, wantOK: true, wantMsg: "OK"},
		{name: "top processes", action: &Action{Type: ActionHostTopProcesses}, wantOK: true, wantMsg: "OK"},
		{name: "service status all", action: &Action{Type: ActionHostSvcStatus}, wantOK: true, wantMsg: "OK", wantOutput: "running units"},
		{name: "service status specific", action: &Action{Type: ActionHostSvcStatus, Parameters: map[string]string{"service": "web"}}, wantOK: true, wantMsg: "OK", wantOutput: "status of web"},
		{name: "journal default lines", action: &Action{Type: ActionHostJournalctl}, wantOK: true, wantMsg: "OK", wantOutput: "journal output"},
		{name: "journal unit", action: &Action{Type: ActionHostJournalctl, Parameters: map[string]string{"unit": "web", "lines": "50"}}, wantOK: true, wantMsg: "OK", wantOutput: "journal output for -u web -n 50 --no-pager"},
		{name: "invalid lines", action: &Action{Type: ActionHostJournalctl, Parameters: map[string]string{"lines": "many"}}, wantMsg: "Invalid lines parameter"},
		{name: "unsupported", action: &Action{Type: ActionType("nope")}, wantMsg: "Unsupported action type", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			result, err := h.ExecuteAction(ctx, tt.action)
			if result == nil {
				t.Fatalf("ExecuteAction() result = nil, err = %v", err)
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("ExecuteAction() err = %v, wantErr %v", err, tt.wantErr)
			}
			if result.Success != tt.wantOK || result.Message != tt.wantMsg {
				t.Fatalf("result = (%v, %q), want (%v, %q)", result.Success, result.Message, tt.wantOK, tt.wantMsg)
			}
			if tt.wantOutput != "" && !strings.Contains(result.Output, tt.wantOutput) {
				t.Errorf("output %q missing %q", result.Output, tt.wantOutput)
			}
			if result.EndTime.Before(start) || result.StartTime.Before(start) {
				t.Errorf("bad timestamps: %#v", result)
			}
			if tt.name == "invalid lines" && result.Error != "lines must be a number" {
				t.Errorf("invalid lines error = %q", result.Error)
			}
		})
	}
}

func TestHostRunCommandHelpers(t *testing.T) {
	installHostFakeBinaries(t)
	h := NewHostExecutor()
	start := time.Now()

	if r, err := h.runCommand(context.Background(), "echo hello-from-shell", start); err != nil || !r.Success || !strings.Contains(r.Output, "hello-from-shell") {
		t.Fatalf("runCommand success = (%#v, %v)", r, err)
	}
	if r, err := h.runCommand(context.Background(), "exit 7", start); err != nil || r.Success || r.Message != "Command failed" {
		t.Fatalf("runCommand failure = (%#v, %v)", r, err)
	}
	if r, err := h.runArgv(context.Background(), start, "sh", "-c", "echo hello-from-argv"); err != nil || !r.Success || !strings.Contains(r.Output, "hello-from-argv") {
		t.Fatalf("runArgv success = (%#v, %v)", r, err)
	}
	if r, err := h.runArgv(context.Background(), start, "sh", "-c", "exit 8"); err != nil || r.Success || r.Message != "Command failed" {
		t.Fatalf("runArgv failure = (%#v, %v)", r, err)
	}
}

func TestHostKillProcess(t *testing.T) {
	h := NewHostExecutor()
	start := time.Now()

	for _, tt := range []struct {
		name    string
		pid     string
		signal  string
		wantErr bool
	}{
		{name: "invalid", pid: "abc", wantErr: true},
		{name: "pid one", pid: "1", wantErr: true},
		{name: "negative", pid: "-5", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := h.killProcess(tt.pid, tt.signal, start)
			if !tt.wantErr || err == nil || r.Success {
				t.Fatalf("killProcess() = (%#v, %v)", r, err)
			}
		})
	}

	for _, tt := range []struct{ name, signal string }{
		{name: "default SIGTERM", signal: ""},
		{name: "KILL", signal: "KILL"},
		{name: "numeric 9", signal: "9"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command("sleep", "30")
			if err := cmd.Start(); err != nil {
				t.Fatalf("start sleep: %v", err)
			}
			defer func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}()
			r, err := h.killProcess(strconv.Itoa(cmd.Process.Pid), tt.signal, time.Now())
			if err != nil || !r.Success {
				t.Fatalf("killProcess() = (%#v, %v)", r, err)
			}
			if !strings.Contains(r.Message, "pid "+strconv.Itoa(cmd.Process.Pid)) {
				t.Errorf("message = %q", r.Message)
			}
		})
	}

	// Signal to a pid that almost certainly does not exist.
	r, err := h.killProcess("999999", "", start)
	if err == nil || r.Success {
		t.Fatalf("killProcess(nonexistent) = (%#v, %v)", r, err)
	}
}

func TestHostUpdateAgentValidationPaths(t *testing.T) {
	h := NewHostExecutor()
	start := time.Now()

	for _, tt := range []struct {
		name    string
		params  map[string]string
		wantErr string
	}{
		{name: "plain http rejected", params: map[string]string{"binary_url": "http://example.com/bin"}, wantErr: "invalid binary_url"},
		{name: "missing sha256", params: map[string]string{"binary_url": "https://example.com/bin"}, wantErr: "missing sha256"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := h.updateAgent(context.Background(), tt.params, start)
			if err == nil || r.Success || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("updateAgent() = (%#v, %v)", r, err)
			}
		})
	}
}

func TestFetchExpectedSHA256TableDriven(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		filename string
		wantHash string
		wantErr  string
	}{
		{name: "plain entry", status: 200, body: "aaa  infracanvas-linux-amd64\nbbb  other\n", filename: "infracanvas-linux-amd64", wantHash: "aaa"},
		{name: "binary mode entry", status: 200, body: "ccc *infracanvas-darwin-arm64\n", filename: "infracanvas-darwin-arm64", wantHash: "ccc"},
		{name: "no matching entry", status: 200, body: "aaa  other\n", filename: "infracanvas", wantErr: "no checksum entry"},
		{name: "http error", status: 404, body: "", filename: "infracanvas", wantErr: "HTTP 404"},
		{name: "malformed lines ignored", status: 200, body: "not-enough-fields\nddd  infracanvas\n", filename: "infracanvas", wantHash: "ddd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, tt.body)
			}))
			defer server.Close()

			got, err := fetchExpectedSHA256(context.Background(), server.URL, tt.filename)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("fetchExpectedSHA256() = (%q, %v), want %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.wantHash {
				t.Fatalf("fetchExpectedSHA256() = (%q, %v), want %q", got, err, tt.wantHash)
			}
		})
	}

	t.Run("transport error", func(t *testing.T) {
		_, err := fetchExpectedSHA256(context.Background(), "http://127.0.0.1:1/checksums.txt", "infracanvas")
		if err == nil || !strings.Contains(err.Error(), "fetch ") {
			t.Fatalf("fetchExpectedSHA256() error = %v", err)
		}
	})
}
