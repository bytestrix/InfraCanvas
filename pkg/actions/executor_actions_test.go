package actions

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutorForKubernetesConstructor(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	e := NewActionExecutorForKubernetes(k)
	if e.KubernetesExecutor() != k {
		t.Fatal("KubernetesExecutor() did not return the injected executor")
	}
	if e.hostExecutor != nil || e.dockerExecutor != nil || e.lxdExecutor != nil {
		t.Fatal("cluster executor must not have host/docker/lxd executors")
	}
}

func TestExecutorExecuteKubernetesAdvancedRoutes(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	e := NewActionExecutorForKubernetes(k)
	ctx := context.Background()

	tests := []struct {
		name    string
		action  *Action
		wantMsg string
		wantErr bool
	}{
		{
			name: "update image",
			action: &Action{Type: ActionK8sUpdateImage, Target: ActionTarget{Layer: "kubernetes", EntityID: "web", Namespace: "prod"}, Parameters: map[string]string{"image": "new:2", "container": "web"}},
			wantMsg: "Successfully updated deployment web to image new:2",
		},
		{
			name: "update image missing parameter",
			action: &Action{Type: ActionK8sUpdateImage, Target: ActionTarget{Layer: "kubernetes", EntityID: "web"}},
			wantMsg: "Image parameter is required", wantErr: true,
		},
		{
			name: "rollout restart",
			action: &Action{Type: ActionK8sRolloutRestart, Target: ActionTarget{Layer: "kubernetes", EntityID: "web"}},
			wantMsg: "Successfully restarted deployment web",
		},
		{
			name: "rollout undo",
			action: &Action{Type: ActionK8sRolloutUndo, Target: ActionTarget{Layer: "kubernetes", EntityID: "web"}},
			wantMsg: "Successfully rolled back deployment web",
		},
		{
			name: "rollout status",
			action: &Action{Type: ActionK8sRolloutStatus, Target: ActionTarget{Layer: "kubernetes", EntityID: "web"}},
			wantMsg: "Rollout status: complete",
		},
		{
			name: "get logs",
			action: &Action{Type: ActionK8sGetLogs, Target: ActionTarget{Layer: "kubernetes", EntityID: "pod-a"}, Parameters: map[string]string{"container": "app"}},
			wantMsg: "Successfully retrieved logs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			r, err := e.ExecuteAction(ctx, tt.action)
			if r == nil {
				t.Fatalf("ExecuteAction() result nil, err %v", err)
			}
			if (err != nil) != tt.wantErr || r.Message != tt.wantMsg || r.Success == tt.wantErr {
				t.Fatalf("ExecuteAction() = (%#v, %v); want msg %q err %v", r, err, tt.wantMsg, tt.wantErr)
			}
			if r.EndTime.Before(start) {
				t.Errorf("bad timestamps: %#v", r)
			}
		})
	}
}

func TestExecutorExecuteRoutesEveryLayer(t *testing.T) {
	installHostFakeBinaries(t)
	dockerAPI := &fakeDockerAPI{}
	docker := newFakeDockerExecutor(t, dockerAPI)
	lxd := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
		return lxdTestResponse(200, `{"type":"sync","status_code":200,"metadata":{}}`), nil
	})
	k8sAPI := newFakeK8sAPI()
	k8s := newFakeK8sExecutor(t, k8sAPI)

	e := &ActionExecutor{
		hostExecutor:       NewHostExecutor(),
		dockerExecutor:     docker,
		lxdExecutor:        lxd,
		kubernetesExecutor: k8s,
	}
	ctx := context.Background()

	for _, tt := range []struct {
		name, msg string
		action    *Action
	}{
		{name: "host", msg: "OK", action: &Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "host", EntityID: "host"}}},
		{name: "docker", msg: "Successfully restarted container web", action: &Action{Type: ActionRestartContainer, Target: ActionTarget{Layer: "docker", EntityID: "web"}}},
		{name: "lxd", msg: "Successfully restarted container web", action: &Action{Type: ActionRestartContainer, Target: ActionTarget{Layer: "lxd", EntityID: "web"}}},
		{name: "kubernetes", msg: "Pod pod-a deleted (will be recreated by controller)", action: &Action{Type: ActionK8sDeletePod, Target: ActionTarget{Layer: "kubernetes", EntityID: "pod-a"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := e.ExecuteAction(ctx, tt.action)
			if err != nil || r == nil || !r.Success || r.Message != tt.msg {
				t.Fatalf("ExecuteAction() = (%#v, %v)", r, err)
			}
		})
	}

	t.Run("lxd unavailable", func(t *testing.T) {
		withoutLXD := &ActionExecutor{hostExecutor: NewHostExecutor()}
		r, err := withoutLXD.ExecuteAction(ctx, &Action{Type: ActionRestartContainer, Target: ActionTarget{Layer: "lxd", EntityID: "web"}})
		if err == nil || r == nil || r.Success || r.Error != "lxd is not available" {
			t.Fatalf("ExecuteAction() = (%#v, %v)", r, err)
		}
	})
}

