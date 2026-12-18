package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"k8s.io/client-go/rest"

	"github.com/bytestrix/InfraCanvas/internal/models"
	"github.com/bytestrix/InfraCanvas/pkg/actions"
	"github.com/bytestrix/InfraCanvas/pkg/orchestrator"
	"github.com/bytestrix/InfraCanvas/pkg/output"
)

// newTestWSAgent builds a WSAgent whose orchestrator has an empty scope, so
// Discover returns an empty snapshot immediately without touching host state,
// Docker sockets or Kubernetes clusters.
var restConfigStub = rest.Config{Host: "http://127.0.0.1:1"}

func newTestWSAgent(t *testing.T) *WSAgent {
	t.Helper()
	return &WSAgent{
		cfg: &WSConfig{
			BackendURL:        "ws://127.0.0.1:1",
			Scope:             []string{},
			RefreshSeconds:    5,
			MachineIDOverride: "test-machine-id",
			QuietPairBanner:   true,
		},
		orch:         orchestrator.NewOrchestrator(false),
		resumeSecret: "test-resume-secret",
	}
}

func newTestActionExecutor(t *testing.T) *actions.ActionExecutor {
	t.Helper()
	ex, err := actions.NewActionExecutorWithLocalKubeconfigAutoDiscovery(false)
	if err != nil {
		t.Fatalf("action executor: %v", err)
	}
	return ex
}

func TestWSDefaultConfigAndNewWSAgent(t *testing.T) {
	cfg := DefaultWSConfig()
	if cfg.BackendURL != "ws://localhost:8080" || cfg.RefreshSeconds != 30 ||
		!cfg.EnableRedaction || !cfg.AutoDiscoverLocalKubeconfig ||
		len(cfg.Scope) != 2 || cfg.Scope[0] != "host" || cfg.Scope[1] != "docker" {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}

	if _, err := NewWSAgent(&WSConfig{}); err == nil {
		t.Fatal("empty BackendURL should be rejected")
	}

	clamp := &WSConfig{BackendURL: "ws://example.com", RefreshSeconds: 1, MachineIDOverride: "m"}
	a, err := NewWSAgent(clamp)
	if err != nil {
		t.Fatalf("NewWSAgent: %v", err)
	}
	if clamp.RefreshSeconds != 5 {
		t.Fatalf("RefreshSeconds = %d, want clamped 5", clamp.RefreshSeconds)
	}
	if a.cfg != clamp || a.resumeSecret != "" {
		t.Fatalf("unexpected agent config/secret: %#v %q", a.cfg, a.resumeSecret)
	}

	emptyScope := &WSConfig{BackendURL: "ws://example.com", MachineIDOverride: "m"}
	a2, err := NewWSAgent(emptyScope)
	if err != nil {
		t.Fatalf("NewWSAgent (empty scope): %v", err)
	}
	if len(a2.cfg.Scope) != 2 || a2.cfg.Scope[0] != "host" {
		t.Fatalf("empty scope should default to host/docker: %#v", a2.cfg.Scope)
	}
}

func TestWSResumeSecret(t *testing.T) {
	a := &WSAgent{cfg: &WSConfig{MachineIDOverride: "m"}}
	if got := a.getResumeSecret(); got != "" {
		t.Fatalf("initial secret = %q", got)
	}

	var seen []string
	a.cfg.OnResumeSecret = func(s string) { seen = append(seen, s) }
	a.setResumeSecret("issued-secret")
	if got := a.getResumeSecret(); got != "issued-secret" {
		t.Fatalf("secret = %q, want issued-secret", got)
	}
	if len(seen) != 1 || seen[0] != "issued-secret" {
		t.Fatalf("OnResumeSecret calls = %#v", seen)
	}
}

