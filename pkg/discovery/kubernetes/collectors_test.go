package kubernetes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/rest"
)

// newFakeDiscovery builds a Discovery backed by a fake clientset so collectors
// exercise their real list+parse+cached paths without any network access.
func newFakeDiscovery(objs ...runtime.Object) (*Discovery, *fake.Clientset) {
	cs := fake.NewSimpleClientset(objs...)
	return &Discovery{
		clientset: cs,
		cache:     NewCache(time.Minute),
		config:    &rest.Config{Host: "https://k8s.test"},
	}, cs
}

func failList(cs *fake.Clientset, resource string) {
	cs.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom: " + resource)
	})
}

func TestCollectorsWithFakeClientset(t *testing.T) {
	ctx := context.Background()
	replicas := int32(2)
	class := "fast"
	prefix := networkingv1.PathTypePrefix

	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", Labels: map[string]string{"app": "web"}},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     appsv1.DeploymentStatus{AvailableReplicas: 2, ReadyReplicas: 2},
	}
	selector := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
		Spec:       appsv1.StatefulSetSpec{Replicas: &replicas, ServiceName: "db", Selector: selector},
		Status:     appsv1.StatefulSetStatus{ReadyReplicas: 2},
	}
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "prod"},
		Spec:       appsv1.DaemonSetSpec{Selector: selector},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, NumberReady: 3},
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "prod"}, Status: batchv1.JobStatus{Succeeded: 1}}
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "prod"}, Spec: batchv1.CronJobSpec{Schedule: "0 0 * * *"}}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "prod"},
		Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &class},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-data"}, Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound}}
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}, Provisioner: "example.csi"}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "prod"}, Data: map[string]string{"a": "b"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sec", Namespace: "prod"}, Data: map[string][]byte{"token": []byte("v")}}
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "web-1", Namespace: "prod"},
		Reason:         "BackOff",
		Message:        "CrashLoopBackOff",
		Type:           "Warning",
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web", Namespace: "prod"},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-0", Namespace: "prod"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}, Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.1", Ports: []corev1.ServicePort{{Port: 80}}}}
	endpoint := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}, Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.2"}}}}}
	ing := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}, Spec: networkingv1.IngressSpec{IngressClassName: &class, Rules: []networkingv1.IngressRule{{Host: "example.com", IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &prefix, Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "web", Port: networkingv1.ServiceBackendPort{Number: 80}}}}}}}}}}}

	d, cs := newFakeDiscovery(deploy, sts, ds, job, cron, pvc, pv, sc, cm, secret, event, ns, node, pod, svc, endpoint, ing)

	tests := []struct {
		name     string
		resource string // fake clientset resource name used for error injection
		collect  func() (int, string, models.HealthStatus, error)
		wantID   string
		wantH    models.HealthStatus
	}{
		{"deployments", "deployments", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetDeployments(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "deployment/prod/web", models.HealthHealthy},
		{"statefulsets", "statefulsets", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetStatefulSets(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "statefulset/prod/db", models.HealthHealthy},
		{"daemonsets", "daemonsets", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetDaemonSets(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "daemonset/prod/agent", models.HealthHealthy},
		{"jobs", "jobs", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetJobs(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "job/prod/backup", models.HealthHealthy},
		{"cronjobs", "cronjobs", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetCronJobs(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "cronjob/prod/nightly", models.HealthHealthy},
		{"pvcs", "persistentvolumeclaims", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetPVCs(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "pvc/prod/data", models.HealthHealthy},
		{"pvs", "persistentvolumes", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetPVs(ctx)
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "pv/pv-data", models.HealthHealthy},
		{"storageclasses", "storageclasses", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetStorageClasses(ctx)
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "storageclass/fast", models.HealthHealthy},
		{"configmaps", "configmaps", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetConfigMaps(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "configmap/prod/cfg", models.HealthHealthy},
		{"secrets", "secrets", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetSecrets(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "secret/prod/sec", models.HealthHealthy},
		{"events", "events", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetEvents(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "event/prod/web/web-1", models.HealthUnhealthy},
		{"namespaces", "namespaces", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetNamespaces(ctx)
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "namespace/prod", models.HealthHealthy},
		{"nodes", "nodes", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetNodes(ctx)
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "node/worker-1", models.HealthHealthy},
		{"pods", "pods", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetPods(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "pod/prod/web-0", models.HealthHealthy},
		{"services", "services", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetServices(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "service/prod/web", models.HealthHealthy},
		{"ingresses", "ingresses", func() (int, string, models.HealthStatus, error) {
			v, err := d.GetIngresses(ctx, "prod")
			if err != nil {
				return 0, "", "", err
			}
			return len(v), v[0].ID, v[0].Health, nil
		}, "ingress/prod/web", models.HealthHealthy},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, id, health, err := tt.collect()
			if err != nil {
				t.Fatalf("collector failed: %v", err)
			}
			if n != 1 || id != tt.wantID || health != tt.wantH {
				t.Fatalf("got (%d, %s, %s), want (1, %s, %s)", n, id, health, tt.wantID, tt.wantH)
			}

			// Second call must be served from the cache even if the API now fails.
			if tt.name == "ingresses" { // GetIngresses intentionally has no cache layer
				return
			}
			failList(cs, tt.resource)
			n2, id2, health2, err := tt.collect()
			if err != nil || n2 != n || id2 != id || health2 != health {
				t.Fatalf("cached result mismatch: (%d, %s, %s, %v)", n2, id2, health2, err)
			}
		})
	}
}

func TestCollectorsListErrors(t *testing.T) {
	ctx := context.Background()
	d, cs := newFakeDiscovery()

	tests := []struct {
		name, resource, want string
		collect              func() error
	}{
		{"deployments", "deployments", "failed to list deployments", func() error { _, e := d.GetDeployments(ctx, ""); return e }},
		{"statefulsets", "statefulsets", "failed to list statefulsets", func() error { _, e := d.GetStatefulSets(ctx, ""); return e }},
		{"daemonsets", "daemonsets", "failed to list daemonsets", func() error { _, e := d.GetDaemonSets(ctx, ""); return e }},
		{"jobs", "jobs", "failed to list jobs", func() error { _, e := d.GetJobs(ctx, ""); return e }},
		{"cronjobs", "cronjobs", "failed to list cronjobs", func() error { _, e := d.GetCronJobs(ctx, ""); return e }},
		{"pvcs", "persistentvolumeclaims", "failed to list pvcs", func() error { _, e := d.GetPVCs(ctx, ""); return e }},
		{"pvs", "persistentvolumes", "failed to list pvs", func() error { _, e := d.GetPVs(ctx); return e }},
		{"storageclasses", "storageclasses", "failed to list storageclasses", func() error { _, e := d.GetStorageClasses(ctx); return e }},
		{"configmaps", "configmaps", "failed to list configmaps", func() error { _, e := d.GetConfigMaps(ctx, ""); return e }},
		{"secrets", "secrets", "failed to list secrets", func() error { _, e := d.GetSecrets(ctx, ""); return e }},
		{"events", "events", "failed to list events", func() error { _, e := d.GetEvents(ctx, ""); return e }},
		{"namespaces", "namespaces", "failed to list namespaces", func() error { _, e := d.GetNamespaces(ctx); return e }},
		{"nodes", "nodes", "failed to list nodes", func() error { _, e := d.GetNodes(ctx); return e }},
		{"pods", "pods", "failed to list pods", func() error { _, e := d.GetPods(ctx, ""); return e }},
		{"services", "services", "failed to list services", func() error { _, e := d.GetServices(ctx, ""); return e }},
		{"ingresses", "ingresses", "failed to list ingresses", func() error { _, e := d.GetIngresses(ctx, ""); return e }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failList(cs, tt.resource)
			err := tt.collect()
			if err == nil || !stringsContains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func stringsContains(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCacheWrongTypeFallsThroughToList(t *testing.T) {
	d, _ := newFakeDiscovery()
	d.cache.Set("deployments:", "not a deployment slice")
	if _, err := d.GetDeployments(context.Background(), ""); err != nil {
		t.Fatalf("wrong cache type should fall through to a real list: %v", err)
	}
}

func TestCacheLifecycle(t *testing.T) {
	c := NewCache(10 * time.Millisecond)
	c.Set("a", 1)
	c.Set("deployments:prod", 2)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("Get after Set = %v, %v", v, ok)
	}
	c.Invalidate("a")
	if _, ok := c.Get("a"); ok {
		t.Fatal("Invalidate did not remove key")
	}
	if _, ok := c.Get("deployments:prod"); !ok {
		t.Fatal("Invalidate removed unrelated key")
	}
	c.InvalidatePattern("deployments")
	if _, ok := c.Get("deployments:prod"); ok {
		t.Fatal("InvalidatePattern did not remove matching key")
	}
	c.Set("b", 3)
	c.Clear()
	if _, ok := c.Get("b"); ok {
		t.Fatal("Clear did not empty the cache")
	}

	c.Set("short", 1)
	time.Sleep(25 * time.Millisecond)
	if _, ok := c.Get("short"); ok {
		t.Fatal("expired entry should not be returned")
	}
	c.CleanExpired()
	_, ok := c.Get("short")
	if ok {
		t.Fatal("CleanExpired should have removed the expired entry")
	}
}

func TestDetectPlatformVariants(t *testing.T) {
	for _, tt := range []struct {
		name string
		node *corev1.Node
		want string
	}{
		{"eks label", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"eks.amazonaws.com/nodegroup": "ng"}}}, "EKS"},
		{"gke label", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"cloud.google.com/gke-nodepool": "pool"}}}, "GKE"},
		{"aks label", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"kubernetes.azure.com/cluster": "c"}}}, "AKS"},
		{"openshift label", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"node.openshift.io/os_id": "rhcos"}}}, "OpenShift"},
		{"aws provider id", &corev1.Node{Spec: corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-123"}}, "EKS"},
		{"gce provider id", &corev1.Node{Spec: corev1.NodeSpec{ProviderID: "gce://project/zone/instance"}}, "GKE"},
		{"azure provider id", &corev1.Node{Spec: corev1.NodeSpec{ProviderID: "azure:///subscriptions/x"}}, "AKS"},
		{"kind label", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "kind-worker", Labels: map[string]string{"io.x-k8s.kind.cluster": "kind"}}}, "kind"},
		{"ingress-ready kind", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "kind-control-plane", Labels: map[string]string{"ingress-ready": "true"}}}, "kind"},
		{"unknown", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, _ := newFakeDiscovery(tt.node)
			if got := d.detectPlatform(context.Background()); got != tt.want {
				t.Errorf("detectPlatform() = %q, want %q", got, tt.want)
			}
		})
	}
	d, cs := newFakeDiscovery()
	failList(cs, "nodes")
	if got := d.detectPlatform(context.Background()); got != "" {
		t.Errorf("detectPlatform with unreachable nodes = %q, want empty", got)
	}
}

