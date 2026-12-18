package relationships

import (
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func base(id string, typ models.EntityType) models.BaseEntity {
	return models.BaseEntity{ID: id, Type: typ, Labels: map[string]string{}}
}

func relKey(r models.Relation) string {
	return r.SourceID + "→" + r.TargetID + "→" + string(r.Type)
}

func relSet(rels []models.Relation) map[string]models.Relation {
	out := make(map[string]models.Relation, len(rels))
	for _, r := range rels {
		out[relKey(r)] = r
	}
	return out
}

func TestExtraFindHelpers(t *testing.T) {
	entities := map[string]models.Entity{
		"host1":  &models.Host{BaseEntity: base("host1", models.EntityTypeHost)},
		"img1":   &models.Image{BaseEntity: base("img1", models.EntityTypeImage), ImageID: "sha256:abc123", Repository: "nginx", Tag: "1.2"},
		"vol1":   &models.Volume{BaseEntity: base("vol1", models.EntityTypeVolume), Name: "data"},
		"net1":   &models.Network{BaseEntity: base("net1", models.EntityTypeNetwork), Name: "bridge"},
		"node1":  &models.Node{BaseEntity: base("node1", models.EntityTypeNode), Name: "worker-1"},
		"dep1":   &models.Deployment{BaseEntity: base("dep1", models.EntityTypeDeployment), Name: "api", Namespace: "prod"},
		"sts1":   &models.StatefulSet{BaseEntity: base("sts1", models.EntityTypeStatefulSet), Name: "db", Namespace: "prod"},
		"ds1":    &models.DaemonSet{BaseEntity: base("ds1", models.EntityTypeDaemonSet), Name: "agent", Namespace: "prod"},
		"job1":   &models.Job{BaseEntity: base("job1", models.EntityTypeJob), Name: "job-x", Namespace: "prod"},
		"cron1":  &models.CronJob{BaseEntity: base("cron1", models.EntityTypeCronJob), Name: "cron-x", Namespace: "prod"},
		"svc1":   &models.K8sService{BaseEntity: base("svc1", models.EntityTypeK8sService), Name: "web", Namespace: "prod"},
		"cm1":    &models.ConfigMap{BaseEntity: base("cm1", models.EntityTypeConfigMap), Name: "cfg", Namespace: "prod"},
		"sec1":   &models.Secret{BaseEntity: base("sec1", models.EntityTypeSecret), Name: "secret", Namespace: "prod"},
		"pvc1":   &models.PersistentVolumeClaim{BaseEntity: base("pvc1", models.EntityTypePVC), Name: "claim", Namespace: "prod"},
		"pv1":    &models.PersistentVolume{BaseEntity: base("pv1", models.EntityTypePV), Name: "volume1"},
		"sc1":    &models.StorageClass{BaseEntity: base("sc1", models.EntityTypeStorageClass), Name: "standard"},
	}

	b := NewBuilder()
	t.Run("findHostEntity", func(t *testing.T) {
		if got := b.findHostEntity(entities); got != "host1" {
			t.Errorf("findHostEntity = %q", got)
		}
		if got := b.findHostEntity(map[string]models.Entity{}); got != "" {
			t.Errorf("empty findHostEntity = %q", got)
		}
	})

	t.Run("findImageByID", func(t *testing.T) {
		for _, id := range []string{"sha256:abc123", "abc123", "sha256:deadbeef"} {
			// Only the first two match the stored image; the third must not.
			want := "img1"
			if id == "sha256:deadbeef" {
				want = ""
			}
			if got := b.findImageByID(entities, id); got != want {
				t.Errorf("findImageByID(%q) = %q, want %q", id, got, want)
			}
		}
		// Entity ID stored with sha256 prefix, query without.
		m := map[string]models.Entity{"i": &models.Image{BaseEntity: base("i", models.EntityTypeImage), ImageID: "sha256:feed"}}
		if got := b.findImageByID(m, "feed"); got != "i" {
			t.Errorf("clean match = %q", got)
		}
	})

	t.Run("named lookups", func(t *testing.T) {
		if got := b.findVolumeByName(entities, "data"); got != "vol1" {
			t.Errorf("volume = %q", got)
		}
		if got := b.findVolumeByName(entities, "missing"); got != "" {
			t.Errorf("missing volume = %q", got)
		}
		if got := b.findNetworkByName(entities, "bridge"); got != "net1" {
			t.Errorf("network = %q", got)
		}
		if got := b.findNodeByName(entities, "worker-1"); got != "node1" {
			t.Errorf("node = %q", got)
		}
		if got := b.findServiceByName(entities, "prod", "web"); got != "svc1" {
			t.Errorf("service = %q", got)
		}
		if got := b.findServiceByName(entities, "dev", "web"); got != "" {
			t.Errorf("service wrong ns = %q", got)
		}
		if got := b.findSecretByName(entities, "prod", "secret"); got != "sec1" {
			t.Errorf("secret = %q", got)
		}
		if got := b.findConfigMapByName(entities, "prod", "cfg"); got != "cm1" {
			t.Errorf("configmap = %q", got)
		}
		if got := b.findPVCByName(entities, "prod", "claim"); got != "pvc1" {
			t.Errorf("pvc = %q", got)
		}
		if got := b.findPVByName(entities, "volume1"); got != "pv1" {
			t.Errorf("pv = %q", got)
		}
		if got := b.findStorageClassByName(entities, "standard"); got != "sc1" {
			t.Errorf("storageclass = %q", got)
		}
	})

	t.Run("findWorkloadByNameAndKind", func(t *testing.T) {
		tests := []struct{ kind, name, ns, want string }{
			{"Deployment", "api", "prod", "dep1"},
			{"deployment", "api", "dev", ""},
			{"StatefulSet", "db", "prod", "sts1"},
			{"DaemonSet", "agent", "prod", "ds1"},
			{"Job", "job-x", "prod", "job1"},
			{"CronJob", "cron-x", "prod", "cron1"},
			{"ReplicaSet", "api-abc", "prod", ""},
			{"Unknown", "x", "prod", ""},
		}
		for _, tt := range tests {
			if got := b.findWorkloadByNameAndKind(entities, tt.ns, tt.name, tt.kind); got != tt.want {
				t.Errorf("findWorkloadByNameAndKind(%q,%q,%q) = %q, want %q", tt.kind, tt.name, tt.ns, got, tt.want)
			}
		}
	})

	t.Run("findPodsByLabels", func(t *testing.T) {
		pods := map[string]models.Entity{
			"p1": &models.Pod{BaseEntity: baseWithLabels("p1", "app=web,tier=front"), Namespace: "prod"},
			"p2": &models.Pod{BaseEntity: baseWithLabels("p2", "app=web,tier=back"), Namespace: "prod"},
			"p3": &models.Pod{BaseEntity: baseWithLabels("p3", "app=web"), Namespace: "dev"},
		}
		if got := b.findPodsByLabels(pods, "prod", nil); len(got) != 0 {
			t.Errorf("empty selector should match nothing, got %v", got)
		}
		got := b.findPodsByLabels(pods, "prod", map[string]string{"app": "web"})
		if len(got) != 2 {
			t.Errorf("app=web in prod = %v, want 2 pods", got)
		}
		got = b.findPodsByLabels(pods, "prod", map[string]string{"app": "web", "tier": "front"})
		if len(got) != 1 || got[0] != "p1" {
			t.Errorf("multi-label = %v, want [p1]", got)
		}
		if got := b.findPodsByLabels(pods, "prod", map[string]string{"app": "db"}); len(got) != 0 {
			t.Errorf("no match = %v", got)
		}
	})
}

func baseWithLabels(id, labels string) models.BaseEntity {
	b := base(id, models.EntityTypePod)
	for _, pair := range splitComma(labels) {
		for i := 0; i < len(pair); i++ {
			if pair[i] == '=' {
				b.Labels[pair[:i]] = pair[i+1:]
				break
			}
		}
	}
	return b
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func TestExtraNormalizeImageName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"ghcr.io/cazelabs/foo:v1", "cazelabs/foo:v1"},
		{"docker.io/bitnami/foo:1.2", "bitnami/foo:1.2"},
		{"quay.io/org/img:tag", "org/img:tag"},
		{"registry.k8s.io/pause:3.9", "pause:3.9"},
		{"gcr.io/proj/img:v2", "proj/img:v2"},
		{"mcr.microsoft.com/dotnet:8", "dotnet:8"},
		{"library/python:3.12-slim", "python:3.12-slim"},
		{"foo@sha256:abc123", "foo"},
		{"ghcr.io/org/foo@sha256:abc", "org/foo"},
		{"nginx:latest", "nginx:latest"},
	}
	for _, tt := range tests {
		if got := normalizeImageName(tt.in); got != tt.want {
			t.Errorf("normalizeImageName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestExtraGetNamespace(t *testing.T) {
	b := NewBuilder()
	tests := []struct {
		entity models.Entity
		want   string
	}{
		{&models.Deployment{Namespace: "a"}, "a"},
		{&models.StatefulSet{Namespace: "b"}, "b"},
		{&models.DaemonSet{Namespace: "c"}, "c"},
		{&models.Job{Namespace: "d"}, "d"},
		{&models.CronJob{Namespace: "e"}, "e"},
		{&models.K8sService{Namespace: "f"}, "f"},
		{&models.Ingress{Namespace: "g"}, "g"},
		{&models.PersistentVolumeClaim{Namespace: "h"}, "h"},
		{&models.Pod{Namespace: "i"}, ""},
		{&models.Host{}, ""},
	}
	for _, tt := range tests {
		if got := b.getNamespace(tt.entity); got != tt.want {
			t.Errorf("getNamespace(%T) = %q, want %q", tt.entity, got, tt.want)
		}
	}
}

func TestExtraFindEventTarget(t *testing.T) {
	b := NewBuilder()
	entities := map[string]models.Entity{
		"pod/prod/web-1":             &models.Pod{BaseEntity: base("pod/prod/web-1", models.EntityTypePod)},
		"deployment/prod/api":        &models.Deployment{BaseEntity: base("deployment/prod/api", models.EntityTypeDeployment)},
		"statefulset/prod/db":        &models.StatefulSet{BaseEntity: base("statefulset/prod/db", models.EntityTypeStatefulSet)},
		"daemonset/prod/agent":       &models.DaemonSet{BaseEntity: base("daemonset/prod/agent", models.EntityTypeDaemonSet)},
		"job/prod/j":                 &models.Job{BaseEntity: base("job/prod/j", models.EntityTypeJob)},
		"cronjob/prod/c":             &models.CronJob{BaseEntity: base("cronjob/prod/c", models.EntityTypeCronJob)},
		"service/prod/svc":           &models.K8sService{BaseEntity: base("service/prod/svc", models.EntityTypeK8sService)},
		"pvc/prod/claim":             &models.PersistentVolumeClaim{BaseEntity: base("pvc/prod/claim", models.EntityTypePVC)},
		"node/node-1":                &models.Node{BaseEntity: base("node/node-1", models.EntityTypeNode)},
	}
	tests := []struct {
		kind, ns, name, want string
	}{
		{"Pod", "prod", "web-1", "pod/prod/web-1"},
		{"pod", "prod", "web-1", "pod/prod/web-1"},
		{"Deployment", "prod", "api", "deployment/prod/api"},
		{"StatefulSet", "prod", "db", "statefulset/prod/db"},
		{"DaemonSet", "prod", "agent", "daemonset/prod/agent"},
		{"Job", "prod", "j", "job/prod/j"},
		{"CronJob", "prod", "c", "cronjob/prod/c"},
		{"Service", "prod", "svc", "service/prod/svc"},
		{"PersistentVolumeClaim", "prod", "claim", "pvc/prod/claim"},
		{"Node", "", "node-1", "node/node-1"},
		{"ConfigMap", "prod", "cfg", ""},
		{"Pod", "prod", "missing", ""},
	}
	for _, tt := range tests {
		event := &models.Event{ObjectKind: tt.kind, ObjectNamespace: tt.ns, ObjectName: tt.name}
		if got := b.findEventTarget(entities, event); got != tt.want {
			t.Errorf("findEventTarget(%q,%q,%q) = %q, want %q", tt.kind, tt.ns, tt.name, got, tt.want)
		}
	}
}

func TestExtraFindRelatedAndGraphExport(t *testing.T) {
	b := NewBuilder()
	relations := []models.Relation{
		{SourceID: "a", TargetID: "b", Type: models.RelationUses},
		{SourceID: "a", TargetID: "c", Type: models.RelationUses},
		{SourceID: "a", TargetID: "d", Type: models.RelationOwns},
		{SourceID: "b", TargetID: "a", Type: models.RelationUses},
	}
	got := b.FindRelated("a", models.RelationUses, relations)
	if len(got) != 2 || got[0] != "b" || got[1] != "c" {
		t.Errorf("FindRelated = %v", got)
	}
	if got := b.FindRelated("a", models.RelationMounts, relations); len(got) != 0 {
		t.Errorf("FindRelated(no type) = %v", got)
	}
	if got := b.FindRelated("nonexistent", models.RelationUses, relations); len(got) != 0 {
		t.Errorf("FindRelated(unknown source) = %v", got)
	}

	graph := b.GetDependencyGraph("a", relations)
	if graph.Root != "a" || len(graph.Dependencies) == 0 || len(graph.Dependents) == 0 {
		t.Fatalf("unexpected graph: %+v", graph)
	}
	for _, want := range []string{"b", "c", "d"} {
		if !containsString(graph.Dependencies["a"], want) {
			t.Errorf("Dependencies[a] = %v, missing %q", graph.Dependencies["a"], want)
		}
	}
	exported := graph.ExportGraph()
	if len(exported.Nodes) == 0 || len(exported.Edges) == 0 {
		t.Errorf("ExportGraph = %+v", exported)
	}
}

func TestExtraDockerRelationshipRules(t *testing.T) {
	entities := map[string]models.Entity{
		"host1": &models.Host{BaseEntity: base("host1", models.EntityTypeHost)},
		"rt1":   &models.ContainerRuntime{BaseEntity: base("rt1", models.EntityTypeContainerRuntime)},
		"img1":  &models.Image{BaseEntity: base("img1", models.EntityTypeImage), ImageID: "sha256:aaa", Repository: "nginx", Tag: "1.2"},
		"img2":  &models.Image{BaseEntity: base("img2", models.EntityTypeImage), Repository: "<none>", Tag: "<none>"},
		"vol1":  &models.Volume{BaseEntity: base("vol1", models.EntityTypeVolume), Name: "data"},
		"net1":  &models.Network{BaseEntity: base("net1", models.EntityTypeNetwork), Name: "bridge"},
		"c1": &models.Container{BaseEntity: base("c1", models.EntityTypeContainer),
			ImageID: "sha256:aaa", Image: "nginx:1.2",
			Mounts:  []models.Mount{{Type: "volume", Source: "data", Destination: "/data", Mode: "rw"}, {Type: "bind", Source: "/tmp", Destination: "/tmp"}},
			NetworkMode: "bridge",
		},
		"c2": &models.Container{BaseEntity: base("c2", models.EntityTypeContainer),
			Networks: []string{"bridge", "missing"},
		},
	}
	b := NewBuilder()
	got := relSet(b.buildDockerRelationships(entities))

	for _, key := range []string{
		"c1→img1→USES",
		"c1→vol1→MOUNTS",
		"c1→net1→CONNECTS_TO", // NetworkMode fallback
		"c2→net1→CONNECTS_TO", // Networks list
		"c1→host1→RUNS_ON",
		"c2→host1→RUNS_ON",
		"rt1→host1→RUNS_ON",
		"rt1→img1→CONTAINS",
		"rt1→vol1→CONTAINS",
		"rt1→net1→CONTAINS",
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing relation %q in %v", key, got)
		}
	}
	if _, ok := got["rt1→img2→CONTAINS"]; ok {
		t.Error("<none> image should not get a CONTAINS relation")
	}
	if r, ok := got["c1→vol1→MOUNTS"]; !ok || r.Properties["destination"] != "/data" || r.Properties["mode"] != "rw" {
		t.Errorf("mount properties = %+v", r.Properties)
	}
	if r, ok := got["c1→img1→USES"]; !ok || r.Properties["image"] != "nginx:1.2" {
		t.Errorf("image properties = %+v", r.Properties)
	}

	// Deduplication: BuildRelationships emits each source+target+type only once.
	all := b.BuildRelationships(entities)
	seen := map[string]bool{}
	for _, r := range all {
		if seen[relKey(r)] {
			t.Errorf("duplicate relation %s", relKey(r))
		}
		seen[relKey(r)] = true
	}
}

func TestExtraHostServiceRelationshipRules(t *testing.T) {
	entities := map[string]models.Entity{
		"host1": &models.Host{BaseEntity: base("host1", models.EntityTypeHost)},
		"svc-web": &models.Service{
			BaseEntity: base("svc-web", models.EntityTypeService), Name: "web.service",
			Ports: []int{8080}, OutboundPorts: []int{5432, 8080},
		},
		"svc-db": &models.Service{
			BaseEntity: base("svc-db", models.EntityTypeService), Name: "db.service",
			Ports: []int{5432},
		},
		"proc-standalone": &models.Process{
			BaseEntity: base("proc-standalone", models.EntityTypeProcess), PID: 100,
			ListeningPorts: []int{9000}, OutboundPorts: []int{8080, 5432, 12345},
		},
		"proc-in-svc": &models.Process{
			BaseEntity: base("proc-in-svc", models.EntityTypeProcess), PID: 101, ServiceUnit: "web.service",
			ListeningPorts: []int{8080},
		},
		"proc-no-port": &models.Process{
			BaseEntity: base("proc-no-port", models.EntityTypeProcess), PID: 102,
		},
	}
	b := NewBuilder()
	got := relSet(b.buildHostServiceRelationships(entities))

	for _, key := range []string{
		"svc-web→host1→RUNS_ON",
		"svc-db→host1→RUNS_ON",
		"proc-standalone→host1→RUNS_ON",
		"svc-web→svc-db→CONNECTS_TO",         // service outbound to db service
		"proc-standalone→svc-web→CONNECTS_TO", // process outbound to web service
		"proc-standalone→svc-db→CONNECTS_TO",  // process outbound to db service
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing %q in %v", key, got)
		}
	}
	if _, ok := got["svc-web→svc-web→CONNECTS_TO"]; ok {
		t.Error("self-connection must be skipped")
	}
	if _, ok := got["proc-in-svc→host1→RUNS_ON"]; ok {
		t.Error("process belonging to a service should not be anchored to host")
	}
	if _, ok := got["proc-no-port→host1→RUNS_ON"]; ok {
		t.Error("process without listening ports should be skipped")
	}
	if r, ok := got["proc-standalone→svc-web→CONNECTS_TO"]; !ok || r.Properties["port"] != "8080" {
		t.Errorf("connect properties = %+v", r.Properties)
	}

	// No host entity: RUNS_ON edges are omitted but CONNECTS_TO still works.
	noHost := map[string]models.Entity{
		"svc-web": entities["svc-web"],
		"svc-db":  entities["svc-db"],
	}
	got = relSet(b.buildHostServiceRelationships(noHost))
	if len(got) != 1 {
		t.Errorf("without host expected only one CONNECTS_TO, got %v", got)
	}
}

