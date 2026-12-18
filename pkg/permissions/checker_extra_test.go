package permissions

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeKubeconfig writes a minimal kubeconfig pointing at serverURL.
func writeKubeconfig(t *testing.T, serverURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	contents := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: fake-token
`, serverURL)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeKubeServer(forbidden map[string]bool) *httptest.Server {
	kindFor := map[string]string{
		"/api/v1/nodes":             "NodeList",
		"/api/v1/pods":              "PodList",
		"/apis/apps/v1/deployments": "DeploymentList",
		"/api/v1/services":          "ServiceList",
		"/api/v1/events":            "EventList",
	}
	apiVersionFor := map[string]string{
		"/api/v1/nodes":             "v1",
		"/api/v1/pods":              "v1",
		"/apis/apps/v1/deployments": "apps/v1",
		"/api/v1/services":          "v1",
		"/api/v1/events":            "v1",
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"major":"1","minor":"28","gitVersion":"v1.28.0"}`))
			return
		}
		kind, ok := kindFor[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if forbidden[r.URL.Path] {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"apiVersion":%q,"kind":%q,"metadata":{},"items":[]}`, apiVersionFor[r.URL.Path], kind)
	}))
}

func TestExtraValidatePermissionsScopes(t *testing.T) {
	t.Run("empty and unknown scopes add no checks", func(t *testing.T) {
		c := NewChecker()
		for _, scopes := range [][]string{nil, {}, {"bogus"}, {"K8S"}} {
			checks := c.ValidatePermissions(scopes)
			if len(checks) != 0 {
				t.Fatalf("scopes %v produced checks: %+v", scopes, checks)
			}
		}
	})

	t.Run("kubernetes and k8s aliases produce identical checks", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		t.Setenv("KUBERNETES_SERVICE_PORT", "")
		t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent"))
		t.Setenv("HOME", t.TempDir())

		c1 := NewChecker()
		viaK8s := c1.ValidatePermissions([]string{"kubernetes"})
		c2 := NewChecker()
		viaFull := c2.ValidatePermissions([]string{"k8s"})

		if len(viaK8s) != 1 || len(viaFull) != 1 {
			t.Fatalf("want one kubeconfig check each, got %v and %v", viaK8s, viaFull)
		}
		for _, checks := range [][]PermissionCheck{viaK8s, viaFull} {
			check := checks[0]
			if check.Layer != "kubernetes" || check.Operation != "kubeconfig" || !check.Required ||
				check.Available || check.Level != PermissionNone {
				t.Errorf("unexpected kubeconfig check: %+v", check)
			}
			if check.Suggestion == "" || check.Message == "" {
				t.Errorf("missing message/suggestion: %+v", check)
			}
		}
	})

	t.Run("host scope adds five structural checks", func(t *testing.T) {
		c := NewChecker()
		checks := c.ValidatePermissions([]string{"host"})
		if len(checks) != 5 {
			t.Fatalf("want 5 host checks, got %d: %+v", len(checks), checks)
		}
		wantOps := []string{"read_os_info", "read_proc", "systemd_access", "journal_access", "elevated_access"}
		wantRequired := []bool{true, true, false, false, false}
		for i, check := range checks {
			if check.Layer != "host" || check.Operation != wantOps[i] || check.Required != wantRequired[i] {
				t.Errorf("check %d = %+v", i, check)
			}
			if check.Message == "" || check.Suggestion == "" {
				t.Errorf("check %d missing message/suggestion", i)
			}
			// Elevated access is the only partial-level check.
			if i == 4 && check.Level != PermissionFull && check.Level != PermissionPartial {
				t.Errorf("elevated_access level = %q", check.Level)
			}
		}
	})

	t.Run("duplicate scopes replace previous checks", func(t *testing.T) {
		c := NewChecker()
		c.ValidatePermissions([]string{"host"})
		checks := c.ValidatePermissions([]string{"bogus"})
		if len(checks) != 0 {
			t.Fatalf("checks should have been reset, got %+v", checks)
		}
	})
}

func TestExtraDockerPermissions(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	c := NewChecker()
	checks := c.ValidatePermissions([]string{"docker"})
	if len(checks) != 2 {
		t.Fatalf("want 2 docker checks, got %d: %+v", len(checks), checks)
	}
	for i, check := range checks {
		if check.Layer != "docker" || !check.Required || check.Available || check.Level != PermissionNone {
			t.Errorf("docker check %d = %+v", i, check)
		}
	}
	if checks[0].Operation != "docker_socket" || checks[1].Operation != "docker_api" {
		t.Errorf("unexpected docker operations: %+v", checks)
	}
	if !strings.Contains(checks[0].Message, "DOCKER_HOST") {
		t.Errorf("message should mention DOCKER_HOST: %q", checks[0].Message)
	}
}

func TestExtraKubernetesPermissionsWithFakeAPI(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")

	t.Run("all resources allowed", func(t *testing.T) {
		srv := fakeKubeServer(nil)
		defer srv.Close()
		t.Setenv("KUBECONFIG", writeKubeconfig(t, srv.URL))
		c := NewChecker()
		checks := c.ValidatePermissions([]string{"kubernetes"})
		if len(checks) != 7 { // kubeconfig + api + 5 resources
			t.Fatalf("want 7 checks, got %d: %+v", len(checks), checks)
		}
		for i, check := range checks {
			if !check.Available || check.Level != PermissionFull {
				t.Errorf("check %d (%s) not available: %+v", i, check.Operation, check)
			}
		}
		wantOps := []string{"kubeconfig", "k8s_api", "list_nodes", "list_pods", "list_deployments", "list_services", "list_events"}
		for i, op := range wantOps {
			if checks[i].Operation != op {
				t.Errorf("check %d operation = %q, want %q", i, checks[i].Operation, op)
			}
		}
		// Only list_pods is required among the resource checks.
		for _, check := range checks {
			wantRequired := check.Operation == "kubeconfig" || check.Operation == "k8s_api" || check.Operation == "list_pods"
			if check.Required != wantRequired {
				t.Errorf("check %s Required = %v, want %v", check.Operation, check.Required, wantRequired)
			}
		}
	})

	t.Run("some resources forbidden", func(t *testing.T) {
		srv := fakeKubeServer(map[string]bool{
			"/api/v1/nodes": true, "/apis/apps/v1/deployments": true, "/api/v1/events": true,
		})
		defer srv.Close()
		t.Setenv("KUBECONFIG", writeKubeconfig(t, srv.URL))
		c := NewChecker()
		checks := c.ValidatePermissions([]string{"kubernetes"})
		if len(checks) != 7 {
			t.Fatalf("want 7 checks, got %d", len(checks))
		}
		for _, check := range checks {
			switch check.Operation {
			case "list_nodes", "list_deployments", "list_events":
				if check.Available || check.Level != PermissionNone {
					t.Errorf("%s should be unavailable: %+v", check.Operation, check)
				}
			case "list_pods", "list_services":
				if !check.Available || check.Level != PermissionFull {
					t.Errorf("%s should be available: %+v", check.Operation, check)
				}
			}
		}
		if c.HasCriticalIssues() {
			t.Error("expected no critical issue: pods are readable, so none of the required checks fail")
		}
	})

	t.Run("api unreachable stops after two checks", func(t *testing.T) {
		t.Setenv("KUBECONFIG", writeKubeconfig(t, "http://127.0.0.1:1"))
		c := NewChecker()
		checks := c.ValidatePermissions([]string{"kubernetes"})
		if len(checks) != 2 {
			t.Fatalf("want 2 checks when API unreachable, got %d: %+v", len(checks), checks)
		}
		if checks[1].Operation != "k8s_api" || checks[1].Available {
			t.Errorf("k8s_api check = %+v", checks[1])
		}
		if !c.HasCriticalIssues() {
			t.Error("unavailable required k8s_api check should be critical")
		}
	})
}

func TestExtraKubeconfigPathAndLoad(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")

	c := NewChecker()

	t.Run("env kubeconfig path", func(t *testing.T) {
		path := writeKubeconfig(t, "http://127.0.0.1:1")
		t.Setenv("KUBECONFIG", path)
		if got := c.getKubeconfigPath(); got != path {
			t.Errorf("getKubeconfigPath = %q, want %q", got, path)
		}
		cfg, err := c.getKubeConfig()
		if err != nil || cfg == nil || cfg.Host != "http://127.0.0.1:1" {
			t.Errorf("getKubeConfig = %+v, %v", cfg, err)
		}
	})

	t.Run("default kubeconfig in home", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("KUBECONFIG", filepath.Join(home, "does-not-exist"))
		defaultPath := filepath.Join(home, ".kube", "config")
		if err := os.MkdirAll(filepath.Dir(defaultPath), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(writeKubeconfig(t, "http://127.0.0.1:2"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(defaultPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := c.getKubeconfigPath(); got != defaultPath {
			t.Errorf("getKubeconfigPath = %q, want %q", got, defaultPath)
		}
		cfg, err := c.getKubeConfig()
		if err != nil || cfg == nil || cfg.Host != "http://127.0.0.1:2" {
			t.Errorf("getKubeConfig = %+v, %v", cfg, err)
		}
	})

	t.Run("no kubeconfig anywhere", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
		if got := c.getKubeconfigPath(); got != "" {
			t.Errorf("getKubeconfigPath = %q, want empty", got)
		}
		if cfg, err := c.getKubeConfig(); err == nil || cfg != nil {
			t.Errorf("getKubeConfig = %+v, %v; want error", cfg, err)
		}
		available, config := c.canConnectToKubernetes()
		if available || config != nil {
			t.Errorf("canConnectToKubernetes = %v, %+v", available, config)
		}
	})

	t.Run("malformed env kubeconfig falls through to error", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "bad")
		if err := os.WriteFile(bad, []byte("not: [valid"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KUBECONFIG", bad)
		t.Setenv("HOME", t.TempDir())
		if cfg, err := c.getKubeConfig(); err == nil || cfg != nil {
			t.Errorf("getKubeConfig = %+v, %v; want error", cfg, err)
		}
	})
}

func TestExtraFileAndDirHelpers(t *testing.T) {
	c := NewChecker()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if !c.canReadFile(file) || !c.canAccessFile(file) {
		t.Error("existing readable file should be accessible")
	}
	if c.canReadFile(filepath.Join(dir, "missing")) || c.canAccessFile(filepath.Join(dir, "missing")) {
		t.Error("missing file should not be accessible")
	}
	if !c.canReadDir(dir) {
		t.Error("existing dir should be readable")
	}
	if c.canReadDir(file) {
		t.Error("a regular file is not a readable directory")
	}
}

func TestExtraSummaryAllLevelCombinations(t *testing.T) {
	tests := []struct {
		name                         string
		checks                       []PermissionCheck
		wantAvail, wantUnavail, wantPartial int
		wantCritical                 bool
	}{
		{
			name: "empty",
			wantCritical: false,
		},
		{
			name: "full available",
			checks: []PermissionCheck{{Available: true, Level: PermissionFull, Required: true}},
			wantAvail: 1,
		},
		{
			name: "partial available",
			checks: []PermissionCheck{{Available: true, Level: PermissionPartial, Required: false}},
			wantPartial: 1,
		},
		{
			name: "none available level but available flag",
			checks: []PermissionCheck{{Available: true, Level: PermissionNone, Required: false}},
		},
		{
			name: "unavailable required",
			checks: []PermissionCheck{{Available: false, Level: PermissionNone, Required: true}},
			wantUnavail: 1, wantCritical: true,
		},
		{
			name: "unavailable optional mixed",
			checks: []PermissionCheck{
				{Available: true, Level: PermissionFull},
				{Available: true, Level: PermissionPartial},
				{Available: false, Level: PermissionNone},
				{Available: false, Level: PermissionNone, Required: true},
			},
			wantAvail: 1, wantPartial: 1, wantUnavail: 2, wantCritical: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewChecker()
			c.checks = tt.checks
			a, u, p := c.GetSummary()
			if a != tt.wantAvail || u != tt.wantUnavail || p != tt.wantPartial {
				t.Errorf("GetSummary = (%d,%d,%d), want (%d,%d,%d)", a, u, p, tt.wantAvail, tt.wantUnavail, tt.wantPartial)
			}
			if got := c.HasCriticalIssues(); got != tt.wantCritical {
				t.Errorf("HasCriticalIssues = %v, want %v", got, tt.wantCritical)
			}
		})
	}
}

func TestExtraDockerSocketHelpers(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	c := NewChecker()
	if c.canAccessDockerSocket() {
		t.Error("unreachable DOCKER_HOST must report inaccessible")
	}
	if c.canConnectToDocker() {
		t.Error("canConnectToDocker should delegate to canAccessDockerSocket")
	}
}
