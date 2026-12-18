package kubernetes

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestParsePodPreservesReferencesResourcesAndReadiness(t *testing.T) {
	started := metav1.NewTime(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
	owner := metav1.OwnerReference{Kind: "ReplicaSet", Name: "api-7d4c"}
	container := corev1.Container{
		Name: "api", Image: "example/api:v2",
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("512Mi")},
		},
		EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "api-config"}}}, {SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "api-secret"}}}},
		Env:     []corev1.EnvVar{{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "token-secret"}}}}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "prod", Labels: map[string]string{"app": "api"}, Annotations: map[string]string{"team": "platform"}, OwnerReferences: []metav1.OwnerReference{owner}},
		Spec: corev1.PodSpec{
			NodeName: "worker-1", Containers: []corev1.Container{container},
			InitContainers:   []corev1.Container{{Name: "init", EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "init-config"}}}}}},
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "registry"}},
			Volumes: []corev1.Volume{
				{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "mounted-config"}}}},
				{Name: "secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "mounted-secret"}}},
				{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-pvc"}}},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, PodIP: "10.0.0.4", HostIP: "10.0.0.1", StartTime: &started,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "api", ImageID: "sha256:abc", Ready: true, RestartCount: 2, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, Reason: "Ready"}},
		},
	}

	got := (&Discovery{}).parsePod(pod)
	if got.ID != "pod/prod/api-0" || got.OwnerKind != "ReplicaSet" || got.OwnerName != "api-7d4c" || got.NodeName != "worker-1" {
		t.Fatalf("pod identity or ownership was lost: %+v", got)
	}
	if got.Health != models.HealthHealthy || got.Phase != "Running" || got.PodIP != "10.0.0.4" || !got.StartTime.Equal(started.Time) {
		t.Fatalf("unexpected pod state: %+v", got)
	}
	if len(got.Containers) != 1 || got.Containers[0].State != "running" || !got.Containers[0].Ready || got.Containers[0].RestartCount != 2 || got.Containers[0].ImageID != "sha256:abc" {
		t.Fatalf("container status was not preserved: %+v", got.Containers)
	}
	pc := got.Containers[0]
	if pc.CPURequest != "250m" || pc.CPULimit != "1" || pc.MemoryRequest != "128Mi" || pc.MemoryLimit != "512Mi" {
		t.Fatalf("resource quantities were changed: %+v", pc)
	}
	if !sameStrings(got.VolumeRefs.ConfigMaps, []string{"mounted-config", "api-config", "init-config"}) || !sameStrings(got.VolumeRefs.Secrets, []string{"mounted-secret", "registry", "api-secret", "token-secret"}) || !sameStrings(got.VolumeRefs.PVCs, []string{"data-pvc"}) {
		t.Fatalf("pod references missing or incorrect: %+v", got.VolumeRefs)
	}
	if len(got.Conditions) != 1 || got.Conditions[0].Type != "Ready" {
		t.Fatalf("pod conditions were lost: %+v", got.Conditions)
	}

	for _, phase := range []corev1.PodPhase{corev1.PodPending, corev1.PodFailed, corev1.PodUnknown} {
		pod.Status.Phase = phase
		want := models.HealthDegraded
		if phase != corev1.PodPending {
			want = models.HealthUnhealthy
		}
		if health := (&Discovery{}).parsePod(pod).Health; health != want {
			t.Errorf("phase %s health = %s, want %s", phase, health, want)
		}
	}
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses[0].Ready = false
	if health := (&Discovery{}).parsePod(pod).Health; health != models.HealthDegraded {
		t.Errorf("running pod with an unready container health = %s, want degraded", health)
	}
}

