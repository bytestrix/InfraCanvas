package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// ── Fake API server ──────────────────────────────────────────────────────────

type fakeK8sAPI struct {
	mu   sync.Mutex
	seen map[string]int
}

func newFakeK8sAPI() *fakeK8sAPI { return &fakeK8sAPI{seen: map[string]int{}} }

func (f *fakeK8sAPI) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[r.Method+" "+r.URL.Path]++
}

func (f *fakeK8sAPI) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[method+" "+path]
}

func writeK8sJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeK8sError(w http.ResponseWriter, status int, msg string) {
	writeK8sJSON(w, status, metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure,
		Message:  msg,
		Reason:   metav1.StatusReasonNotFound,
		Code:     int32(status),
	})
}

func k8sPathName(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	return parts[len(parts)-1]
}

func k8sNamespaceFromPath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, part := range parts {
		if part == "namespaces" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

func fakeK8sDeployment(name, ns string) appsv1.Deployment {
	replicas := int32(3)
	d := appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns, Generation: 1,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "old:1"}}},
			},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 3, UpdatedReplicas: 3, AvailableReplicas: 3},
	}
	switch name {
	case "unknown":
		d.Status.UpdatedReplicas = 0
	case "pending":
		d.Status.UpdatedReplicas = 1
		d.Status.AvailableReplicas = 1
	}
	return d
}

func fakeK8sStatefulSet(name, ns string) appsv1.StatefulSet {
	replicas := int32(2)
	return appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       appsv1.StatefulSetSpec{Replicas: &replicas},
	}
}

func fakeK8sPod(name, ns string) corev1.Pod {
	return corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "app", Image: "app:1"}, {Name: "sidecar", Image: "side:1"},
		}},
	}
}