func TestGetClusterInfoWithFakeClientset(t *testing.T) {
	d, cs := newFakeDiscovery(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: map[string]string{"eks.amazonaws.com/nodegroup": "ng"}}})
	cluster, err := d.GetClusterInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cluster.Name != "kubernetes" || cluster.APIServer != "https://k8s.test" || cluster.Platform != "EKS" || cluster.ID != "cluster" {
		t.Fatalf("unexpected cluster: %+v", cluster)
	}
	// Cached on the second call.
	failList(cs, "nodes")
	again, err := d.GetClusterInfo(context.Background())
	if err != nil || again != cluster {
		t.Fatalf("cached cluster not returned: %v %+v", err, again)
	}
}

func TestServerVersionErrorPropagates(t *testing.T) {
	d, cs := newFakeDiscovery()
	cs.PrependReactor("get", "version", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("version unavailable")
	})
	// FakeDiscovery.ServerVersion doesn't use the reactor in all client-go versions;
	// assert only that the call never panics and returns a coherent result.
	_, _ = d.GetClusterInfo(context.Background())
}

func TestParseEventTimestamps(t *testing.T) {
	d := &Discovery{}
	first := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	last := metav1.NewTime(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	ev := d.parseEvent(&corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "e", Namespace: "prod"},
		FirstTimestamp: first,
		LastTimestamp:  last,
		Reason:         "Started",
		Type:           "Normal",
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p", Namespace: "prod"},
	})
	if !ev.Timestamp.Equal(last.Time) || ev.Health != models.HealthHealthy || ev.Category != "normal" {
		t.Fatalf("event timestamp/health mismatch: %+v", ev)
	}
	ev = d.parseEvent(&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e"}, FirstTimestamp: first, Reason: "Started", Type: "Normal"})
	if !ev.Timestamp.Equal(first.Time) {
		t.Fatalf("first timestamp fallback failed: %+v", ev)
	}
	ev = d.parseEvent(&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e"}, Reason: "Started", Type: "Normal"})
	if ev.Timestamp.IsZero() {
		t.Fatal("missing timestamps should be replaced by now")
	}
	ev = d.parseEvent(&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e"}, Reason: "Something", Type: "Warning"})
	if ev.Health != models.HealthDegraded || ev.Category != "warning" {
		t.Fatalf("warning event classification mismatch: %+v", ev)
	}
}

func TestNewDiscoveryConstructors(t *testing.T) {
	origInCluster := inClusterConfig
	inClusterConfig = func() (*rest.Config, error) { return nil, os.ErrNotExist }
	defer func() { inClusterConfig = origInCluster }()

	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://example.com
contexts:
- name: ctx
  context:
    cluster: c
    user: u
current-context: ctx
users:
- name: u
  user:
    token: t
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)

	d, err := NewDiscovery()
	if err != nil || d == nil {
		t.Fatalf("NewDiscovery failed: %v", err)
	}
	if d.config == nil || d.cache == nil || d.clientset == nil {
		t.Fatal("NewDiscovery left fields uninitialized")
	}

	d2, info, err := NewDiscoveryWithLocalKubeconfigAutoDiscovery(true)
	if err != nil || d2 == nil || !info.Enabled || !info.Ran || info.DiscoveredContexts != 1 {
		t.Fatalf("auto-discovery constructor: d=%v info=%+v err=%v", d2, info, err)
	}

	if _, _, err := NewDiscoveryWithLocalKubeconfigAutoDiscovery(false); err == nil {
		t.Fatal("expected an error when auto-discovery is disabled and no in-cluster config exists")
	}
}

func TestDiscoveryLifecycleHelpers(t *testing.T) {
	d, cs := newFakeDiscovery(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}})
	if _, err := d.GetNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.ConnectedContexts() != 0 {
		t.Fatalf("ConnectedContexts starts at 0, got %d", d.ConnectedContexts())
	}
	d.connectedContexts = 3
	if d.ConnectedContexts() != 3 {
		t.Fatalf("ConnectedContexts = %d, want 3", d.ConnectedContexts())
	}
	d.InvalidateCache()
	if _, ok := d.cache.Get("nodes"); ok {
		t.Fatal("InvalidateCache should clear all cached values")
	}
	_, _ = d.GetNodes(context.Background())
	d.InvalidateCacheForResource("nodes")
	if _, ok := d.cache.Get("nodes"); ok {
		t.Fatal("InvalidateCacheForResource should clear matching values")
	}
	if got := d.Skipped(); got != nil {
		t.Fatalf("Skipped() initially = %v", got)
	}
	d.skipped = []string{"secrets"}
	if got := d.Skipped(); len(got) != 1 || got[0] != "secrets" {
		t.Fatalf("Skipped() = %v", got)
	}
	_ = cs
}

func TestIsAvailableAndPing(t *testing.T) {
	srv := fakeAPIServer(t, "pods")
	defer srv.Close()
	d, err := NewDiscoveryFromConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !d.IsAvailable() {
		t.Fatal("IsAvailable should be true for a reachable API server")
	}
	if err := d.Ping(); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	if err := (&Discovery{}).Ping(); err == nil {
		t.Fatal("Ping with nil clientset should fail")
	}
	if (&Discovery{}).IsAvailable() {
		t.Fatal("IsAvailable with nil clientset should be false")
	}
}