func TestParseNodeReportsRolesCapacityAndReadiness(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": "", "node-role.kubernetes.io/worker": ""}},
		Status: corev1.NodeStatus{
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi"), corev1.ResourcePods: resource.MustParse("110")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("7500m"), corev1.ResourceMemory: resource.MustParse("30Gi"), corev1.ResourcePods: resource.MustParse("100")},
			NodeInfo:    corev1.NodeSystemInfo{KubeletVersion: "v1.31.2", ContainerRuntimeVersion: "containerd://1.7.0", OSImage: "Ubuntu", KernelVersion: "6.8"},
		},
	}
	got := (&Discovery{}).parseNode(node)
	if got.Status != "Ready" || got.Health != models.HealthHealthy || !sameStrings(got.Roles, []string{"control-plane", "worker"}) {
		t.Fatalf("unexpected node readiness or roles: %+v", got)
	}
	if got.CPUCapacity != "8" || got.MemoryCapacity != "32Gi" || got.PodsCapacity != 110 || got.CPUAllocatable != "7500m" || got.MemoryAllocatable != "30Gi" || got.PodsAllocatable != 100 {
		t.Fatalf("node capacity/allocatable data mismatch: %+v", got)
	}
	if got.KubernetesVersion != "v1.31.2" || got.ContainerRuntime != "containerd://1.7.0" || got.OSImage != "Ubuntu" || got.KernelVersion != "6.8" {
		t.Fatalf("node runtime details mismatch: %+v", got)
	}
	node.Status.Conditions[0].Status = corev1.ConditionFalse
	if got := (&Discovery{}).parseNode(node); got.Status != "NotReady" || got.Health != models.HealthUnhealthy {
		t.Errorf("not-ready condition mapped incorrectly: status=%s health=%s", got.Status, got.Health)
	}
	if got := (&Discovery{}).parseNode(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}}); !sameStrings(got.Roles, []string{"worker"}) {
		t.Errorf("node without role labels should default to worker, got %v", got.Roles)
	}
}