func (f *fakeK8sAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	p := r.URL.Path

	switch {
	case p == "/api":
		writeK8sJSON(w, http.StatusOK, metav1.APIVersions{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}, Versions: []string{"v1"},
		})
	case p == "/apis":
		writeK8sJSON(w, http.StatusOK, metav1.APIGroupList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
			Groups: []metav1.APIGroup{
				{Name: "apps", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "apps/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apps/v1", Version: "v1"}},
				{Name: "batch", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "batch/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "batch/v1", Version: "v1"}},
			},
		})
	case p == "/api/v1":
		writeK8sJSON(w, http.StatusOK, metav1.APIResourceList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"}, GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "pods", Kind: "Pod", Namespaced: true},
				{Name: "services", Kind: "Service", Namespaced: true},
				{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
				{Name: "secrets", Kind: "Secret", Namespaced: true},
				{Name: "nodes", Kind: "Node", Namespaced: false},
				{Name: "namespaces", Kind: "Namespace", Namespaced: false},
			},
		})
	case p == "/apis/apps/v1":
		writeK8sJSON(w, http.StatusOK, metav1.APIResourceList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"}, GroupVersion: "apps/v1",
			APIResources: []metav1.APIResource{
				{Name: "deployments", Kind: "Deployment", Namespaced: true},
				{Name: "statefulsets", Kind: "StatefulSet", Namespaced: true},
				{Name: "replicasets", Kind: "ReplicaSet", Namespaced: true},
				{Name: "daemonsets", Kind: "DaemonSet", Namespaced: true},
			},
		})
	case p == "/apis/batch/v1":
		writeK8sJSON(w, http.StatusOK, metav1.APIResourceList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"}, GroupVersion: "batch/v1",
			APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true}},
		})
	case p == "/api/v1/namespaces":
		writeK8sJSON(w, http.StatusOK, corev1.NamespaceList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NamespaceList"},
			Items: []corev1.Namespace{
				{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "prod"}},
			},
		})
	case strings.Contains(p, "/configmaps/"):
		name, ns := k8sPathName(p), k8sNamespaceFromPath(p)
		cm := corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Data: map[string]string{"old": "one"},
		}
		switch r.Method {
		case http.MethodGet, http.MethodPatch:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "configmap not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, cm)
		case http.MethodDelete:
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
		case http.MethodPut:
			var updated corev1.ConfigMap
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				writeK8sError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeK8sJSON(w, http.StatusOK, updated)
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.Contains(p, "/secrets/"):
		name, ns := k8sPathName(p), k8sNamespaceFromPath(p)
		secret := corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"user": []byte("alice")},
		}
		switch r.Method {
		case http.MethodGet, http.MethodPatch:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "secret not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, secret)
		case http.MethodPut:
			var updated corev1.Secret
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				writeK8sError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeK8sJSON(w, http.StatusOK, updated)
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.Contains(p, "/nodes/"):
		name := k8sPathName(p)
		node := corev1.Node{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: metav1.ObjectMeta{Name: name}}
		switch r.Method {
		case http.MethodGet:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "node not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, node)
		case http.MethodPut:
			var updated corev1.Node
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				writeK8sError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeK8sJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.Contains(p, "/deployments/"):
		name, ns := k8sPathName(p), k8sNamespaceFromPath(p)
		switch r.Method {
		case http.MethodGet:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "deployment not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, fakeK8sDeployment(name, ns))
		case http.MethodPut:
			var updated appsv1.Deployment
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				writeK8sError(w, http.StatusBadRequest, err.Error())
				return
			}
			// Keep rollout complete for waitForRollout.
			updated.Status = appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 3, UpdatedReplicas: 3, AvailableReplicas: 3}
			writeK8sJSON(w, http.StatusOK, updated)
		case http.MethodPatch:
			writeK8sJSON(w, http.StatusOK, fakeK8sDeployment(name, ns))
		case http.MethodDelete:
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.Contains(p, "/statefulsets/"):
		name, ns := k8sPathName(p), k8sNamespaceFromPath(p)
		switch r.Method {
		case http.MethodGet:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "statefulset not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, fakeK8sStatefulSet(name, ns))
		case http.MethodPut:
			var updated appsv1.StatefulSet
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				writeK8sError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeK8sJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.HasSuffix(p, "/replicasets"):
		ns := k8sNamespaceFromPath(p)
		template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "older:1"}}}}
		list := appsv1.ReplicaSetList{
			TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSetList"},
			Items: []appsv1.ReplicaSet{
				{ObjectMeta: metav1.ObjectMeta{Name: "rs-old", Namespace: ns, Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"}}, Spec: appsv1.ReplicaSetSpec{Template: template}},
				{ObjectMeta: metav1.ObjectMeta{Name: "rs-new", Namespace: ns, Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}}, Spec: appsv1.ReplicaSetSpec{Template: template}},
			},
		}
		writeK8sJSON(w, http.StatusOK, list)
	case strings.Contains(p, "/services/") || strings.Contains(p, "/jobs/"):
		if r.Method == http.MethodDelete {
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
			return
		}
		writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
	case strings.Contains(p, "/eviction"):
		if strings.Contains(p, "evictfail") {
			writeK8sError(w, http.StatusConflict, "eviction blocked")
			return
		}
		writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
	case strings.HasSuffix(p, "/log") && strings.Contains(p, "/pods/"):
		if k8sPathName(strings.TrimSuffix(p, "/log")) == "notfound" {
			writeK8sError(w, http.StatusNotFound, "pod not found")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "log line one\nlog line two\n")
	case strings.HasSuffix(p, "/pods") && r.Method == http.MethodGet:
		pods := corev1.PodList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
			Items: []corev1.Pod{
				fakeK8sPod("regular-pod", "default"),
				fakeK8sPod("evictfail", "default"),
				func() corev1.Pod {
					pod := fakeK8sPod("ds-pod", "default")
					pod.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "ds"}}
					return pod
				}(),
			},
		}
		writeK8sJSON(w, http.StatusOK, pods)
	case strings.Contains(p, "/pods/"):
		name, ns := k8sPathName(p), k8sNamespaceFromPath(p)
		switch r.Method {
		case http.MethodGet:
			if name == "notfound" {
				writeK8sError(w, http.StatusNotFound, "pod not found")
				return
			}
			writeK8sJSON(w, http.StatusOK, fakeK8sPod(name, ns))
		case http.MethodDelete:
			writeK8sJSON(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Code: 200})
		default:
			writeK8sError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		writeK8sError(w, http.StatusNotFound, "unexpected path "+p)
	}
}

