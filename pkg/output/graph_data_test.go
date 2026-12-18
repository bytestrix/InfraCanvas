package output

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func graphBase(id string, kind models.EntityType) models.BaseEntity {
	return models.BaseEntity{ID: id, Type: kind, Health: models.HealthHealthy, Timestamp: time.Unix(1, 0)}
}

func TestEntityToNodePreservesTopologyData(t *testing.T) {
	spec := []models.ContainerSpec{{Name: "app", Image: "example/app:v1", Ports: []models.ContainerPort{{Name: "http", ContainerPort: 8080, Protocol: "TCP"}}, EnvKeys: []string{"TOKEN"}, EnvFrom: []string{"config/app"}, Resources: models.ResourceRequirements{Requests: map[string]string{"cpu": "100m"}, Limits: map[string]string{"memory": "128Mi"}}}}
	entities := []struct {
		name   string
		id     string
		entity models.Entity
		label  string
	}{
		{"host", "host", &models.Host{BaseEntity: graphBase("host", models.EntityTypeHost), Hostname: "node-a", OS: "Linux", OSVersion: "1", Architecture: "amd64", CPUUsagePercent: 12.5, MemoryUsagePercent: 25, Filesystems: []models.Filesystem{{MountPoint: "/", UsagePercent: 40}}}, "node-a"},
		{"container", "container", &models.Container{BaseEntity: models.BaseEntity{ID: "container", Type: models.EntityTypeContainer, Health: models.HealthHealthy, Labels: map[string]string{"runtime": "docker", "lxdType": "container"}}, Name: "web", Image: "nginx", State: "running", PortMappings: []models.PortMapping{{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}}, Mounts: []models.Mount{{Source: "data", Destination: "/data"}}, Environment: map[string]string{"TOKEN": "[REDACTED]"}, ComposeProject: "demo", ComposeService: "web"}, "web"},
		{"image", "image", &models.Image{BaseEntity: graphBase("image", models.EntityTypeImage), Repository: "registry.example/team/app", Tag: "v1", Digest: "sha256:abc", UsedByContainers: []string{"container"}}, "app"},
		{"unnamed image", "unnamed", &models.Image{BaseEntity: graphBase("unnamed", models.EntityTypeImage), Repository: "<none>", Tag: "<none>"}, "unnamed-image"},
		{"process", "process", &models.Process{BaseEntity: graphBase("process", models.EntityTypeProcess), Name: "nginx", PID: 42, User: "www", CommandLine: "nginx -g daemon", ListeningPorts: []int{80}, ServiceUnit: "nginx.service"}, "nginx"},
		{"service", "service", &models.Service{BaseEntity: graphBase("service", models.EntityTypeService), Name: "nginx.service", Status: "active/running", Ports: []int{80}, MainPID: 42}, "nginx"},
		{"volume", "volume", &models.Volume{BaseEntity: graphBase("volume", models.EntityTypeVolume), Name: "data", Driver: "local", MountPoint: "/var/lib/data"}, "data"},
		{"network", "network", &models.Network{BaseEntity: graphBase("network", models.EntityTypeNetwork), Name: "bridge", Driver: "bridge", Scope: "local"}, "bridge"},
		{"pod", "pod", &models.Pod{BaseEntity: graphBase("pod", models.EntityTypePod), Name: "api", Namespace: "prod", Phase: "Running", NodeName: "node-a", PodIP: "10.0.0.4", Containers: []models.PodContainer{{Name: "api", Image: "api:v1", Ready: true, State: "running", CPURequest: "100m"}}}, "api"},
		{"deployment", "deployment", &models.Deployment{BaseEntity: graphBase("deployment", models.EntityTypeDeployment), Name: "api", Namespace: "prod", Replicas: 3, ReadyReplicas: 2, AvailableReplicas: 2, UpdatedReplicas: 3, HelmRelease: "app", ChartVersion: "1.2", Containers: spec}, "api"},
		{"statefulset", "statefulset", &models.StatefulSet{BaseEntity: graphBase("statefulset", models.EntityTypeStatefulSet), Name: "db", Namespace: "prod", Replicas: 3, ReadyReplicas: 2, ServiceName: "db", Containers: spec}, "db"},
		{"daemonset", "daemonset", &models.DaemonSet{BaseEntity: graphBase("daemonset", models.EntityTypeDaemonSet), Name: "agent", Namespace: "system", DesiredNumberScheduled: 3, NumberReady: 2, Containers: spec}, "agent"},
		{"job", "job", &models.Job{BaseEntity: graphBase("job", models.EntityTypeJob), Name: "backup", Namespace: "prod", Succeeded: 1}, "backup"},
		{"cronjob", "cronjob", &models.CronJob{BaseEntity: graphBase("cronjob", models.EntityTypeCronJob), Name: "backup", Namespace: "prod", Schedule: "0 * * * *"}, "backup"},
		{"k8s service", "k8s-service", &models.K8sService{BaseEntity: graphBase("k8s-service", models.EntityTypeK8sService), Name: "api", Namespace: "prod", ServiceType: "ClusterIP", ClusterIP: "10.96.0.4", HasEndpoints: true}, "api"},
		{"ingress", "ingress", &models.Ingress{BaseEntity: graphBase("ingress", models.EntityTypeIngress), Name: "public", Namespace: "prod", IngressClass: "nginx", Rules: []models.IngressRule{{Host: "example.com"}, {Host: ""}}}, "public"},
		{"namespace", "namespace", &models.Namespace{BaseEntity: graphBase("namespace", models.EntityTypeNamespace), Name: "prod", Status: "Active"}, "prod"},
		{"node", "node", &models.Node{BaseEntity: graphBase("node", models.EntityTypeNode), Name: "node-a", Status: "Ready", KubernetesVersion: "v1.30", Roles: []string{"worker"}, CPUCapacity: "4", MemoryCapacity: "8Gi"}, "node-a"},
		{"pvc", "pvc", &models.PersistentVolumeClaim{BaseEntity: graphBase("pvc", models.EntityTypePVC), Name: "data", Namespace: "prod", StorageClass: "fast", RequestedStorage: "10Gi", AccessModes: []string{"ReadWriteOnce"}}, "data"},
		{"pv", "pv", &models.PersistentVolume{BaseEntity: graphBase("pv", models.EntityTypePV), Name: "pv-1", Capacity: "10Gi", ReclaimPolicy: "Retain"}, "pv-1"},
		{"storage class", "sc", &models.StorageClass{BaseEntity: graphBase("sc", models.EntityTypeStorageClass), Name: "fast", Provisioner: "csi.example", ReclaimPolicy: "Delete"}, "fast"},
		{"config map", "cm", &models.ConfigMap{BaseEntity: graphBase("cm", models.EntityTypeConfigMap), Name: "settings", Namespace: "prod", DataKeys: []string{"a"}}, "settings"},
		{"secret", "secret", &models.Secret{BaseEntity: graphBase("secret", models.EntityTypeSecret), Name: "credentials", Namespace: "prod", Type: "Opaque", DataKeys: []string{"password"}}, "credentials"},
		{"event", "event", &models.Event{BaseEntity: graphBase("event", models.EntityTypeEvent), Reason: "BackOff", ObjectKind: "Pod", ObjectName: "api", ObjectNamespace: "prod", EventType: "Warning", Message: "container restart", IsCritical: true}, "BackOff"},
		{"cluster", "cluster", &models.Cluster{BaseEntity: graphBase("cluster", models.EntityTypeCluster), Name: "prod-cluster", Platform: "EKS", Version: "1.30", APIServer: "https://api.example"}, "prod-cluster"},
		{"container runtime", "runtime", &models.ContainerRuntime{BaseEntity: graphBase("runtime", models.EntityTypeContainerRuntime), RuntimeType: "containerd", Version: "1.7"}, "containerd"},
		{"unknown type", "unknown", &models.BaseEntity{ID: "unknown", Type: "custom"}, "unknown"},
	}
	f := &GraphFormatter{}
	for _, tt := range entities {
		t.Run(tt.name, func(t *testing.T) {
			node := f.entityToNode(tt.id, tt.entity)
			if node.ID != tt.id || node.Label != tt.label || node.Type != string(tt.entity.GetType()) || node.Health != string(tt.entity.GetHealth()) {
				t.Fatalf("node identity/label mapping incorrect: %#v", node)
			}
			if node.Metadata == nil {
				t.Fatal("node metadata should always be initialized")
			}
		})
	}
}