func TestParseWorkloadsReportsReplicaHealthAndPodTemplateShape(t *testing.T) {
	replicas := int32(3)
	container := corev1.Container{Name: "web", Image: "nginx:1.27", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}}, Env: []corev1.EnvVar{{Name: "MODE", Value: "prod"}}, EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "web-secret"}}}}, Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}}}
	selector := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", Labels: map[string]string{"app": "web", "helm.sh/chart": "web-1.2.3"}, Annotations: map[string]string{"meta.helm.sh/release-name": "storefront"}, Generation: 9},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas, Selector: selector, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}, ServiceAccountName: "web-sa", ImagePullSecrets: []corev1.LocalObjectReference{{Name: "registry"}}}}},
		Status:     appsv1.DeploymentStatus{AvailableReplicas: 2, ReadyReplicas: 2, UpdatedReplicas: 3, ObservedGeneration: 8},
	}
	got := (&Discovery{}).parseDeployment(deployment)
	if got.Health != models.HealthDegraded || got.Replicas != 3 || got.AvailableReplicas != 2 || got.ReadyReplicas != 2 || got.UpdatedReplicas != 3 {
		t.Fatalf("deployment health or replica counts incorrect: %+v", got)
	}
	if got.Strategy != "RollingUpdate" || got.Generation != 9 || got.ObservedGeneration != 8 || got.ServiceAccount != "web-sa" || got.ChartVersion != "web-1.2.3" || got.HelmRelease != "storefront" || !sameStrings(got.ImagePullSecrets, []string{"registry"}) {
		t.Fatalf("deployment metadata was not preserved: %+v", got)
	}
	if len(got.Containers) != 1 || got.Containers[0].Name != "web" || got.Containers[0].Image != "nginx:1.27" || got.Containers[0].Ports[0].ContainerPort != 8080 || !sameStrings(got.Containers[0].EnvKeys, []string{"MODE"}) || !sameStrings(got.Containers[0].EnvFrom, []string{"secret/web-secret"}) || got.Containers[0].Resources.Requests["cpu"] != "100m" {
		t.Fatalf("deployment container details mismatch: %+v", got.Containers)
	}
	deployment.Status.AvailableReplicas = 0
	if got := (&Discovery{}).parseDeployment(deployment); got.Health != models.HealthUnhealthy {
		t.Errorf("zero available replicas should be unhealthy, got %s", got.Health)
	}
	deployment.Status.AvailableReplicas = replicas
	if got := (&Discovery{}).parseDeployment(deployment); got.Health != models.HealthHealthy {
		t.Errorf("all replicas available should be healthy, got %s", got.Health)
	}
	deployment.Spec.Strategy.Type = appsv1.RecreateDeploymentStrategyType
	if got := (&Discovery{}).parseDeployment(deployment); got.Strategy != "Recreate" {
		t.Errorf("explicit deployment strategy lost: %s", got.Strategy)
	}

	stateful := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"}, Spec: appsv1.StatefulSetSpec{Replicas: &replicas, ServiceName: "db", Selector: selector, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}}}, VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}}}, Status: appsv1.StatefulSetStatus{ReadyReplicas: 1, CurrentReplicas: 3, UpdatedReplicas: 2}}
	statefulModel := (&Discovery{}).parseStatefulSet(stateful)
	if statefulModel.Health != models.HealthDegraded || statefulModel.ServiceName != "db" || !sameStrings(statefulModel.VolumeClaimTemplates, []string{"data"}) || statefulModel.CurrentReplicas != 3 {
		t.Errorf("statefulset details or health mismatch: %+v", statefulModel)
	}
	stateful.Status.ReadyReplicas = 0
	if got := (&Discovery{}).parseStatefulSet(stateful); got.Health != models.HealthUnhealthy {
		t.Errorf("statefulset with no ready replicas should be unhealthy, got %s", got.Health)
	}

	daemon := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "node-agent", Namespace: "kube-system"}, Spec: appsv1.DaemonSetSpec{Selector: selector, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}}}}, Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 4, CurrentNumberScheduled: 4, NumberReady: 3, NumberAvailable: 3}}
	if got := (&Discovery{}).parseDaemonSet(daemon); got.Health != models.HealthDegraded || got.DesiredNumberScheduled != 4 || got.NumberReady != 3 {
		t.Errorf("daemonset readiness mismatch: %+v", got)
	}
	daemon.Status.NumberReady = 0
	if got := (&Discovery{}).parseDaemonSet(daemon); got.Health != models.HealthUnhealthy {
		t.Errorf("daemonset with no ready nodes should be unhealthy, got %s", got.Health)
	}
}