func newFakeK8sExecutor(t *testing.T, api *fakeK8sAPI) *KubernetesExecutor {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	exec, err := NewKubernetesExecutorFromConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("NewKubernetesExecutorFromConfig() error = %v", err)
	}
	return exec
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestK8sValidateAction(t *testing.T) {
	k := &KubernetesExecutor{}
	if err := k.ValidateAction(&Action{Target: ActionTarget{EntityID: "pod"}}); err != nil {
		t.Fatalf("ValidateAction() error = %v", err)
	}
	if err := k.ValidateAction(&Action{}); err == nil {
		t.Fatal("expected error for empty entity ID")
	}
}

func TestK8sConstructors(t *testing.T) {
	// Constructors must not make network calls; whether a local kubeconfig
	// exists depends on the environment, so accept either outcome.
	_, _ = NewKubernetesExecutor()
	e, err := NewKubernetesExecutorWithLocalKubeconfigAutoDiscovery(false)
	if err == nil && e == nil {
		t.Fatal("expected either an executor or an error")
	}
	if _, err := NewKubernetesExecutorFromConfig(&rest.Config{Host: "://bad"}); err == nil {
		t.Fatal("expected error for invalid host")
	}
}

func TestK8sExecuteActionDispatch(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ns := "prod"

	tests := []struct {
		name    string
		typ     ActionType
		id      string
		params  map[string]string
		wantMsg string
		wantErr bool
	}{
		{name: "scale deployment alias", typ: ActionScaleDeployment, id: "web", params: map[string]string{"replicas": "5"}, wantMsg: "Successfully scaled deployment web to 5 replicas"},
		{name: "scale deployment", typ: ActionK8sScaleDeployment, id: "web", params: map[string]string{"replicas": "2"}, wantMsg: "Successfully scaled deployment web to 2 replicas"},
		{name: "scale statefulset alias", typ: ActionScaleStatefulSet, id: "db", params: map[string]string{"replicas": "4"}, wantMsg: "Successfully scaled statefulset db to 4 replicas"},
		{name: "scale statefulset", typ: ActionK8sScaleStatefulSet, id: "db", params: map[string]string{"replicas": "3"}, wantMsg: "Successfully scaled statefulset db to 3 replicas"},
		{name: "restart pod", typ: ActionRestartPod, id: "pod-a", wantMsg: "Pod pod-a deleted (will be recreated by controller)"},
		{name: "delete pod", typ: ActionK8sDeletePod, id: "pod-a", wantMsg: "Pod pod-a deleted (will be recreated by controller)"},
		{name: "delete job", typ: ActionK8sDeleteJob, id: "job-a", wantMsg: "Job job-a deleted"},
		{name: "delete deployment", typ: ActionK8sDeleteDeployment, id: "web", wantMsg: "Deployment web deleted"},
		{name: "delete statefulset", typ: ActionK8sDeleteStatefulSet, id: "db", wantMsg: "StatefulSet db deleted"},
		{name: "delete service", typ: ActionK8sDeleteService, id: "svc", wantMsg: "Service svc deleted"},
		{name: "cordon", typ: ActionK8sCordonNode, id: "node-a", wantMsg: "Node node-a cordoned"},
		{name: "uncordon", typ: ActionK8sUnCordonNode, id: "node-a", wantMsg: "Node node-a uncordoned"},
		{name: "get configmap", typ: ActionK8sGetConfigMap, id: "cm", wantMsg: "ConfigMap prod/cm"},
		{name: "update configmap", typ: ActionK8sUpdateConfigMap, id: "cm", params: map[string]string{"new": "value"}, wantMsg: "ConfigMap prod/cm updated"},
		{name: "get secret", typ: ActionK8sGetSecret, id: "sec", wantMsg: "Secret prod/sec (type: Opaque)"},
		{name: "update secret", typ: ActionK8sUpdateSecret, id: "sec", params: map[string]string{"new": "value"}, wantMsg: "Secret prod/sec updated"},
		{name: "apply manifest", typ: ActionK8sApplyManifest, id: "ignored", params: map[string]string{"manifest": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm1\n  namespace: prod\ndata:\n  key: value\n"}, wantMsg: "Applied 1 resource(s)"},
		{name: "delete resource", typ: ActionK8sDeleteResource, id: "web", params: map[string]string{"resource_type": "deployment"}, wantMsg: "Deleted deployment prod/web"},
		{name: "unsupported", typ: ActionType("nope"), id: "x", wantMsg: "Unsupported action type", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			r, err := k.ExecuteAction(context.Background(), &Action{Type: tt.typ, Target: ActionTarget{Layer: "kubernetes", EntityID: tt.id, Namespace: ns}, Parameters: tt.params})
			if r == nil {
				t.Fatalf("ExecuteAction() result nil, err %v", err)
			}
			if (err != nil) != tt.wantErr || r.Message != tt.wantMsg || r.Success == tt.wantErr {
				t.Fatalf("ExecuteAction() = (%#v, %v); want msg %q err %v", r, err, tt.wantMsg, tt.wantErr)
			}
			if r.StartTime.After(r.EndTime) || r.EndTime.Before(start) {
				t.Errorf("bad timestamps: %#v", r)
			}
		})
	}
}

func TestK8sExecuteActionErrors(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	tests := []struct {
		name    string
		action  *Action
		wantMsg string
	}{
		{name: "scale invalid replicas", action: &Action{Type: ActionScaleDeployment, Target: ActionTarget{EntityID: "web"}, Parameters: map[string]string{"replicas": "many"}}, wantMsg: "Invalid replicas value"},
		{name: "scale missing deployment", action: &Action{Type: ActionScaleDeployment, Target: ActionTarget{EntityID: "notfound"}, Parameters: map[string]string{"replicas": "2"}}, wantMsg: "Failed to get deployment notfound"},
		{name: "scale statefulset invalid", action: &Action{Type: ActionScaleStatefulSet, Target: ActionTarget{EntityID: "db"}, Parameters: map[string]string{"replicas": "bad"}}, wantMsg: "Invalid replicas value"},
		{name: "scale statefulset missing", action: &Action{Type: ActionScaleStatefulSet, Target: ActionTarget{EntityID: "notfound"}, Parameters: map[string]string{"replicas": "2"}}, wantMsg: "Failed to get statefulset notfound"},
		{name: "get configmap missing", action: &Action{Type: ActionK8sGetConfigMap, Target: ActionTarget{EntityID: "notfound"}}, wantMsg: "Failed to get configmap notfound"},
		{name: "update configmap missing", action: &Action{Type: ActionK8sUpdateConfigMap, Target: ActionTarget{EntityID: "notfound"}}, wantMsg: "Failed to get configmap notfound"},
		{name: "get secret missing", action: &Action{Type: ActionK8sGetSecret, Target: ActionTarget{EntityID: "notfound"}}, wantMsg: "Failed to get secret notfound"},
		{name: "update secret missing", action: &Action{Type: ActionK8sUpdateSecret, Target: ActionTarget{EntityID: "notfound"}}, wantMsg: "Failed to get secret notfound"},
		{name: "cordon missing node", action: &Action{Type: ActionK8sCordonNode, Target: ActionTarget{EntityID: "notfound"}}, wantMsg: "Failed to get node notfound"},
		{name: "apply empty manifest", action: &Action{Type: ActionK8sApplyManifest, Target: ActionTarget{EntityID: "x"}}, wantMsg: "manifest is required"},
		{name: "delete unknown resource", action: &Action{Type: ActionK8sDeleteResource, Target: ActionTarget{EntityID: "x"}, Parameters: map[string]string{"resource_type": "widget"}}, wantMsg: "Unknown resource type: widget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := k.ExecuteAction(ctx, tt.action)
			if err == nil || r == nil || r.Success || r.Message != tt.wantMsg {
				t.Fatalf("ExecuteAction() = (%#v, %v); want %q", r, err, tt.wantMsg)
			}
		})
	}
}

