package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestKubernetesExecutorActionsAgainstLocalAPIServer(t *testing.T) {
	seen := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		seen[key]++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodDelete {
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","code":200}`))
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/configmaps/"):
			var cm corev1.ConfigMap
			if r.Method == http.MethodPut {
				if err := json.NewDecoder(r.Body).Decode(&cm); err != nil {
					t.Errorf("decode configmap update: %v", err)
				}
				if cm.Data["new"] != "value" {
					t.Errorf("configmap update body missing new key: %#v", cm.Data)
				}
			} else {
				cm = corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "prod"}, Data: map[string]string{"old": "one"}}
			}
			_ = json.NewEncoder(w).Encode(cm)
		case strings.Contains(r.URL.Path, "/secrets/"):
			var secret corev1.Secret
			if r.Method == http.MethodPut {
				if err := json.NewDecoder(r.Body).Decode(&secret); err != nil {
					t.Errorf("decode secret update: %v", err)
				}
				if string(secret.Data["new"]) != "value" {
					t.Errorf("secret update body missing new key: %#v", secret.Data)
				}
			} else {
				secret = corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}, ObjectMeta: metav1.ObjectMeta{Name: "credentials", Namespace: "prod"}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"user": []byte("alice")}}
			}
			_ = json.NewEncoder(w).Encode(secret)
		case strings.Contains(r.URL.Path, "/nodes/"):
			var node corev1.Node
			if r.Method == http.MethodPut {
				if err := json.NewDecoder(r.Body).Decode(&node); err != nil {
					t.Errorf("decode node update: %v", err)
				}
			} else {
				node = corev1.Node{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: metav1.ObjectMeta{Name: "node-a"}}
			}
			_ = json.NewEncoder(w).Encode(node)
		case strings.Contains(r.URL.Path, "/deployments/"):
			var deployment appsv1.Deployment
			if r.Method == http.MethodPut {
				if err := json.NewDecoder(r.Body).Decode(&deployment); err != nil {
					t.Errorf("decode deployment update: %v", err)
				}
				if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 4 {
					t.Errorf("deployment replicas not set to 4: %#v", deployment.Spec.Replicas)
				}
			} else {
				replicas := int32(1)
				deployment = appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
			}
			_ = json.NewEncoder(w).Encode(deployment)
		case strings.Contains(r.URL.Path, "/statefulsets/"):
			var set appsv1.StatefulSet
			if r.Method == http.MethodPut {
				if err := json.NewDecoder(r.Body).Decode(&set); err != nil {
					t.Errorf("decode statefulset update: %v", err)
				}
				if set.Spec.Replicas == nil || *set.Spec.Replicas != 4 {
					t.Errorf("statefulset replicas not set to 4: %#v", set.Spec.Replicas)
				}
			} else {
				replicas := int32(1)
				set = appsv1.StatefulSet{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"}, ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"}, Spec: appsv1.StatefulSetSpec{Replicas: &replicas}}
			}
			_ = json.NewEncoder(w).Encode(set)
		default:
			t.Errorf("unexpected API request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
	defer server.Close()
	executor, err := NewKubernetesExecutorFromConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("create Kubernetes executor: %v", err)
	}
	ctx := context.Background()

	tests := []struct {
		typ    ActionType
		id     string
		params map[string]string
		want   string
	}{
		{ActionK8sDeletePod, "pod-a", nil, "Pod pod-a deleted (will be recreated by controller)"},
		{ActionK8sDeleteJob, "job-a", nil, "Job job-a deleted"},
		{ActionK8sDeleteDeployment, "old-api", nil, "Deployment old-api deleted"},
		{ActionK8sDeleteStatefulSet, "old-db", nil, "StatefulSet old-db deleted"},
		{ActionK8sDeleteService, "old-svc", nil, "Service old-svc deleted"},
		{ActionScaleDeployment, "api", map[string]string{"replicas": "4"}, "Successfully scaled deployment api to 4 replicas"},
		{ActionScaleStatefulSet, "db", map[string]string{"replicas": "4"}, "Successfully scaled statefulset db to 4 replicas"},
		{ActionK8sGetConfigMap, "settings", nil, "ConfigMap prod/settings"},
		{ActionK8sUpdateConfigMap, "settings", map[string]string{"new": "value"}, "ConfigMap prod/settings updated"},
		{ActionK8sGetSecret, "credentials", nil, "Secret prod/credentials (type: Opaque)"},
		{ActionK8sUpdateSecret, "credentials", map[string]string{"new": "value"}, "Secret prod/credentials updated"},
		{ActionK8sCordonNode, "node-a", nil, "Node node-a cordoned"},
		{ActionK8sUnCordonNode, "node-a", nil, "Node node-a uncordoned"},
	}
	for _, tt := range tests {
		t.Run(string(tt.typ), func(t *testing.T) {
			result, err := executor.ExecuteAction(ctx, &Action{Type: tt.typ, Target: ActionTarget{Layer: "kubernetes", EntityID: tt.id, Namespace: "prod"}, Parameters: tt.params})
			if err != nil {
				t.Fatalf("ExecuteAction() error: %v", err)
			}
			if result == nil || !result.Success || result.Message != tt.want || result.EndTime.Before(result.StartTime) {
				t.Fatalf("unexpected result: %#v", result)
			}
			if tt.typ == ActionK8sGetConfigMap && !strings.Contains(result.Output, `"old":"one"`) {
				t.Errorf("configmap output lost data: %s", result.Output)
			}
			if tt.typ == ActionK8sGetSecret && !strings.Contains(result.Output, `"user":"alice"`) {
				t.Errorf("secret output lost decoded data: %s", result.Output)
			}
		})
	}
	for _, path := range []string{"/api/v1/namespaces/prod/pods/pod-a", "/apis/batch/v1/namespaces/prod/jobs/job-a", "/apis/apps/v1/namespaces/prod/deployments/old-api", "/apis/apps/v1/namespaces/prod/statefulsets/old-db", "/api/v1/namespaces/prod/services/old-svc", "/apis/apps/v1/namespaces/prod/deployments/api", "/apis/apps/v1/namespaces/prod/statefulsets/db", "/api/v1/namespaces/prod/configmaps/settings", "/api/v1/namespaces/prod/secrets/credentials", "/api/v1/nodes/node-a"} {
		if seen["DELETE "+path]+seen["GET "+path]+seen["PUT "+path] == 0 {
			t.Errorf("expected Kubernetes API path %s was not called", path)
		}
	}
}

func TestKubernetesScaleRejectsInvalidReplicasAndUnsupportedAction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"default"},"spec":{"replicas":1}}`)
	}))
	defer server.Close()
	executor, err := NewKubernetesExecutorFromConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteAction(context.Background(), &Action{Type: ActionScaleDeployment, Target: ActionTarget{EntityID: "api"}, Parameters: map[string]string{"replicas": "many"}})
	if err == nil || result == nil || result.Success || result.Message != "Invalid replicas value" {
		t.Fatalf("invalid replicas result = (%#v, %v)", result, err)
	}
	result, err = executor.ExecuteAction(context.Background(), &Action{Type: ActionType("unknown"), Target: ActionTarget{EntityID: "api"}})
	if err == nil || result == nil || result.Success || result.Message != "Unsupported action type" {
		t.Fatalf("unsupported action result = (%#v, %v)", result, err)
	}
}