func TestParseStorageAndSecretMetadataDoesNotExposeValues(t *testing.T) {
	d := &Discovery{}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "prod"}, Data: map[string]string{"config.yaml": "private-config"}, BinaryData: map[string][]byte{"bundle": []byte("binary")}}
	cmModel := d.parseConfigMap(cm)
	if cmModel.ID != "configmap/prod/app" || !sameStrings(cmModel.DataKeys, []string{"config.yaml", "bundle"}) {
		t.Fatalf("configmap keys mismatch: %+v", cmModel)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credentials", Namespace: "prod"}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"password": []byte("must-not-appear")}, StringData: map[string]string{"token": "must-not-appear-either"}}
	secretModel := d.parseSecret(secret)
	if secretModel.ID != "secret/prod/credentials" || secretModel.Type != string(corev1.SecretTypeOpaque) || !sameStrings(secretModel.DataKeys, []string{"password", "token"}) {
		t.Fatalf("secret metadata mismatch: %+v", secretModel)
	}
	if len(secretModel.DataKeys) != 2 {
		t.Fatalf("secret values leaked into metadata: %+v", secretModel)
	}

	class := "fast"
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "prod"}, Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}}, VolumeName: "pv-data"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
	pvcModel := d.parsePVC(pvc)
	if pvcModel.Health != models.HealthHealthy || pvcModel.RequestedStorage != "10Gi" || pvcModel.StorageClass != "fast" || pvcModel.VolumeName != "pv-data" || !sameStrings(pvcModel.AccessModes, []string{"ReadWriteOnce"}) {
		t.Fatalf("PVC fields mismatch: %+v", pvcModel)
	}
	pvc.Status.Phase = corev1.ClaimPending
	if got := d.parsePVC(pvc); got.Health != models.HealthDegraded {
		t.Errorf("unbound PVC should be degraded, got %s", got.Health)
	}

	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-data"}, Spec: corev1.PersistentVolumeSpec{Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain, StorageClassName: "fast", ClaimRef: &corev1.ObjectReference{Namespace: "prod", Name: "data"}}, Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound}}
	pvModel := d.parsePV(pv)
	if pvModel.Health != models.HealthHealthy || pvModel.Capacity != "10Gi" || pvModel.ClaimRef != "prod/data" || pvModel.ReclaimPolicy != "Retain" || pvModel.StorageClass != "fast" {
		t.Fatalf("PV fields mismatch: %+v", pvModel)
	}
	pv.Status.Phase = corev1.VolumeReleased
	if got := d.parsePV(pv); got.Health != models.HealthDegraded {
		t.Errorf("released PV should be degraded, got %s", got.Health)
	}
	storageClass := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}, Provisioner: "example.csi", Parameters: map[string]string{"tier": "ssd"}}
	scModel := d.parseStorageClass(storageClass)
	if scModel.ReclaimPolicy != "Delete" || scModel.VolumeBindingMode != "Immediate" || scModel.Parameters["tier"] != "ssd" {
		t.Fatalf("storage class defaults or parameters mismatch: %+v", scModel)
	}
}

func TestParseServiceIngressAndEventHealth(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"}, Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.8"}}}}})
	d := &Discovery{clientset: client}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, ClusterIP: "10.96.0.4", ExternalIPs: []string{"192.0.2.4"}, Selector: map[string]string{"app": "api"}, Ports: []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: intstr.FromInt(8080), NodePort: 30080}}}}
	svcModel := d.parseService(ctx, svc)
	if svcModel.ID != "service/prod/api" || svcModel.Health != models.HealthHealthy || !svcModel.HasEndpoints || svcModel.ServiceType != "NodePort" || svcModel.ClusterIP != "10.96.0.4" || svcModel.Ports[0].TargetPort != "8080" || svcModel.Ports[0].NodePort != 30080 {
		t.Fatalf("service fields mismatch: %+v", svcModel)
	}
	client.PrependReactor("get", "endpoints", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "endpoints"}, "missing")
	})
	noEndpoints := d.parseService(ctx, svc)
	if noEndpoints.HasEndpoints || noEndpoints.Health != models.HealthDegraded {
		t.Errorf("service without endpoint addresses should be degraded: %+v", noEndpoints)
	}
	svc.Spec.Type = corev1.ServiceTypeExternalName
	if got := d.parseService(ctx, svc); got.Health != models.HealthHealthy {
		t.Errorf("ExternalName service without endpoints should stay healthy, got %s", got.Health)
	}

	class, prefix := "nginx", networkingv1.PathTypePrefix
	ingress := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"}, Spec: networkingv1.IngressSpec{IngressClassName: &class, TLS: []networkingv1.IngressTLS{{Hosts: []string{"example.com"}, SecretName: "tls"}}, Rules: []networkingv1.IngressRule{{Host: "example.com", IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &prefix, Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "api", Port: networkingv1.ServiceBackendPort{Name: "8080"}}}}}}}}}}}
	ingModel := d.parseIngress(ingress)
	if ingModel.ID != "ingress/prod/web" || ingModel.IngressClass != "nginx" || ingModel.Rules[0].Host != "example.com" || ingModel.Rules[0].Paths[0].ServiceName != "api" || ingModel.Rules[0].Paths[0].ServicePort != 8080 || ingModel.Rules[0].Paths[0].PathType != "Prefix" || ingModel.TLS[0].SecretName != "tls" {
		t.Fatalf("ingress routing details mismatch: %+v", ingModel)
	}

	for _, tt := range []struct {
		reason, message, eventType, category string
		critical                             bool
	}{
		{"ErrImagePull", "cannot fetch image", "Warning", "image_pull", true},
		{"BackOff", "CrashLoopBackOff", "Warning", "crash_loop", true},
		{"Unhealthy", "probe failed", "Warning", "probe_failure", true},
		{"FailedScheduling", "insufficient cpu", "Warning", "scheduling_failure", true},
		{"FailedMount", "volume", "Warning", "volume_mount", true},
		{"OOMKilled", "memory", "Warning", "oom_killed", true},
		{"Failed", "Create container failed", "Warning", "container_failure", true},
		{"NetworkUnavailable", "network", "Warning", "network_issue", true},
		{"NodeNotReady", "node", "Normal", "node_issue", true},
		{"Failed", "something", "Warning", "warning", false},
		{"Started", "container started", "Normal", "normal", false},
	} {
		gotCategory, gotCritical := classifyEvent(tt.reason, tt.message, tt.eventType)
		if gotCategory != tt.category || gotCritical != tt.critical {
			t.Errorf("classifyEvent(%q, %q, %q) = %q, %t, want %q, %t", tt.reason, tt.message, tt.eventType, gotCategory, gotCritical, tt.category, tt.critical)
		}
	}
}