func TestK8sGetConfigMapAndSecretOutput(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	cm, err := k.getConfigMap(ctx, "prod", "cm", time.Now())
	if err != nil || !cm.Success || !strings.Contains(cm.Output, `"old":"one"`) {
		t.Fatalf("getConfigMap() = (%#v, %v)", cm, err)
	}
	if cm.Details["keys"] != 1 || cm.Details["namespace"] != "prod" || cm.Details["name"] != "cm" {
		t.Errorf("details = %#v", cm.Details)
	}

	sec, err := k.getSecret(ctx, "prod", "sec", time.Now())
	if err != nil || !sec.Success || !strings.Contains(sec.Output, `"user":"alice"`) {
		t.Fatalf("getSecret() = (%#v, %v)", sec, err)
	}
	if sec.Details["type"] != string(corev1.SecretTypeOpaque) || sec.Details["keys"] != 1 {
		t.Errorf("details = %#v", sec.Details)
	}
}

func TestK8sDrainNode(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	r, err := k.drainNode(context.Background(), "node-a", time.Now())
	if err != nil || !r.Success || r.Message != "Node node-a drained: 1 pods evicted, 2 skipped (DaemonSet or error)" {
		t.Fatalf("drainNode() = (%#v, %v)", r, err)
	}
	if api.count(http.MethodGet, "/api/v1/nodes/node-a") == 0 || api.count(http.MethodPut, "/api/v1/nodes/node-a") == 0 {
		t.Error("expected node to be cordoned")
	}
	if api.count(http.MethodPost, "/api/v1/namespaces/default/pods/regular-pod/eviction") == 0 {
		t.Error("expected regular pod eviction")
	}

	// Cordon failure path.
	r, err = k.drainNode(context.Background(), "notfound", time.Now())
	if err == nil || r.Success || r.Message != "Drain failed: could not cordon node" {
		t.Fatalf("drainNode(cordon fail) = (%#v, %v)", r, err)
	}
}

