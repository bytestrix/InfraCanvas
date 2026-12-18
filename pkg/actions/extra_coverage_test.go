package actions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

func TestNewDockerExecutorInvalidHost(t *testing.T) {
	t.Setenv("DOCKER_HOST", "not a valid host")
	if _, err := NewDockerExecutor(); err == nil {
		t.Fatal("expected error for invalid DOCKER_HOST")
	}
}

func TestHostDetectServiceName(t *testing.T) {
	dir := t.TempDir()
	script := `if [ "$1" = "is-active" ]; then
  if [ "$2" = "infracanvas-agent" ]; then
    echo "inactive"; exit 3
  fi
  if [ "$2" = "infracanvas" ]; then
    echo "active"; exit 0
  fi
fi
`
	writeHostFakeScript(t, dir, "systemctl", script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	h := NewHostExecutor()
	if got := h.detectServiceName(); got != "infracanvas" {
		t.Fatalf("detectServiceName() = %q, want infracanvas", got)
	}
}

func TestHostUpdateAgentDownloadErrorPaths(t *testing.T) {
	start := time.Now()
	h := NewHostExecutor()

	t.Run("connection refused", func(t *testing.T) {
		r, err := h.updateAgent(context.Background(), map[string]string{
			"binary_url": "https://127.0.0.1:1/infracanvas",
			"sha256":     strings.Repeat("a", 64),
		}, start)
		if err == nil || r.Success || !strings.Contains(err.Error(), "download") {
			t.Fatalf("updateAgent() = (%#v, %v)", r, err)
		}
	})

	for _, tt := range []struct {
		name       string
		status     int
		body       string
		sha256     string
		wantErrMsg string
	}{
		{name: "http status", status: http.StatusNotFound, body: "", sha256: strings.Repeat("a", 64), wantErrMsg: "HTTP 404"},
		{name: "checksum mismatch", status: http.StatusOK, body: "not-the-binary", sha256: strings.Repeat("b", 64), wantErrMsg: "checksum mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			old := http.DefaultClient
			http.DefaultClient = server.Client()
			defer func() { http.DefaultClient = old }()

			r, err := h.updateAgent(context.Background(), map[string]string{
				"binary_url": server.URL + "/infracanvas",
				"sha256":     tt.sha256,
			}, start)
			if err == nil || r.Success || !strings.Contains(err.Error(), tt.wantErrMsg) {
				t.Fatalf("updateAgent() = (%#v, %v), want %q", r, err, tt.wantErrMsg)
			}
		})
	}
}

func TestK8sDeleteFailures(t *testing.T) {
	// Extend the fake API with a delete-failing resource by using a dedicated
	// server: any path containing "deletefail" returns 500.
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	_ = k

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "deletefail") {
			writeK8sError(w, http.StatusInternalServerError, "delete failed")
			return
		}
		newFakeK8sAPI().ServeHTTP(w, r)
	}))
	defer server.Close()
	failing, err := NewKubernetesExecutorFromConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, tt := range []struct {
		name, typ, want string
	}{
		{name: "pod", typ: string(ActionK8sDeletePod), want: "Failed to delete pod deletefail"},
		{name: "job", typ: string(ActionK8sDeleteJob), want: "Failed to delete job deletefail"},
		{name: "deployment", typ: string(ActionK8sDeleteDeployment), want: "Failed to delete deployment deletefail"},
		{name: "statefulset", typ: string(ActionK8sDeleteStatefulSet), want: "Failed to delete statefulset deletefail"},
		{name: "service", typ: string(ActionK8sDeleteService), want: "Failed to delete service deletefail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := failing.ExecuteAction(ctx, &Action{Type: ActionType(tt.typ), Target: ActionTarget{EntityID: "deletefail"}})
			if err == nil || r == nil || r.Success || r.Message != tt.want {
				t.Fatalf("ExecuteAction() = (%#v, %v)", r, err)
			}
		})
	}
}

func TestK8sWaitForRolloutBranches(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)

	if err := k.waitForRollout(context.Background(), "prod", "notfound"); err == nil {
		t.Fatal("expected error for missing deployment")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := k.waitForRollout(ctx, "prod", "pending"); err == nil {
		t.Fatal("expected deadline exceeded while rollout is pending")
	}
}

func TestK8sApplyClusterScopedManifest(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	manifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-cluster
`
	r, err := k.applyManifest(context.Background(), manifest, time.Now())
	if err != nil || !r.Success || r.Message != "Applied 1 resource(s)" {
		t.Fatalf("applyManifest() = (%#v, %v)", r, err)
	}
	if api.count(http.MethodPatch, "/api/v1/configmaps/cm-cluster") == 0 {
		t.Errorf("expected cluster-scoped patch: %#v", api.seen)
	}
}

func TestK8sRolloutUndoMoreErrors(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)

	// Missing replicasets: the fake returns an empty list for "no-rs".
	r, err := k.RolloutUndo(context.Background(), "prod", "web", 99)
	if err == nil || r.Success || r.Message != "No previous revision found" {
		t.Fatalf("RolloutUndo() = (%#v, %v)", r, err)
	}
}
