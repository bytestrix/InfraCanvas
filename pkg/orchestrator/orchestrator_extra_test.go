package orchestrator

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
	k8sdiscovery "github.com/bytestrix/InfraCanvas/pkg/discovery/kubernetes"
	"k8s.io/client-go/rest"
)

// fakeKubeAPIServe responds to every discovery endpoint with one small item so
// the Kubernetes discovery layer produces a non-empty snapshot without any
// real cluster or network access.
func fakeKubeAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	type resource struct {
		apiVersion string
		kind       string
		item       string
	}
	resources := map[string]resource{
		"/api/v1/nodes":                       {"v1", "NodeList", `{"metadata":{"name":"node-1","uid":"u1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`},
		"/api/v1/namespaces":                  {"v1", "NamespaceList", `{"metadata":{"name":"default","uid":"u2"},"status":{"phase":"Active"}}`},
		"/apis/apps/v1/deployments":           {"apps/v1", "DeploymentList", `{"metadata":{"name":"api","namespace":"default","uid":"u3"},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"web"}},"template":{"spec":{"containers":[]}}},"status":{"replicas":2,"availableReplicas":2,"readyReplicas":2}}`},
		"/apis/apps/v1/statefulsets":          {"apps/v1", "StatefulSetList", `{"metadata":{"name":"db","namespace":"default","uid":"u4"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"db"}},"template":{"spec":{"containers":[]}}},"status":{"replicas":1,"readyReplicas":1}}`},
		"/apis/apps/v1/daemonsets":            {"apps/v1", "DaemonSetList", `{"metadata":{"name":"agent","namespace":"default","uid":"u5"},"spec":{"selector":{"matchLabels":{"app":"agent"}},"template":{"spec":{"containers":[]}}},"status":{"desiredNumberScheduled":2,"numberReady":2}}`},
		"/apis/batch/v1/jobs":                 {"batch/v1", "JobList", `{"metadata":{"name":"job-1","namespace":"default","uid":"u6"},"status":{"succeeded":1}}`},
		"/apis/batch/v1/cronjobs":             {"batch/v1", "CronJobList", `{"metadata":{"name":"cron-1","namespace":"default","uid":"u7"},"spec":{"schedule":"* * * * *"}}`},
		"/api/v1/pods":                        {"v1", "PodList", `{"metadata":{"name":"pod-1","namespace":"default","uid":"u8","labels":{"app":"web"}},"status":{"phase":"Running","podIP":"10.0.0.1"}}`},
		"/api/v1/services":                    {"v1", "ServiceList", `{"metadata":{"name":"web","namespace":"default","uid":"u9"},"spec":{"type":"ClusterIP","clusterIP":"10.0.0.10","selector":{"app":"web"}}}`},
		"/apis/networking.k8s.io/v1/ingresses": {"networking.k8s.io/v1", "IngressList", `{"metadata":{"name":"ing","namespace":"default","uid":"u10"},"spec":{"ingressClassName":"nginx","rules":[{"host":"example.com","http":{"paths":[{"path":"/","pathType":"Prefix","backend":{"service":{"name":"web","port":{"number":80}}}}]}}]}}`},
		"/api/v1/configmaps":                  {"v1", "ConfigMapList", `{"metadata":{"name":"cfg","namespace":"default","uid":"u11"},"data":{"k":"v"}}`},
		"/api/v1/secrets":                     {"v1", "SecretList", `{"metadata":{"name":"secret","namespace":"default","uid":"u12"},"type":"Opaque"}`},
		"/api/v1/persistentvolumeclaims":      {"v1", "PersistentVolumeClaimList", `{"metadata":{"name":"claim","namespace":"default","uid":"u13"},"spec":{"volumeName":"pv-1","storageClassName":"standard","accessModes":["ReadWriteOnce"]},"status":{"phase":"Bound"}}`},
		"/api/v1/persistentvolumes":           {"v1", "PersistentVolumeList", `{"metadata":{"name":"pv-1","uid":"u14"},"spec":{"storageClassName":"standard","capacity":{"storage":"1Gi"}},"status":{"phase":"Bound"}}`},
		"/apis/storage.k8s.io/v1/storageclasses": {"storage.k8s.io/v1", "StorageClassList", `{"metadata":{"name":"standard","uid":"u15"},"provisioner":"kubernetes.io/no-provisioner"}`},
		"/api/v1/events":                      {"v1", "EventList", `{"metadata":{"name":"event-1","namespace":"default","uid":"u16"},"reason":"Started","involvedObject":{"kind":"Pod","name":"pod-1","namespace":"default"}}`},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"28","gitVersion":"v1.28.0","platform":"linux/amd64"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/endpoints/web") {
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Endpoints","metadata":{"name":"web","namespace":"default"},"subsets":[]}`))
			return
		}
		res, ok := resources[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"apiVersion":%q,"kind":%q,"metadata":{},"items":[%s]}`, res.apiVersion, res.kind, res.item)
	}))
}

// fakeKubeAPIServerStatus is like fakeKubeAPIServer but lets selected resource
// endpoints return a chosen status code (403 => skipped, 500 => discovery error).
// Other requests are proxied to the normal fake server.
func fakeKubeAPIServerStatus(t *testing.T, overrides map[string]int) *httptest.Server {
	t.Helper()
	base := fakeKubeAPIServer(t)
	t.Cleanup(base.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status, ok := overrides[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if status == http.StatusForbidden {
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			}
			return
		}
		resp, err := http.Get(base.URL + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for key, values := range resp.Header {
			for _, v := range values {
				w.Header().Add(key, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
}

// fakeDockerAPIServer implements just enough of the Docker Engine API for the
// discovery layer: ping, info, version and the four empty list endpoints.

func fakeDockerAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("API-Version", "1.44")
			_, _ = w.Write([]byte("OK"))
		case strings.Contains(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"Driver":"overlay2","CgroupDriver":"cgroupfs"}`))
		case strings.Contains(r.URL.Path, "/version"):
			_, _ = w.Write([]byte(`{"Version":"24.0.0","Platform":{"Name":"Docker Engine - Community"}}`))
		case strings.Contains(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.Contains(r.URL.Path, "/images/json"):
			_, _ = w.Write([]byte(`[]`))
		case strings.Contains(r.URL.Path, "/volumes"):
			_, _ = w.Write([]byte(`{"Volumes":[],"Warnings":[]}`))
		case strings.Contains(r.URL.Path, "/networks"):
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func orchestratorWithFakeKube(t *testing.T, srv *httptest.Server) *Orchestrator {
	t.Helper()
	d, err := k8sdiscovery.NewDiscoveryFromConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	o := NewOrchestrator(false)
	o.kubernetesDiscovery = d
	o.localKubeconfigAutoDiscovery = models.LocalKubeconfigAutoDiscovery{
		Enabled: true, Ran: true, DiscoveredContexts: 1,
	}
	return o
}

func TestExtraDiscoverKubernetesWithFakeAPI(t *testing.T) {
	srv := fakeKubeAPIServer(t)
	defer srv.Close()
	o := orchestratorWithFakeKube(t, srv)

	snapshot := &models.InfraSnapshot{
		Entities: make(map[string]models.Entity),
		Metadata: models.SnapshotMetadata{},
	}
	var mu sync.Mutex
	if err := o.discoverKubernetes(snapshot, &mu); err != nil {
		t.Fatalf("discoverKubernetes: %v", err)
	}

	wantTypes := map[models.EntityType]bool{
		models.EntityTypeCluster: true, models.EntityTypeNode: true,
		models.EntityTypeNamespace: true, models.EntityTypeDeployment: true,
		models.EntityTypeStatefulSet: true, models.EntityTypeDaemonSet: true,
		models.EntityTypeJob: true, models.EntityTypeCronJob: true,
		models.EntityTypePod: true, models.EntityTypeK8sService: true,
		models.EntityTypeIngress: true, models.EntityTypeConfigMap: true,
		models.EntityTypeSecret: true, models.EntityTypePVC: true,
		models.EntityTypePV: true, models.EntityTypeStorageClass: true,
		models.EntityTypeEvent: true,
	}
	for typ := range wantTypes {
		found := false
		for _, e := range snapshot.Entities {
			if e.GetType() == typ {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no entity of type %s in %d entities", typ, len(snapshot.Entities))
		}
	}
	if len(snapshot.Metadata.PermissionIssues) != 0 {
		t.Errorf("unexpected permission issues: %v", snapshot.Metadata.PermissionIssues)
	}
	if snapshot.Metadata.LocalKubeconfigAutoDiscovery.ConnectedContexts != 1 {
		t.Errorf("connected contexts = %d", snapshot.Metadata.LocalKubeconfigAutoDiscovery.ConnectedContexts)
	}
}

func TestExtraDiscoverWithFakeKubernetesScope(t *testing.T) {
	srv := fakeKubeAPIServer(t)
	defer srv.Close()
	o := orchestratorWithFakeKube(t, srv)

	snapshot, err := o.Discover(context.Background(), []string{"kubernetes"})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entities) == 0 || len(snapshot.Relations) == 0 {
		t.Errorf("empty snapshot: %d entities, %d relations", len(snapshot.Entities), len(snapshot.Relations))
	}
	if len(snapshot.Metadata.Errors) != 0 {
		t.Errorf("unexpected errors: %+v", snapshot.Metadata.Errors)
	}
	if snapshot.Metadata.CollectionDuration <= 0 {
		t.Error("collection duration should be positive")
	}

	// Health must have been calculated for the supported entity types.
	for _, e := range snapshot.Entities {
		switch e.GetType() {
		case models.EntityTypePod, models.EntityTypeNode, models.EntityTypeDeployment,
			models.EntityTypeStatefulSet, models.EntityTypeDaemonSet:
			if e.GetHealth() == "" {
				t.Errorf("entity %s has no health set", e.GetID())
			}
		}
	}
}

func TestExtraCalculateHealthForAllAndRedaction(t *testing.T) {
	o := NewOrchestrator(true)
	snapshot := &models.InfraSnapshot{Entities: map[string]models.Entity{
		"h": &models.Host{BaseEntity: models.BaseEntity{ID: "h", Type: models.EntityTypeHost}, CPUUsagePercent: 95},
		"c": &models.Container{BaseEntity: models.BaseEntity{ID: "c", Type: models.EntityTypeContainer},
			State: "running", Environment: map[string]string{"PASSWORD": "supersecret", "PLAIN": "ok"}},
		"d": &models.Deployment{BaseEntity: models.BaseEntity{ID: "d", Type: models.EntityTypeDeployment}, Replicas: 2},
		"s": &models.StatefulSet{BaseEntity: models.BaseEntity{ID: "s", Type: models.EntityTypeStatefulSet}, Replicas: 1, ReadyReplicas: 1},
		"ds": &models.DaemonSet{BaseEntity: models.BaseEntity{ID: "ds", Type: models.EntityTypeDaemonSet}, DesiredNumberScheduled: 1},
		"p": &models.Pod{BaseEntity: models.BaseEntity{ID: "p", Type: models.EntityTypePod}, Phase: "Running"},
		"n": &models.Node{BaseEntity: models.BaseEntity{ID: "n", Type: models.EntityTypeNode}, Status: "NotReady"},
		"proc": &models.Process{BaseEntity: models.BaseEntity{ID: "proc", Type: models.EntityTypeProcess},
			CommandLine: "/usr/bin/tool --password=hunter2 --token=abc"},
		"svc": &models.Service{BaseEntity: models.BaseEntity{ID: "svc", Type: models.EntityTypeService}},
	}}

	o.calculateHealthForAll(snapshot)
	for id, want := range map[string]models.HealthStatus{
		"h": models.HealthDegraded, "c": models.HealthHealthy,
		"d": models.HealthUnhealthy, "s": models.HealthHealthy,
		"ds": models.HealthUnhealthy, "p": models.HealthDegraded,
		"n": models.HealthUnhealthy,
	} {
		if got := snapshot.Entities[id].GetHealth(); got != want {
			t.Errorf("entity %s health = %q, want %q", id, got, want)
		}
	}

	o.applyRedaction(snapshot)
	container := snapshot.Entities["c"].(*models.Container)
	if container.Environment["PASSWORD"] == "supersecret" || container.Environment["PLAIN"] != "ok" {
		t.Errorf("redacted env = %+v", container.Environment)
	}
	proc := snapshot.Entities["proc"].(*models.Process)
	if strings.Contains(proc.CommandLine, "hunter2") {
		t.Errorf("command line not redacted: %q", proc.CommandLine)
	}

	// Redaction disabled leaves values untouched.
	o2 := NewOrchestrator(false)
	fresh := &models.InfraSnapshot{Entities: map[string]models.Entity{
		"c": &models.Container{BaseEntity: models.BaseEntity{ID: "c", Type: models.EntityTypeContainer},
			Environment: map[string]string{"PASSWORD": "supersecret"}},
	}}
	o2.applyRedaction(fresh)
	container2 := fresh.Entities["c"].(*models.Container)
	if container2.Environment["PASSWORD"] != "supersecret" {
		t.Errorf("disabled redaction changed value: %+v", container2.Environment)
	}
}

func TestExtraNewKubernetesOnlyOrchestrator(t *testing.T) {
	o, err := NewKubernetesOnlyOrchestrator(false, &rest.Config{Host: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if o.GetKubernetesDiscovery() == nil {
		t.Error("GetKubernetesDiscovery returned nil")
	}
	if o.hostDiscovery != nil || o.dockerDiscovery != nil || o.lxdDiscovery != nil {
		t.Error("kubernetes-only orchestrator should not set other discovery layers")
	}
}

func TestExtraNewOrchestratorWithLocalKubeconfigFlag(t *testing.T) {
	o := NewOrchestratorWithLocalKubeconfigAutoDiscovery(true, false)
	if o.localKubeconfigAutoDiscovery.Enabled {
		t.Error("auto discovery should be disabled")
	}
	o = NewOrchestratorWithLocalKubeconfigAutoDiscovery(false, true)
	if !o.localKubeconfigAutoDiscovery.Enabled {
		t.Error("auto discovery should be enabled")
	}
}

func TestExtraDiscoverKubernetesErrorPaths(t *testing.T) {
	t.Run("initialization without kubeconfig", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		t.Setenv("KUBERNETES_SERVICE_PORT", "")
		t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent"))
		t.Setenv("HOME", t.TempDir())
		o := NewOrchestrator(false)
		snapshot := &models.InfraSnapshot{Entities: make(map[string]models.Entity)}
		var mu sync.Mutex
		if err := o.discoverKubernetes(snapshot, &mu); err == nil {
			t.Error("expected initialization error")
		}
	})

	t.Run("ping failure", func(t *testing.T) {
		d, err := k8sdiscovery.NewDiscoveryFromConfig(&rest.Config{Host: "http://127.0.0.1:1"})
		if err != nil {
			t.Fatal(err)
		}
		o := NewOrchestrator(false)
		o.kubernetesDiscovery = d
		snapshot := &models.InfraSnapshot{Entities: make(map[string]models.Entity)}
		var mu sync.Mutex
		if err := o.discoverKubernetes(snapshot, &mu); err == nil {
			t.Error("expected ping error")
		}
	})

	t.Run("discover all failure", func(t *testing.T) {
		srv := fakeKubeAPIServerStatus(t, map[string]int{"/api/v1/pods": http.StatusInternalServerError})
		defer srv.Close()
		o := orchestratorWithFakeKube(t, srv)
		snapshot := &models.InfraSnapshot{Entities: make(map[string]models.Entity)}
		var mu sync.Mutex
		if err := o.discoverKubernetes(snapshot, &mu); err == nil {
			t.Error("expected DiscoverAll error")
		}
	})

	t.Run("skipped kinds recorded", func(t *testing.T) {
		srv := fakeKubeAPIServerStatus(t, map[string]int{
			"/api/v1/nodes":             http.StatusForbidden,
			"/apis/apps/v1/deployments": http.StatusForbidden,
		})
		defer srv.Close()
		o := orchestratorWithFakeKube(t, srv)
		snapshot := &models.InfraSnapshot{Entities: make(map[string]models.Entity)}
		var mu sync.Mutex
		if err := o.discoverKubernetes(snapshot, &mu); err != nil {
			t.Fatalf("discoverKubernetes: %v", err)
		}
		if len(snapshot.Metadata.PermissionIssues) != 2 {
			t.Errorf("permission issues = %v", snapshot.Metadata.PermissionIssues)
		}
	})
}

func TestExtraDiscoverDockerWithFakeAPI(t *testing.T) {
	srv := fakeDockerAPIServer(t)
	defer srv.Close()
	t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(srv.URL, "http://"))

	o := NewOrchestrator(false)
	snapshot := &models.InfraSnapshot{Entities: make(map[string]models.Entity)}
	var mu sync.Mutex
	if err := o.discoverDocker(snapshot, &mu); err != nil {
		t.Fatalf("discoverDocker: %v", err)
	}
	foundRuntime := false
	for _, e := range snapshot.Entities {
		if e.GetType() == models.EntityTypeContainerRuntime {
			foundRuntime = true
		}
	}
	if !foundRuntime {
		t.Error("no container runtime entity produced")
	}

	// The same path through Discover captures no layer errors.
	o2 := NewOrchestrator(false)
	result, err := o2.Discover(context.Background(), []string{"docker"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Metadata.Errors) != 0 {
		t.Errorf("unexpected layer errors: %+v", result.Metadata.Errors)
	}
}

func TestExtraDiscoverKubernetesErrorIsCaptured(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent"))
	t.Setenv("HOME", t.TempDir())

	o := NewOrchestrator(false)
	snapshot, err := o.Discover(context.Background(), []string{"kubernetes"})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Metadata.Errors) != 1 || snapshot.Metadata.Errors[0].Layer != "kubernetes" {
		t.Errorf("expected one kubernetes layer error, got %+v", snapshot.Metadata.Errors)
	}
}

func TestExtraDiscoverDockerErrorIsCaptured(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	o := NewOrchestrator(false)
	snapshot, err := o.Discover(context.Background(), []string{"docker"})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Metadata.Errors) != 1 || snapshot.Metadata.Errors[0].Layer != "docker" {
		t.Errorf("expected one docker layer error, got %+v", snapshot.Metadata.Errors)
	}
}

func TestExtraDiscoverLayerErrorsAreCaptured(t *testing.T) {
	// LXD is typically unavailable in a test host: Discover must capture the
	// layer error rather than failing the whole discovery pass.
	o := NewOrchestrator(false)
	snapshot, err := o.Discover(context.Background(), []string{"lxd"})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot == nil {
		t.Fatal("nil snapshot")
	}
	if len(snapshot.Metadata.Errors) == 0 {
		t.Log("LXD happened to be available; no error expected")
	}
}