func TestExtraKubernetesRelationshipRules(t *testing.T) {
	entities := map[string]models.Entity{
		"cluster":  &models.Cluster{BaseEntity: base("cluster", models.EntityTypeCluster)},
		"node1":    &models.Node{BaseEntity: base("node1", models.EntityTypeNode), Name: "node-1"},
		"ns-prod":  &models.Namespace{BaseEntity: base("ns-prod", models.EntityTypeNamespace), Name: "prod"},
		"dep1": &models.Deployment{BaseEntity: base("dep1", models.EntityTypeDeployment), Name: "api", Namespace: "prod"},
		"sts1": &models.StatefulSet{BaseEntity: base("sts1", models.EntityTypeStatefulSet), Name: "db", Namespace: "prod"},
		"ds1":  &models.DaemonSet{BaseEntity: base("ds1", models.EntityTypeDaemonSet), Name: "agent", Namespace: "prod"},
		"cron1": &models.CronJob{BaseEntity: base("cron1", models.EntityTypeCronJob), Name: "nightly", Namespace: "prod"},
		"job1": &models.Job{BaseEntity: base("job1", models.EntityTypeJob), Name: "nightly-1", Namespace: "prod",
			OwnerKind: "CronJob", OwnerName: "nightly"},
		"svc1": &models.K8sService{BaseEntity: base("svc1", models.EntityTypeK8sService), Name: "web", Namespace: "prod",
			Selector: map[string]string{"app": "web"}},
		"ing1": &models.Ingress{BaseEntity: base("ing1", models.EntityTypeIngress), Name: "ing", Namespace: "prod",
			Rules: []models.IngressRule{{Host: "example.com", Paths: []models.IngressPath{{Path: "/", ServiceName: "web"}, {Path: "/x", ServiceName: "missing"}}}}},
		"cm1":  &models.ConfigMap{BaseEntity: base("cm1", models.EntityTypeConfigMap), Name: "cfg", Namespace: "prod"},
		"sec1": &models.Secret{BaseEntity: base("sec1", models.EntityTypeSecret), Name: "secret", Namespace: "prod"},
		"pvc1": &models.PersistentVolumeClaim{BaseEntity: base("pvc1", models.EntityTypePVC), Name: "claim", Namespace: "prod", VolumeName: "pv-1"},
		"pv1":  &models.PersistentVolume{BaseEntity: base("pv1", models.EntityTypePV), Name: "pv-1", StorageClass: "standard"},
		"sc1":  &models.StorageClass{BaseEntity: base("sc1", models.EntityTypeStorageClass), Name: "standard"},
		"img1": &models.Image{BaseEntity: base("img1", models.EntityTypeImage), Repository: "nginx", Tag: "1.2"},
		"img2": &models.Image{BaseEntity: base("img2", models.EntityTypeImage), Repository: "docker.io/bitnami/redis", Tag: "7"},
		"pod1": &models.Pod{
			BaseEntity: baseWithLabels("pod1", "app=web"), Name: "web-1", Namespace: "prod",
			NodeName: "node-1", OwnerKind: "ReplicaSet", OwnerName: "api-abc123",
			Status: "Running", Phase: "Running",
			Containers: []models.PodContainer{{Name: "c", Image: "nginx:1.2"}},
			VolumeRefs: models.PodVolumeRefs{ConfigMaps: []string{"cfg"}, Secrets: []string{"secret"}, PVCs: []string{"claim"}},
		},
		"pod2": &models.Pod{
			BaseEntity: baseWithLabels("pod2", "app=web"), Name: "web-2", Namespace: "dev",
			OwnerKind: "Deployment", OwnerName: "api",
			Containers: []models.PodContainer{{Name: "r", Image: "docker.io/bitnami/redis:7"}},
		},
		"pod3": &models.Pod{
			BaseEntity: baseWithLabels("pod3", "app=web"), Name: "web-3", Namespace: "prod",
			OwnerKind: "Deployment", OwnerName: "api",
		},
		"event1": &models.Event{BaseEntity: base("event1", models.EntityTypeEvent),
			ObjectKind: "Pod", ObjectName: "web-1", ObjectNamespace: "prod", Reason: "BackOff"},
	}
	// Event targets are resolved by the canonical "<kind>/<ns>/<name>" entity ID.
	entities["pod/prod/web-1"] = entities["pod1"]
	// Ensure labels are set for selector matching (baseWithLabels already sets them).
	pod1 := entities["pod1"].(*models.Pod)
	pod1.Labels["app"] = "web"
	pod1.Labels["pod-template-hash"] = "abc123"
	entities["pod2"].(*models.Pod).Labels["app"] = "web"

	b := NewBuilder()
	got := relSet(b.buildKubernetesRelationships(entities))

	for _, key := range []string{
		"pod1→node1→RUNS_ON",
		"dep1→pod1→OWNS",              // ReplicaSet → Deployment fallback
		"dep1→pod3→OWNS",              // direct Deployment owner
		"pod1→cm1→REFERENCES",
		"pod1→sec1→REFERENCES",
		"pod1→pvc1→MOUNTS",
		"pod1→img1→USES",              // exact image match
		"pod2→img2→USES",              // normalized image match
		"svc1→pod1→TARGETS",           // label selector, same namespace
		"ing1→svc1→ROUTES_TO",
		"pvc1→pv1→BINDS_TO",
		"sc1→pv1→PROVISIONS",
		"cluster→node1→CONTAINS",
		"cron1→job1→OWNS",
		"ns-prod→dep1→CONTAINS",
		"ns-prod→sts1→CONTAINS",
		"ns-prod→ds1→CONTAINS",
		"ns-prod→cron1→CONTAINS",
		"ns-prod→job1→CONTAINS",
		"ns-prod→svc1→CONTAINS",
		"ns-prod→ing1→CONTAINS",
		"ns-prod→pvc1→CONTAINS",
		"event1→pod/prod/web-1→RELATES_TO",
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing %q", key)
		}
	}
	if r, ok := got["dep1→pod1→OWNS"]; !ok || r.Properties["owner_kind"] != "Deployment" {
		t.Errorf("fallback owner properties = %+v", r.Properties)
	}
	if r, ok := got["ing1→svc1→ROUTES_TO"]; !ok || r.Properties["host"] != "example.com" || r.Properties["path"] != "/" {
		t.Errorf("ingress properties = %+v", r.Properties)
	}
	if r, ok := got["event1→pod/prod/web-1→RELATES_TO"]; !ok || r.Properties["reason"] != "BackOff" {
		t.Errorf("event properties = %+v", r.Properties)
	}
	if _, ok := got["svc1→pod2→TARGETS"]; ok {
		t.Error("service selector must not match pods in another namespace")
	}
	if _, ok := got["ns-prod→pod1→CONTAINS"]; ok {
		t.Error("pods must not get namespace CONTAINS edges")
	}

	// ReplicaSet fallback requires the pod-template-hash label to be a suffix of OwnerName.
	entities["pod1"].(*models.Pod).Labels = map[string]string{"app": "web"}
	got = relSet(b.buildKubernetesRelationships(entities))
	if _, ok := got["dep1→pod1→OWNS"]; ok {
		t.Error("without pod-template-hash label ReplicaSet fallback should not fire")
	}
}

func TestExtraExportRelationshipGraph(t *testing.T) {
	entities := map[string]models.Entity{
		"a": &models.Host{BaseEntity: base("a", models.EntityTypeHost)},
		"b": &models.Host{BaseEntity: base("b", models.EntityTypeHost)},
	}
	relations := []models.Relation{{SourceID: "a", TargetID: "b", Type: models.RelationRunsOn}}
	g := ExportRelationshipGraph(entities, relations)
	if len(g.Nodes) != 2 || len(g.Edges) != 1 || g.Edges[0].Source != "a" || g.Edges[0].Target != "b" {
		t.Errorf("ExportRelationshipGraph = %+v", g)
	}
}