func TestK8sApplyManifestVariants(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	if r, err := k.applyManifest(ctx, "", time.Now()); err == nil || r.Success {
		t.Fatalf("empty manifest = (%#v, %v)", r, err)
	}
	if r, err := k.applyManifest(ctx, "apiVersion: v1\nkind: Widget\nmetadata:\n  name: w\n", time.Now()); err == nil || r.Success || r.Message != "Manifest apply failed" {
		t.Fatalf("unknown kind = (%#v, %v)", r, err)
	}
	if r, err := k.applyManifest(ctx, "this: [is: broken\n", time.Now()); err == nil || r.Success || !strings.Contains(r.Error, "parse error") {
		t.Fatalf("bad yaml = (%#v, %v)", r, err)
	}
	// One applied, one unknown: success with a trailing last-error note.
	manifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm-ok
  namespace: prod
---
apiVersion: v1
kind: Widget
metadata:
  name: widget
`
	r, err := k.applyManifest(ctx, manifest, time.Now())
	if err != nil || !r.Success || !strings.Contains(r.Message, "Applied 1 resource(s)") || !strings.Contains(r.Message, "unknown resource kind") {
		t.Fatalf("mixed manifest = (%#v, %v)", r, err)
	}
	if boolPtr(true) == nil || *boolPtr(false) {
		t.Fatal("boolPtr is broken")
	}
}

func TestK8sDeleteResourceVariants(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	for _, tt := range []struct {
		name, resourceType, ns, id, want string
	}{
		{name: "configmap", resourceType: "configmap", ns: "prod", id: "cm", want: "Deleted configmap prod/cm"},
		{name: "cluster node", resourceType: "node", ns: "", id: "node-a", want: "Deleted node /node-a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := k.deleteResource(ctx, tt.ns, tt.resourceType, tt.id, time.Now())
			if err != nil || !r.Success || r.Message != tt.want {
				t.Fatalf("deleteResource() = (%#v, %v)", r, err)
			}
		})
	}
}

func TestK8sListNamespacesAndPodContainers(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	names, err := k.ListNamespaces(ctx)
	if err != nil || len(names) != 2 || names[0] != "default" || names[1] != "prod" {
		t.Fatalf("ListNamespaces() = (%v, %v)", names, err)
	}
	containers, err := k.GetPodContainers(ctx, "prod", "pod-a")
	if err != nil || len(containers) != 2 || containers[0].Name != "app" {
		t.Fatalf("GetPodContainers() = (%#v, %v)", containers, err)
	}
	if _, err := k.GetPodContainers(ctx, "prod", "notfound"); err == nil {
		t.Fatal("expected error for missing pod")
	}
}

// ── Advanced operations ──────────────────────────────────────────────────────

func TestK8sUpdateDeploymentImage(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	r, err := k.UpdateDeploymentImage(ctx, "prod", "web", "web", "new:2")
	if err != nil || !r.Success || r.Message != "Successfully updated deployment web to image new:2" {
		t.Fatalf("UpdateDeploymentImage() = (%#v, %v)", r, err)
	}
	if r.Details["new_image"] != "new:2" || r.Details["deployment"] != "web" || r.Details["namespace"] != "prod" || r.Details["container"] != "web" {
		t.Errorf("details = %#v", r.Details)
	}

	r, err = k.UpdateDeploymentImage(ctx, "prod", "web", "", "new:3")
	if err != nil || !r.Success {
		t.Fatalf("UpdateDeploymentImage(all containers) = (%#v, %v)", r, err)
	}

	r, err = k.UpdateDeploymentImage(ctx, "prod", "web", "missing", "new:2")
	if err == nil || r.Success || r.Message != "Container missing not found in deployment" {
		t.Fatalf("missing container = (%#v, %v)", r, err)
	}
	r, err = k.UpdateDeploymentImage(ctx, "prod", "notfound", "web", "new:2")
	if err == nil || r.Success || r.Message != "Failed to get deployment notfound" {
		t.Fatalf("missing deployment = (%#v, %v)", r, err)
	}
}

func TestK8sRolloutRestartUndoStatus(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	r, err := k.RolloutRestart(ctx, "prod", "web")
	if err != nil || !r.Success || r.Message != "Successfully restarted deployment web" {
		t.Fatalf("RolloutRestart() = (%#v, %v)", r, err)
	}
	if _, err := k.RolloutRestart(ctx, "prod", "notfound"); err == nil {
		t.Fatal("expected error restarting missing deployment")
	}

	r, err = k.RolloutUndo(ctx, "prod", "web", 0)
	if err != nil || !r.Success || r.Message != "Successfully rolled back deployment web" || r.Details["revision"] != "1" {
		t.Fatalf("RolloutUndo() = (%#v, %v)", r, err)
	}
	r, err = k.RolloutUndo(ctx, "prod", "web", 1)
	if err != nil || !r.Success || r.Details["revision"] != "1" {
		t.Fatalf("RolloutUndo(revision 1) = (%#v, %v)", r, err)
	}
	r, err = k.RolloutUndo(ctx, "prod", "web", 3)
	if err == nil || r.Success || r.Message != "No previous revision found" {
		t.Fatalf("RolloutUndo(no revision) = (%#v, %v)", r, err)
	}
	if _, err := k.RolloutUndo(ctx, "prod", "notfound", 0); err == nil {
		t.Fatal("expected error undoing missing deployment")
	}

	for _, tt := range []struct{ name, want string }{
		{name: "web", want: "Rollout status: complete"},
		{name: "pending", want: "Rollout status: pending"},
		{name: "unknown", want: "Rollout status: unknown"},
	} {
		t.Run("status "+tt.name, func(t *testing.T) {
			r, err := k.GetRolloutStatus(ctx, "prod", tt.name)
			if err != nil || !r.Success || r.Message != tt.want {
				t.Fatalf("GetRolloutStatus() = (%#v, %v)", r, err)
			}
			if r.Details["status"] == nil || r.Details["desired_replicas"] == nil {
				t.Errorf("details = %#v", r.Details)
			}
		})
	}
	if _, err := k.GetRolloutStatus(ctx, "prod", "notfound"); err == nil {
		t.Fatal("expected error for missing deployment")
	}
}

func TestK8sPodLogs(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	r, err := k.GetPodLogs(ctx, "prod", "pod-a", "app", 100)
	if err != nil || !r.Success || r.Message != "Successfully retrieved logs" || !strings.Contains(r.Output, "log line one") {
		t.Fatalf("GetPodLogs() = (%#v, %v)", r, err)
	}
	if _, err := k.GetPodLogs(ctx, "prod", "notfound", "", 10); err == nil {
		t.Fatal("expected error for missing pod logs")
	}

	var buf strings.Builder
	if err := k.StreamPodLogs(ctx, "prod", "pod-a", "", 50, &buf); err != nil || !strings.Contains(buf.String(), "log line two") {
		t.Fatalf("StreamPodLogs() = %v, buf = %q", err, buf.String())
	}
	if err := k.StreamPodLogs(ctx, "prod", "notfound", "", 10, &buf); err == nil {
		t.Fatal("expected error streaming logs for missing pod")
	}
}

func TestK8sExecAndPortForwardHelpers(t *testing.T) {
	api := newFakeK8sAPI()
	k := newFakeK8sExecutor(t, api)
	ctx := context.Background()

	// Exec against the fake server: the SPDY executor is built, then streaming
	// fails asynchronously. The session itself must still be usable.
	sess, err := k.ExecInPod(ctx, "prod", "pod-a", "app", []string{"/bin/sh"}, io.Discard)
	if err != nil || sess == nil {
		t.Fatalf("ExecInPod() = (%#v, %v)", sess, err)
	}
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session never completed")
	}
	if err := sess.Close(); err != nil {
		t.Errorf("session Close() = %v", err)
	}

	// Exercise the session helpers directly with a controlled pipe.
	reader, writer := io.Pipe()
	manual := &K8sExecSession{stdin: writer, done: make(chan struct{})}
	go func() {
		_, _ = io.Copy(io.Discard, reader)
		close(manual.done)
	}()
	n, err := manual.Write([]byte("input"))
	if err != nil || n != 5 {
		t.Fatalf("session Write() = (%d, %v)", n, err)
	}
	if err := manual.Close(); err != nil {
		t.Fatalf("session Close() = %v", err)
	}
	select {
	case <-manual.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("manual session never completed")
	}

	// Force spdy.RoundTripperFor to fail: basic auth and bearer token are
	// mutually exclusive.
	badConfig := &rest.Config{Host: "http://127.0.0.1:1", Username: "u", Password: "p", BearerToken: "t"}
	bad := &KubernetesExecutor{clientset: k.clientset, config: badConfig}
	if _, err := bad.ExecInPod(ctx, "prod", "pod-a", "", nil, io.Discard); err == nil {
		t.Fatal("expected SPDY executor error")
	}

	// A free port is chosen when localPort is zero; the SPDY dial to the fake
	// server fails because it does not implement the upgrade.
	if _, _, err := k.StartPortForward(ctx, "prod", "pod-a", 0, 8080); err == nil {
		t.Fatal("expected port-forward failure against non-upgrading server")
	}
	if _, _, err := bad.StartPortForward(ctx, "prod", "pod-a", 12345, 8080); err == nil {
		t.Fatal("expected SPDY transport error")
	}

	port, err := getFreePort()
	if err != nil || port <= 0 {
		t.Fatalf("getFreePort() = (%d, %v)", port, err)
	}

	s := &PortForwardSession{StopCh: make(chan struct{}), LocalPort: port}
	StopPortForward(s)
	select {
	case <-s.StopCh:
	default:
		t.Fatal("StopPortForward did not close channel")
	}
	StopPortForward(s) // double stop must not panic
	if fmt.Sprint(s.LocalPort) != fmt.Sprint(port) {
		t.Fatal("port changed")
	}
}
