package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

var restConfigForTest = rest.Config{Host: "http://127.0.0.1:1"}

func TestMachineIDAndResumeSecretPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", dir)
	t.Setenv("STATE_DIRECTORY", "")

	id := MachineID()
	if id == "" {
		t.Fatal("MachineID returned empty")
	}
	if again := MachineID(); again != id {
		t.Fatalf("MachineID is not stable: %q vs %q", id, again)
	}
	data, err := os.ReadFile(filepath.Join(dir, "machine-id"))
	if err != nil || strings.TrimSpace(string(data)) != id {
		t.Fatalf("machine-id file: %q (%v)", data, err)
	}

	if got := loadResumeSecret(); got != "" {
		t.Fatalf("initial resume secret = %q", got)
	}
	saveResumeSecret("persisted-secret")
	if got := loadResumeSecret(); got != "persisted-secret" {
		t.Fatalf("resume secret = %q", got)
	}

	// NewWSAgent without MachineIDOverride loads the persisted secret.
	a, err := NewWSAgent(&WSConfig{BackendURL: "ws://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if a.getResumeSecret() != "persisted-secret" {
		t.Fatalf("agent resume secret = %q", a.getResumeSecret())
	}
	// setResumeSecret on a real agent persists to disk and fires the callback.
	var seen string
	a.cfg.OnResumeSecret = func(s string) { seen = s }
	a.setResumeSecret("rotated")
	if got := loadResumeSecret(); got != "rotated" || seen != "rotated" {
		t.Fatalf("rotated secret: file=%q callback=%q", got, seen)
	}
}

func TestNewWSAgentWithKubeConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", dir)

	// A valid config produces a Kubernetes-only agent with scope forced to
	// kubernetes and an executor that has no host/docker layers.
	cfg := &WSConfig{BackendURL: "ws://example.com", KubeConfig: &restConfigForTest, MachineIDOverride: "m"}
	a, err := NewWSAgent(cfg)
	if err != nil {
		t.Fatalf("NewWSAgent with kubeconfig: %v", err)
	}
	if len(cfg.Scope) != 1 || cfg.Scope[0] != "kubernetes" {
		t.Fatalf("scope not forced to kubernetes: %#v", cfg.Scope)
	}
	if a.orch == nil || a.actionExecutor == nil {
		t.Fatal("kubernetes-only agent is missing dependencies")
	}

	// A malformed config fails while constructing the orchestrator.
	bad := rest.Config{Host: "://bad"}
	badCfg := &WSConfig{BackendURL: "ws://example.com", KubeConfig: &bad, MachineIDOverride: "m"}
	if _, err := NewWSAgent(badCfg); err == nil {
		t.Error("invalid kubeconfig should be rejected")
	}

}