func TestGraphFormatterFiltersNoiseWithoutLeakingSecrets(t *testing.T) {
	host := &models.Host{BaseEntity: graphBase("host", models.EntityTypeHost), Hostname: "node"}
	critical := &models.Service{BaseEntity: graphBase("critical", models.EntityTypeService), Name: "ssh.service", IsCritical: true}
	noiseService := &models.Service{BaseEntity: graphBase("noise-service", models.EntityTypeService), Name: "timer.service", Status: "active/dead"}
	listener := &models.Process{BaseEntity: graphBase("listener", models.EntityTypeProcess), Name: "web", ListeningPorts: []int{8080}}
	noiseProcess := &models.Process{BaseEntity: graphBase("noise-process", models.EntityTypeProcess), Name: "shell"}
	danglingImage := &models.Image{BaseEntity: graphBase("dangling", models.EntityTypeImage), Repository: "<none>", Tag: "<none>"}
	config := &models.ConfigMap{BaseEntity: graphBase("config", models.EntityTypeConfigMap), Name: "config"}
	secret := &models.Secret{BaseEntity: graphBase("secret", models.EntityTypeSecret), Name: "secret", DataKeys: []string{"password"}}
	infoEvent := &models.Event{BaseEntity: graphBase("info", models.EntityTypeEvent), Reason: "Scheduled", IsCritical: false}
	criticalEvent := &models.Event{BaseEntity: graphBase("warning", models.EntityTypeEvent), Reason: "CrashLoop", IsCritical: true, Message: "failed"}
	connectedPod := &models.Pod{BaseEntity: graphBase("pod", models.EntityTypePod), Name: "api", Phase: "Running"}
	orphanPVC := &models.PersistentVolumeClaim{BaseEntity: graphBase("orphan-pvc", models.EntityTypePVC), Name: "unused"}
	snapshot := &models.InfraSnapshot{
		Timestamp: time.Unix(5, 0), HostID: "host",
		Entities: map[string]models.Entity{
			"host": host, "critical": critical, "noise-service": noiseService,
			"listener": listener, "noise-process": noiseProcess, "dangling": danglingImage,
			"config": config, "secret": secret, "info": infoEvent,
			"warning": criticalEvent, "pod": connectedPod, "orphan-pvc": orphanPVC,
		},
		Relations: []models.Relation{
			{SourceID: "warning", TargetID: "pod", Type: models.RelationRelatesTo},
			{SourceID: "host", TargetID: "critical", Type: models.RelationDependsOn},
			{SourceID: "host", TargetID: "listener", Type: models.RelationDependsOn},
		},
		Metadata: models.SnapshotMetadata{Scope: []string{"host", "kubernetes"}},
	}
	raw, err := (&GraphFormatter{FilterNoise: true}).Format(snapshot)
	if err != nil {
		t.Fatalf("Format() error: %v", err)
	}
	var got GraphOutput
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, n := range got.Nodes {
		ids[n.ID] = true
	}
	for _, id := range []string{"host", "critical", "listener", "warning", "pod", "group:dangling-images"} {
		if !ids[id] {
			t.Errorf("expected visible topology node %q; got %v", id, ids)
		}
	}
	for _, id := range []string{"noise-service", "noise-process", "dangling", "config", "secret", "info", "orphan-pvc"} {
		if ids[id] {
			t.Errorf("noise/orphan entity %q should be removed", id)
		}
	}
	if got.Stats.TotalNodes != len(got.Nodes) || got.Stats.TotalEdges != len(got.Edges) || got.Stats.FilteredOut.DanglingImages != 1 || got.Stats.FilteredOut.OrphanedNodes != 1 {
		t.Errorf("graph counts/filter statistics inconsistent: %#v", got.Stats)
	}
	if len(got.Edges) != 3 {
		t.Errorf("expected relations between retained nodes only, got %#v", got.Edges)
	}
	if strings.Contains(string(raw), "password") {
		t.Fatal("graph output leaked a secret data key")
	}
}