func TestParseJobCronJobAndNamespaceHealth(t *testing.T) {
	d := &Discovery{}
	ns := d.parseNamespace(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "terminating"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceTerminating}})
	if ns.ID != "namespace/terminating" || ns.Status != "Terminating" || ns.Health != models.HealthDegraded {
		t.Fatalf("namespace status mapping mismatch: %+v", ns)
	}
	if got := d.parseNamespace(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}); got.Status != "Active" || got.Health != models.HealthHealthy {
		t.Errorf("empty namespace phase should default to Active: %+v", got)
	}

	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "prod", OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "backup-daily"}}}, Status: batchv1.JobStatus{Active: 1}}
	jobModel := d.parseJob(job)
	if jobModel.Completions != 1 || jobModel.Parallelism != 1 || jobModel.Health != models.HealthDegraded || jobModel.OwnerKind != "CronJob" || jobModel.OwnerName != "backup-daily" {
		t.Fatalf("active job defaults/state mismatch: %+v", jobModel)
	}
	job.Status.Failed = 1
	if got := d.parseJob(job); got.Health != models.HealthUnhealthy {
		t.Errorf("failed job should be unhealthy, got %s", got.Health)
	}
	completions, parallelism := int32(4), int32(2)
	job.Spec.Completions, job.Spec.Parallelism = &completions, &parallelism
	if got := d.parseJob(job); got.Completions != 4 || got.Parallelism != 2 {
		t.Errorf("job configured parallelism/completions mismatch: %+v", got)
	}

	suspend := true
	cron := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "prod"}, Spec: batchv1.CronJobSpec{Schedule: "0 2 * * *", Suspend: &suspend}, Status: batchv1.CronJobStatus{Active: []corev1.ObjectReference{{Name: "backup-123"}}}}
	cronModel := d.parseCronJob(cron)
	if cronModel.Schedule != "0 2 * * *" || !cronModel.Suspend || cronModel.Active != 1 || cronModel.Health != models.HealthDegraded {
		t.Fatalf("suspended cronjob state mismatch: %+v", cronModel)
	}
	suspend = false
	if got := d.parseCronJob(cron); got.Health != models.HealthHealthy || got.Suspend {
		t.Errorf("active cronjob health mismatch: %+v", got)
	}
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	gotCopy, wantCopy := append([]string(nil), got...), append([]string(nil), want...)
	sort.Strings(gotCopy)
	sort.Strings(wantCopy)
	for i := range gotCopy {
		if gotCopy[i] != wantCopy[i] {
			return false
		}
	}
	return true
}
