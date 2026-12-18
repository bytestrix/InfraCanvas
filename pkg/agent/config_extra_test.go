package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigLxdIntervalAndExtraValidation(t *testing.T) {
	cfg := &Config{}
	if got := cfg.GetLxdIntervalDuration(); got != 15*time.Second {
		t.Fatalf("default lxd interval = %v, want 15s", got)
	}
	cfg.LxdInterval = 9
	if got := cfg.GetLxdIntervalDuration(); got != 9*time.Second {
		t.Fatalf("lxd interval = %v, want 9s", got)
	}

	base := func() *Config {
		return &Config{
			BackendURL:         "http://localhost:8080",
			AuthToken:          "token",
			HostInterval:       10,
			DockerInterval:     15,
			KubernetesInterval: 20,
			HeartbeatInterval:  30,
			Scope:              []string{"host"},
		}
	}

	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{"docker interval zero", func(c *Config) { c.DockerInterval = 0 }, true},
		{"kubernetes interval zero", func(c *Config) { c.KubernetesInterval = 0 }, true},
		{"heartbeat interval zero", func(c *Config) { c.HeartbeatInterval = 0 }, true},
		{"lxd scope", func(c *Config) { c.Scope = []string{"lxd"} }, false},
		{"lxc scope", func(c *Config) { c.Scope = []string{"lxc"} }, false},
		{"all scopes", func(c *Config) { c.Scope = []string{"host", "docker", "kubernetes", "lxd", "lxc"} }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			tt.mutate(c)
			if err := c.Validate(); (err != nil) != tt.wantErr {
				t.Fatalf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigFromFile(t *testing.T) {
	for _, env := range []string{"RIX_BACKEND_URL", "RIX_AUTH_TOKEN", "RIX_AGENT_ID", "RIX_AGENT_NAME"} {
		t.Setenv(env, "")
	}

	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.yaml")
	content := `backend_url: http://file:9000
auth_token: file-token
host_interval: 11
docker_interval: 12
kubernetes_interval: 13
lxd_interval: 14
heartbeat_interval: 15
scope:
  - host
  - lxd
agent_id: file-id
agent_name: file-name
enable_redaction: false
enable_watchers: false
`
	if err := os.WriteFile(validPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(validPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.BackendURL != "http://file:9000" || cfg.AuthToken != "file-token" ||
		cfg.HostInterval != 11 || cfg.DockerInterval != 12 || cfg.KubernetesInterval != 13 ||
		cfg.LxdInterval != 14 || cfg.HeartbeatInterval != 15 ||
		len(cfg.Scope) != 2 || cfg.Scope[1] != "lxd" ||
		cfg.AgentID != "file-id" || cfg.AgentName != "file-name" ||
		cfg.EnableRedaction || cfg.EnableWatchers {
		t.Fatalf("file config was not loaded: %#v", cfg)
	}
	if got := cfg.GetLxdIntervalDuration(); got != 14*time.Second {
		t.Fatalf("lxd duration = %v", got)
	}

	// Environment variables override file values.
	t.Setenv("RIX_BACKEND_URL", "http://env:7777")
	t.Setenv("RIX_AGENT_NAME", "env-name")
	cfg, err = LoadConfig(validPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackendURL != "http://env:7777" || cfg.AgentName != "env-name" {
		t.Fatalf("env override failed: %#v", cfg)
	}

	badPath := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badPath, []byte("backend_url: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(badPath); err == nil {
		t.Error("malformed YAML should be an error")
	}
	if _, err := LoadConfig(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Error("missing config file should be an error")
	}
}