func TestExecutorDockerStreamingHelpers(t *testing.T) {
	nilExecutor := &ActionExecutor{}
	ctx := context.Background()

	if _, err := nilExecutor.DockerLogs(ctx, "web", 10); err == nil {
		t.Fatal("expected docker unavailable error")
	}
	if _, err := nilExecutor.DockerExec(ctx, "web", []string{"sh"}, 24, 80); err == nil {
		t.Fatal("expected docker unavailable error")
	}
	if err := nilExecutor.DockerExecResize(ctx, "exec", 24, 80); err == nil {
		t.Fatal("expected docker unavailable error")
	}

	api := &fakeDockerAPI{}
	e := &ActionExecutor{dockerExecutor: newFakeDockerExecutor(t, api)}
	reader, err := e.DockerLogs(ctx, "web", 25)
	if err != nil {
		t.Fatalf("DockerLogs() = %v", err)
	}
	data, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !strings.Contains(string(data), "container log line") {
		t.Fatalf("DockerLogs() data = %q, err %v", data, err)
	}
	if !api.saw(http.MethodGet, "tail=25") {
		t.Error("expected tail parameter to be forwarded")
	}

	sess, err := e.DockerExec(ctx, "web", []string{"/bin/sh"}, 30, 100)
	if err != nil || sess == nil || sess.ExecID != "exec-123" {
		t.Fatalf("DockerExec() = (%#v, %v)", sess, err)
	}
	sess.Attach.Close()
	if !api.saw(http.MethodPost, "/exec-123/resize?h=30&w=100") {
		t.Errorf("expected resize to be forwarded: %#v", api.requests)
	}
	if err := e.DockerExecResize(ctx, sess.ExecID, 40, 120); err != nil {
		t.Fatalf("DockerExecResize() = %v", err)
	}
}

func TestExecutorLXDExecHelpers(t *testing.T) {
	nilExecutor := &ActionExecutor{}
	ctx := context.Background()

	if _, err := nilExecutor.LXDExec(ctx, "web", nil, 24, 80); err == nil {
		t.Fatal("expected lxd unavailable error")
	}
	if err := nilExecutor.LXDExecResize(ctx, "exec", 24, 80); err == nil {
		t.Fatal("expected lxd unavailable error")
	}
	nilExecutor.LXDCloseExec("exec") // no-op

	socket := filepath.Join(t.TempDir(), "lxd.sock")
	startActionEchoWebsocketServer(t, socket)
	lxd := newLXDActionTestExecutor(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/exec") {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		return lxdTestResponse(200, `{"type":"sync","status_code":200,"operation":"/1.0/operations/op-9","metadata":{"fds":{"0":"data","control":"control"}}}`), nil
	})
	lxd.socketPath = socket
	e := &ActionExecutor{lxdExecutor: lxd}

	sess, err := e.LXDExec(ctx, "web", []string{"/bin/sh"}, 30, 100)
	if err != nil || sess == nil || sess.ExecID != "op-9" {
		t.Fatalf("LXDExec() = (%#v, %v)", sess, err)
	}
	sess.Attach.Close()
	if err := e.LXDExecResize(ctx, sess.ExecID, 40, 120); err != nil {
		t.Fatalf("LXDExecResize() = %v", err)
	}
	e.LXDCloseExec(sess.ExecID)
	e.LXDCloseExec(sess.ExecID) // idempotent
}

func TestExecutorKubernetesStreamHelpers(t *testing.T) {
	nilExecutor := &ActionExecutor{}
	ctx := context.Background()

	if _, err := nilExecutor.KubernetesExec(ctx, "prod", "pod", "", nil, io.Discard); err == nil {
		t.Fatal("expected kubernetes unavailable error")
	}
	if err := nilExecutor.StreamK8sPodLogs(ctx, "prod", "pod", "", 10, io.Discard); err == nil {
		t.Fatal("expected kubernetes unavailable error")
	}
	if nilExecutor.KubernetesExecutor() != nil {
		t.Fatal("expected nil KubernetesExecutor")
	}

	e := NewActionExecutorForKubernetes(&KubernetesExecutor{})
	if e.KubernetesExecutor() == nil {
		t.Fatal("expected non-nil executor")
	}

	// Build a working executor that has no real cluster access but a valid
	// REST config, so ExecInPod can construct an SPDY executor.
	serverExecutor := newFakeK8sExecutor(t, newFakeK8sAPI())
	e2 := NewActionExecutorForKubernetes(serverExecutor)
	sess, err := e2.KubernetesExec(ctx, "prod", "pod-a", "app", []string{"/bin/sh"}, io.Discard)
	if err != nil || sess == nil {
		t.Fatalf("KubernetesExec() = (%#v, %v)", sess, err)
	}
	_ = sess.Close()

	var buf strings.Builder
	if err := e2.StreamK8sPodLogs(ctx, "prod", "pod-a", "", 20, &buf); err != nil || !strings.Contains(buf.String(), "log line one") {
		t.Fatalf("StreamK8sPodLogs() = %v, output %q", err, buf.String())
	}
}

func TestNewActionExecutorWithAutoDiscoveryDisabled(t *testing.T) {
	e, err := NewActionExecutorWithLocalKubeconfigAutoDiscovery(false)
	if err != nil || e == nil {
		t.Fatalf("NewActionExecutorWithLocalKubeconfigAutoDiscovery(false) = (%#v, %v)", e, err)
	}
	// An all-nil executor must still report validation errors rather than panic.
	if err := e.ValidateAction(&Action{Type: ActionRestartService, Target: ActionTarget{Layer: "host", EntityID: "x"}}); err == nil {
		t.Fatal("expected host executor availability error")
	}
}