func TestWSUtilities(t *testing.T) {
	// toWSURL
	urlCases := []struct{ base, path, want string }{
		{"http://localhost:8080", "/ws/agent", "ws://localhost:8080/ws/agent"},
		{"https://api.example.com/", "/ws/agent", "wss://api.example.com/ws/agent"},
		{"ws://localhost:8080/", "/ws", "ws://localhost:8080/ws"},
		{"wss://example.com", "/ws", "wss://example.com/ws"},
	}
	for _, c := range urlCases {
		if got := toWSURL(c.base, c.path); got != c.want {
			t.Errorf("toWSURL(%q,%q) = %q, want %q", c.base, c.path, got, c.want)
		}
	}

	// marshalEnvelope
	raw, err := marshalEnvelope("PING", map[string]string{"x": "y"})
	if err != nil {
		t.Fatal(err)
	}
	var env wsEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "PING" ||
		string(env.Data) != `{"x":"y"}` {
		t.Fatalf("marshalEnvelope = %s (%v)", raw, err)
	}
	if _, err := marshalEnvelope("BAD", make(chan int)); err == nil {
		t.Error("unmarshalable payload should error")
	}

	// atoi
	atoiCases := []struct {
		in   string
		want int
	}{
		{"", 0}, {"0", 0}, {"7", 7}, {"007", 7}, {"1234", 1234},
		{"-5", 0}, {"12a", 0}, {"1.5", 0}, {" 4", 0},
	}
	for _, c := range atoiCases {
		if got := atoi(c.in); got != c.want {
			t.Errorf("atoi(%q) = %d, want %d", c.in, got, c.want)
		}
	}

	// nodeChanged
	a := output.GraphNode{ID: "n", Label: "A", Health: "healthy"}
	b := output.GraphNode{ID: "n", Label: "A", Health: "degraded"}
	c := output.GraphNode{ID: "n", Label: "B", Health: "healthy"}
	if !nodeChanged(a, b) || !nodeChanged(a, c) || nodeChanged(a, a) {
		t.Error("nodeChanged did not detect label/health changes correctly")
	}

	// discoveryResult
	if err := discoveryResult(nil, errors.New("boom")); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("top-level error not propagated: %v", err)
	}
	snap := &models.InfraSnapshot{Metadata: models.SnapshotMetadata{Errors: []models.CollectionError{
		{Layer: "host", Message: "no proc"}, {Layer: "docker", Message: "no socket"},
	}}}
	err = discoveryResult(snap, nil)
	if err == nil || !strings.Contains(err.Error(), "host: no proc") || !strings.Contains(err.Error(), "docker: no socket") {
		t.Fatalf("layer errors not folded: %v", err)
	}
	if err := discoveryResult(&models.InfraSnapshot{}, nil); err != nil {
		t.Fatalf("clean snapshot should be nil: %v", err)
	}
	if err := discoveryResult(nil, nil); err != nil {
		t.Fatalf("nil snapshot/err should be nil: %v", err)
	}

	// normalizeEntityID extra cases
	normCases := []struct{ in, want string }{
		{"pod/ns/name", "name"},
		{"container:abc", "abc"},
		{"host:node:1", "1"},
		{"deployment/ns/app", "app"},
		{"plain", "plain"},
		{"", ""},
	}
	for _, tc := range normCases {
		if got := normalizeEntityID(tc.in); got != tc.want {
			t.Errorf("normalizeEntityID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// containsScope / contains
	scopes := []string{"host", "docker"}
	if !containsScope(scopes, "host") || !containsScope(scopes, "docker") || containsScope(scopes, "lxd") {
		t.Error("containsScope incorrect")
	}
	if !contains(scopes, "docker") || contains(scopes, "kubernetes") || contains(nil, "host") {
		t.Error("contains incorrect")
	}

	// printPairBanner is noisy but must not panic.
	printPairBanner("ABC123")
}

func TestMapFrontendActionTypeAll(t *testing.T) {
	tests := []struct {
		frontend string
		wantType actions.ActionType
		wantLay  string
	}{
		{"docker_restart_container", actions.ActionRestartContainer, "docker"},
		{"docker_stop_container", actions.ActionStopContainer, "docker"},
		{"docker_start_container", actions.ActionStartContainer, "docker"},
		{"lxd_restart_container", actions.ActionRestartContainer, "lxd"},
		{"lxd_stop_container", actions.ActionStopContainer, "lxd"},
		{"lxd_start_container", actions.ActionStartContainer, "lxd"},
		{"docker_update_container_image", actions.ActionDockerUpdateImage, "docker"},
		{"docker_pull_image", actions.ActionDockerPullImage, "docker"},
		{"docker_remove_image", actions.ActionDockerRemoveImage, "docker"},
		{"k8s_restart_deployment", actions.ActionK8sRolloutRestart, "kubernetes"},
		{"k8s_restart_statefulset", actions.ActionK8sRolloutRestart, "kubernetes"},
		{"k8s_restart_daemonset", actions.ActionK8sRolloutRestart, "kubernetes"},
		{"k8s_rollout_restart", actions.ActionK8sRolloutRestart, "kubernetes"},
		{"k8s_rollout_undo", actions.ActionK8sRolloutUndo, "kubernetes"},
		{"k8s_update_image", actions.ActionK8sUpdateImage, "kubernetes"},
		{"k8s_scale_deployment", actions.ActionK8sScaleDeployment, "kubernetes"},
		{"k8s_scale_statefulset", actions.ActionK8sScaleStatefulSet, "kubernetes"},
		{"k8s_get_logs", actions.ActionK8sGetLogs, "kubernetes"},
		{"k8s_delete_pod", actions.ActionK8sDeletePod, "kubernetes"},
		{"k8s_delete_job", actions.ActionK8sDeleteJob, "kubernetes"},
		{"k8s_delete_deployment", actions.ActionK8sDeleteDeployment, "kubernetes"},
		{"k8s_delete_service", actions.ActionK8sDeleteService, "kubernetes"},
		{"k8s_cordon_node", actions.ActionK8sCordonNode, "kubernetes"},
		{"k8s_uncordon_node", actions.ActionK8sUnCordonNode, "kubernetes"},
		{"k8s_drain_node", actions.ActionK8sDrainNode, "kubernetes"},
		{"k8s_get_configmap", actions.ActionK8sGetConfigMap, "kubernetes"},
		{"k8s_update_configmap", actions.ActionK8sUpdateConfigMap, "kubernetes"},
		{"k8s_get_secret", actions.ActionK8sGetSecret, "kubernetes"},
		{"k8s_update_secret", actions.ActionK8sUpdateSecret, "kubernetes"},
		{"k8s_apply_manifest", actions.ActionK8sApplyManifest, "kubernetes"},
		{"k8s_delete_resource", actions.ActionK8sDeleteResource, "kubernetes"},
		{"k8s_port_forward", actions.ActionK8sPortForward, "kubernetes"},
		{"k8s_stop_port_forward", actions.ActionK8sStopPortForward, "kubernetes"},
		{"update_agent", actions.ActionUpdateAgent, "host"},
		{"restart_service", actions.ActionRestartService, "host"},
		{"service_restart", actions.ActionRestartService, "host"},
		{"service_stop", actions.ActionStopService, "host"},
		{"service_start", actions.ActionStartService, "host"},
		{"process_kill", actions.ActionKillProcess, "host"},
		{"custom_action", actions.ActionType("custom_action"), ""},
		{"", actions.ActionType(""), ""},
	}
	for _, tt := range tests {
		gotType, gotLayer := mapFrontendActionType(tt.frontend)
		if gotType != tt.wantType || gotLayer != tt.wantLay {
			t.Errorf("mapFrontendActionType(%q) = (%s,%s), want (%s,%s)",
				tt.frontend, gotType, gotLayer, tt.wantType, tt.wantLay)
		}
	}
}

func TestWSNilConnectionSendPaths(t *testing.T) {
	a := newTestWSAgent(t)

	if err := a.send("PING", map[string]string{"ok": "yes"}); err == nil {
		t.Error("send with no connection should error")
	}
	if err := a.send("BAD", make(chan int)); err == nil {
		t.Error("send with unmarshalable data should error")
	}
	if err := a.sendRaw([]byte(`{"type":"PING"}`)); err == nil {
		t.Error("sendRaw with no connection should error")
	}

	// Helpers that marshal then send — all tolerate a nil connection.
	a.sendDiscoveryError(errors.New("discovery down"))
	if err := a.sendSnapshot(&output.GraphOutput{}); err == nil {
		t.Error("sendSnapshot with no connection should error")
	}
	if err := a.sendDiff(&GraphDiff{}); err == nil {
		t.Error("sendDiff with no connection should error")
	}
	a.sendLogData("r1", "c1", []string{"line"}, "", true)
	a.sendExecData("s1", []byte("hello"), "")
	a.sendExecEnd("s1")
	a.sendActionResult("a1", true, "done", "", nil)
	a.sendActionProgress("a1", "success", 100, "done")
	// Unmarshalable details must be handled without a panic.
	a.sendActionResult("a2", false, "bad", "err", map[string]interface{}{"ch": make(chan int)})

	if a.hasLastGraph() {
		t.Error("new agent should not have a last graph")
	}
	a.setLastGraph(nil, &output.GraphOutput{Stats: output.GraphStats{TotalNodes: 1}})
	if !a.hasLastGraph() {
		t.Error("last graph was not stored")
	}

	a.disconnect() // nil connection is a no-op
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.readLoop(ctx, make(chan wsEnvelope, 1)) // nil connection returns immediately
}

func TestWSCollectAndFormatGraph(t *testing.T) {
	a := newTestWSAgent(t)
	snap, graph, err := a.collectAndFormatGraph(context.Background())
	if err != nil {
		t.Fatalf("collectAndFormatGraph: %v", err)
	}
	if snap == nil || graph == nil {
		t.Fatalf("nil result: snap=%v graph=%v", snap, graph)
	}
	if graph.Stats.CollectionScope != nil && len(graph.Stats.CollectionScope) != 0 {
		t.Fatalf("unexpected scope in empty graph: %#v", graph.Stats.CollectionScope)
	}
}

func TestWSWaitForPairCode(t *testing.T) {
	tests := []struct {
		name    string
		envs    []wsEnvelope
		cancel  bool
		want    string
		wantErr bool
		secret  string
	}{
		{
			name: "receives code",
			envs: []wsEnvelope{{Type: "other", Data: json.RawMessage(`{}`)},
				{Type: "PAIR_CODE", Data: json.RawMessage(`{"code":"ABC"}`)}},
			want: "ABC",
		},
		{
			name: "code with resume secret",
			envs: []wsEnvelope{{Type: "PAIR_CODE", Data: json.RawMessage(`{"code":"XYZ","resumeSecret":"fresh"}`)}},
			want: "XYZ", secret: "fresh",
		},
		{
			name: "malformed pair code then valid",
			envs: []wsEnvelope{{Type: "PAIR_CODE", Data: json.RawMessage(`not json`)},
				{Type: "PAIR_CODE", Data: json.RawMessage(`{"code":""}`)},
				{Type: "PAIR_CODE", Data: json.RawMessage(`{"code":"OK"}`)}},
			want: "OK",
		},
		{name: "context cancelled", cancel: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestWSAgent(t)
			ch := make(chan wsEnvelope, len(tt.envs)+1)
			for _, e := range tt.envs {
				ch <- e
			}
			ctx, cancel := context.WithCancel(context.Background())
			if tt.cancel {
				cancel()
			} else {
				defer cancel()
			}
			got, err := a.waitForPairCode(ctx, ch)
			if (err != nil) != tt.wantErr {
				t.Fatalf("waitForPairCode error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("code = %q, want %q", got, tt.want)
			}
			if tt.secret != "" && a.getResumeSecret() != tt.secret {
				t.Fatalf("secret = %q, want %q", a.getResumeSecret(), tt.secret)
			}
		})
	}
}

func TestWSComputeDiff(t *testing.T) {
	a := newTestWSAgent(t)
	if d := a.computeDiff(&output.GraphOutput{}); d != nil {
		t.Fatalf("no previous graph should produce nil diff: %#v", d)
	}

	prev := &output.GraphOutput{
		Nodes: []output.GraphNode{
			{ID: "n1", Label: "one", Health: "healthy"},
			{ID: "n2", Label: "two", Health: "healthy"},
			{ID: "n3", Label: "three", Health: "healthy"},
		},
		Edges: []output.GraphEdge{
			{ID: "e1", Source: "n1", Target: "n2"},
			{ID: "e2", Source: "n2", Target: "n3"},
		},
	}
	a.setLastGraph(nil, prev)

	current := &output.GraphOutput{
		Nodes: []output.GraphNode{
			{ID: "n1", Label: "one", Health: "healthy"},       // unchanged
			{ID: "n2", Label: "TWO", Health: "healthy"},       // modified label
			{ID: "n4", Label: "four", Health: "degraded"},     // added
		},
		Edges: []output.GraphEdge{
			{ID: "e1", Source: "n1", Target: "n2"}, // unchanged
			{ID: "e3", Source: "n1", Target: "n4"}, // added
		},
	}
	diff := a.computeDiff(current)
	if diff == nil {
		t.Fatal("expected a diff")
	}
	if len(diff.AddedNodes) != 1 || diff.AddedNodes[0].ID != "n4" {
		t.Errorf("added nodes = %#v", diff.AddedNodes)
	}
	if len(diff.ModifiedNodes) != 1 || diff.ModifiedNodes[0].ID != "n2" {
		t.Errorf("modified nodes = %#v", diff.ModifiedNodes)
	}
	if len(diff.RemovedNodeIds) != 1 || diff.RemovedNodeIds[0] != "n3" {
		t.Errorf("removed nodes = %#v", diff.RemovedNodeIds)
	}
	if len(diff.AddedEdges) != 1 || diff.AddedEdges[0].ID != "e3" {
		t.Errorf("added edges = %#v", diff.AddedEdges)
	}
	if len(diff.RemovedEdgeIds) != 1 || diff.RemovedEdgeIds[0] != "e2" {
		t.Errorf("removed edges = %#v", diff.RemovedEdgeIds)
	}
	if diff.Timestamp == "" {
		t.Error("diff timestamp should be set")
	}
	if err := a.sendDiff(diff); err == nil {
		t.Error("sendDiff with no connection should error")
	}

	// Identical graph yields no diff.
	a.setLastGraph(nil, current)
	if d := a.computeDiff(current); d != nil {
		t.Fatalf("identical graph should yield nil diff: %#v", d)
	}
}

func TestWSHandleActionRequest(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid JSON", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.handleActionRequest(ctx, json.RawMessage(`{not json`))
	})

	t.Run("nil executor", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"a1","type":"custom","target":{"layer":"host","entity_id":"x"}}`))
	})

	t.Run("executor executes and reports failure", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.actionExecutor = newTestActionExecutor(t)
		// Unknown host action type -> validation error, but a non-nil result,
		// which exercises the details/progress reporting path with failed status.
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"a2","type":"bogus_action","target":{"layer":"host","entity_id":"x"}}`))
	})

	t.Run("layer override and normalization", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.actionExecutor = newTestActionExecutor(t)
		// lxd action with a prefixed entity id; lxd executor is unavailable so
		// validation fails cleanly without touching host state.
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"a3","type":"lxd_stop_container","target":{"entity_id":"container/abc"},"parameters":{}}`))
	})

	t.Run("streaming log types with nil executor", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"l1","type":"docker_logs","target":{"entity_id":"container/abc"},"parameters":{"tail":"50"}}`))
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"l2","type":"k8s_logs","target":{"entity_id":"pod/ns/name"},"parameters":{"tail":"10"}}`))
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"l3","type":"host_logs"}`))
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"p1","type":"k8s_port_forward"}`))
		a.handleActionRequest(ctx, json.RawMessage(`{"action_id":"p2","type":"k8s_stop_port_forward","parameters":{}}`))
	})
}

func TestWSLogHandlers(t *testing.T) {
	a := newTestWSAgent(t)

	// No executor paths.
	a.handleDockerLogs(context.Background(), "r1", "container/abc", nil)
	a.handleK8sPodLogs(context.Background(), "r2", "", "pod/ns/name", map[string]string{"tail": "abc"})

	// Worker present but sub-executors unavailable -> error paths.
	a.actionExecutor = newTestActionExecutor(t)
	a.handleDockerLogs(context.Background(), "r3", "container/abc", map[string]string{"tail": "10"})
	a.handleK8sPodLogs(context.Background(), "r4", "ns", "pod/name", map[string]string{"container": "c"})

	// Canceled context makes journalctl/tail fail to start immediately, so no
	// real processes are spawned.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.handleHostLogs(ctx, "r5", map[string]string{"unit": "svc", "tail": "5"})
	a.handleHostLogs(ctx, "r6", nil)
}

func TestWSPortForwardHandlers(t *testing.T) {
	a := newTestWSAgent(t)

	// Missing key.
	a.handleStopPortForward("r1", map[string]string{})
	// Unknown key.
	a.handleStopPortForward("r2", map[string]string{"key": "missing"})

	// Stored session -> StopPortForward closes its channel.
	sess := &actions.PortForwardSession{StopCh: make(chan struct{}), LocalPort: 8080}
	a.pfSessions.Store("ns/pod:80", sess)
	a.handleStopPortForward("r3", map[string]string{"key": "ns/pod:80"})
	select {
	case <-sess.StopCh:
	default:
		t.Error("port-forward session was not stopped")
	}

	// Nil executor and executor without a kubernetes executor.
	a.handlePortForward(context.Background(), "p1", "", "pod/name", map[string]string{"remote_port": "80"})
	a.actionExecutor = newTestActionExecutor(t)
	a.handlePortForward(context.Background(), "p2", "ns", "pod/name", map[string]string{"remote_port": "80"})

	// Executor with a k8s executor but missing remote_port -> early error.
	ke, err := actions.NewKubernetesExecutorFromConfig(&restConfigStub)
	if err == nil {
		a.actionExecutor = actions.NewActionExecutorForKubernetes(ke)
		a.handlePortForward(context.Background(), "p3", "ns", "pod/name", map[string]string{})
		a.handlePortForward(context.Background(), "p4", "ns", "pod/name", map[string]string{"remote_port": "nope"})
		// A canceled context makes the port-forward attempt fail immediately.
		cctx, ccancel := context.WithCancel(context.Background())
		ccancel()
		a.handlePortForward(cctx, "p5", "ns", "pod/name", map[string]string{"remote_port": "80"})
	}
}

func TestWSExecHandlers(t *testing.T) {
	ctx := context.Background()

	t.Run("bad and empty requests", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.handleExecStart(ctx, json.RawMessage(`{bad`))
		a.handleExecStart(ctx, json.RawMessage(`{"session_id":""}`))
	})

	t.Run("layers with no executor", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.handleExecStart(ctx, json.RawMessage(`{"session_id":"k1","layer":"kubernetes","pod_name":"pod/ns/p"}`))
		a.handleExecStart(ctx, json.RawMessage(`{"session_id":"l1","layer":"lxd","container_id":"c1"}`))
		a.handleExecStart(ctx, json.RawMessage(`{"session_id":"d1","layer":"docker","container_id":"c1"}`))
		// Host layer with a missing binary fails to spawn without leaving a process.
		a.handleExecStart(ctx, json.RawMessage(`{"session_id":"h2","layer":"host","cmd":["/definitely/not/a/shell"]}`))
	})

	t.Run("host exec fails to start", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.startHostExec(ctx, func() {}, "h-fail", []string{"/definitely/not/a/shell"}, 24, 80)
	})

	t.Run("host exec default shell selection", func(t *testing.T) {
		a := newTestWSAgent(t)
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		// Empty cmd triggers the /bin/bash -> /bin/sh fallback, then pty.Start
		// fails immediately because the context is cancelled.
		a.startHostExec(cancelled, func() {}, "h-default", nil, 24, 80)
	})

	t.Run("host exec with short-lived command", func(t *testing.T) {
		if _, err := os.Stat("/bin/true"); err != nil {
			t.Skip("/bin/true unavailable")
		}
		a := newTestWSAgent(t)
		a.startHostExec(ctx, func() {}, "h-ok", []string{"/bin/true"}, 0, 0)
		// The PTY goroutine registers then removes the session when the
		// command exits; wait briefly for that to happen (no assertions).
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := a.execSessions.Load("h-ok"); !ok {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	})

	t.Run("start helpers with real executor but missing sub-executors", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.actionExecutor = newTestActionExecutor(t)
		noop := func() {}
		a.startDockerExec(ctx, noop, "d-err", "container/c", nil, 24, 80)
		a.startLXDExec(ctx, noop, "l-err", "container/c", nil, 24, 80)
		a.startK8sExec(ctx, noop, "k-err", "ns", "pod/p", "", nil)
	})

	t.Run("exec helpers with explicit sessions", func(t *testing.T) {
		a := newTestWSAgent(t)
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pr.Close()
		cancel := func() {}
		a.execSessions.Store("s1", &execSession{ptmx: pw, cancel: cancel})

		data := base64.StdEncoding.EncodeToString([]byte("typed"))
		a.handleExecInput(json.RawMessage(`{"session_id":"s1","data":"` + data + `"}`))
		buf := make([]byte, 5)
		if _, err := io.ReadFull(pr, buf); err != nil || string(buf) != "typed" {
			t.Fatalf("input not written to ptmx: %q (%v)", buf, err)
		}

		// Malformed JSON / bad base64 / unknown session are all no-ops.
		a.handleExecInput(json.RawMessage(`{bad`))
		a.handleExecInput(json.RawMessage(`{"session_id":"s1","data":"!!!"}`))
		a.handleExecInput(json.RawMessage(`{"session_id":"unknown","data":"` + data + `"}`))

		a.handleExecResize(json.RawMessage(`{bad`))
		a.handleExecResize(json.RawMessage(`{"session_id":"s1","rows":40,"cols":120}`))
		a.handleExecResize(json.RawMessage(`{"session_id":"unknown","rows":1,"cols":1}`))

		a.handleExecEnd(json.RawMessage(`{bad`))
		a.handleExecEnd(json.RawMessage(`{"session_id":"s1"}`))
		if _, ok := a.execSessions.Load("s1"); ok {
			t.Error("session was not removed by EXEC_END")
		}
		_ = pw.Close()
	})

	t.Run("docker session input and resize/end", func(t *testing.T) {
		a := newTestWSAgent(t)
		a.actionExecutor = newTestActionExecutor(t)
		serverConn, clientConn := net.Pipe()
		defer serverConn.Close()
		defer clientConn.Close()
		sess := &execSession{
			dockerSess: &actions.ExecSession{ExecID: "exec-1", Attach: dockertypes.HijackedResponse{
				Conn: clientConn, Reader: bufio.NewReader(clientConn),
			}},
			cancel: func() {},
		}
		a.execSessions.Store("d1", sess)
		data := base64.StdEncoding.EncodeToString([]byte("hello"))
		inputDone := make(chan struct{})
		go func() {
			defer close(inputDone)
			a.handleExecInput(json.RawMessage(`{"session_id":"d1","data":"` + data + `"}`))
		}()
		buf := make([]byte, 5)
		if _, err := io.ReadFull(serverConn, buf); err != nil || string(buf) != "hello" {
			t.Fatalf("input not written to docker conn: %q (%v)", buf, err)
		}
		<-inputDone
		a.handleExecResize(json.RawMessage(`{"session_id":"d1","rows":30,"cols":90}`))
		sess.lxd = true
		a.handleExecResize(json.RawMessage(`{"session_id":"d1","rows":30,"cols":90}`))
		a.handleExecEnd(json.RawMessage(`{"session_id":"d1"}`))
		if _, ok := a.execSessions.Load("d1"); ok {
			t.Error("docker session not removed")
		}
	})
}

func TestWSCoalesceExecOutputAndQueues(t *testing.T) {
	a := newTestWSAgent(t)

	// Drain path: chunks are batched and flushed when the channel closes.
	ch := make(chan []byte, 8)
	done := make(chan struct{})
	go func() {
		a.coalesceExecOutput(context.Background(), "c1", ch)
		close(done)
	}()
	ch <- []byte("one")
	time.Sleep(15 * time.Millisecond) // let the flush timer fire
	ch <- []byte("two")
	close(ch)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("coalesceExecOutput did not finish")
	}

	// Size-triggered flush: a small chunk arms the timer, a large chunk
	// flushes immediately and disarms it.
	sized := make(chan []byte, 4)
	sizedDone := make(chan struct{})
	go func() {
		a.coalesceExecOutput(context.Background(), "c-size", sized)
		close(sizedDone)
	}()
	sized <- []byte("arm")
	sized <- make([]byte, 32*1024)
	close(sized)
	select {
	case <-sizedDone:
	case <-time.After(time.Second):
		t.Fatal("size-based flush did not finish")
	}

	// Cancellation path.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.coalesceExecOutput(ctx, "c2", make(chan []byte))

	// Queue close for a specific session and close-all for the rest.
	_, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	a.execSessions.Store("s1", &execSession{ptmx: w, cancel: func() {}})
	q := newExecInputQueues(a)
	q.enqueue(json.RawMessage(`{"session_id":"s1","data":""}`))
	q.close(json.RawMessage(`{"session_id":"s1"}`))
	q.close(json.RawMessage(`{"session_id":"missing"}`))
	q.enqueue(json.RawMessage(`{"session_id":"s1","data":""}`))
	if id := execSessionID(json.RawMessage(`{"session_id":"z"}`)); id != "z" {
		t.Fatalf("execSessionID = %q", id)
	}
	q.closeAll()
}
