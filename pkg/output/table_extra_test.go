package output

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()
	return buf.String()
}

func base(id string, kind models.EntityType, health models.HealthStatus) models.BaseEntity {
	return models.BaseEntity{ID: id, Type: kind, Health: health, Timestamp: time.Unix(100, 0)}
}

func TestTableFormatterAllEntityTypes(t *testing.T) {
	now := time.Now()
	entities := map[string]models.Entity{
		"host":       &models.Host{BaseEntity: base("host", models.EntityTypeHost, models.HealthHealthy), Hostname: "node-a", OS: "Linux", OSVersion: "1", CPUUsagePercent: 12.5, MemoryUsagePercent: 30, Filesystems: []models.Filesystem{{MountPoint: "/", UsagePercent: 30}}},
		"process":    &models.Process{BaseEntity: base("process", models.EntityTypeProcess, models.HealthDegraded), PID: 42, Name: "nginx", User: "www", CPUPercent: 1.5, MemoryPercent: 2.5, ProcessType: "daemon"},
		"service":    &models.Service{BaseEntity: base("service", models.EntityTypeService, models.HealthUnhealthy), Name: "nginx.service", Status: "active", Enabled: true, IsCritical: true},
		"container":  &models.Container{BaseEntity: base("container", models.EntityTypeContainer, models.HealthHealthy), Name: "web", Image: "nginx", State: "running", CPUPercent: 2, MemoryUsage: 1024 * 1024},
		"image":      &models.Image{BaseEntity: base("image", models.EntityTypeImage, models.HealthHealthy), Repository: "library/nginx", Tag: "1.21", Size: 2 * 1024 * 1024, Created: now.Add(-48 * time.Hour)},
		"pod":        &models.Pod{BaseEntity: base("pod", models.EntityTypePod, models.HealthHealthy), Name: "api", Namespace: "prod", Phase: "Running", NodeName: "node-a", Containers: []models.PodContainer{{Name: "api", RestartCount: 3}}},
		"deployment": &models.Deployment{BaseEntity: base("deployment", models.EntityTypeDeployment, models.HealthHealthy), Name: "api", Namespace: "prod", ReadyReplicas: 2, Replicas: 3, UpdatedReplicas: 3, AvailableReplicas: 2},
		"node":       &models.Node{BaseEntity: base("node", models.EntityTypeNode, models.HealthHealthy), Name: "node-a", Status: "Ready", Roles: []string{"worker"}, KubernetesVersion: "v1.30"},
		"k8sservice": &models.K8sService{BaseEntity: base("k8sservice", models.EntityTypeK8sService, models.HealthHealthy), Name: "api", Namespace: "prod", ServiceType: "ClusterIP", ClusterIP: "10.0.0.1", HasEndpoints: true},
		"volume":     &models.Volume{BaseEntity: base("volume", models.EntityTypeVolume, models.HealthUnknown), Name: "data", Driver: "local", MountPoint: "/data"},
	}
	snapshot := &models.InfraSnapshot{
		Timestamp: now,
		HostID:    "host",
		Entities:  entities,
		Relations: []models.Relation{
			{SourceID: "container", TargetID: "host", Type: models.RelationRunsOn},
			{SourceID: "pod", TargetID: "node", Type: models.RelationRunsOn},
			{SourceID: "image", TargetID: "container", Type: models.RelationUses},
		},
		Metadata: models.SnapshotMetadata{
			CollectionDuration: time.Second,
			Scope:              []string{"host", "docker"},
			Errors:             []models.CollectionError{{Layer: "docker", Message: "not available"}},
		},
	}
	f := &TableFormatter{}
	got, err := f.Format(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	out := string(got)
	for _, section := range []string{
		"=== HOST (1) ===", "=== PROCESS (1) ===", "=== SERVICE (1) ===",
		"=== CONTAINER (1) ===", "=== IMAGE (1) ===", "=== DEPLOYMENT (1) ===",
		"=== NODE (1) ===", "=== POD (1) ===", "=== K8S_SERVICE (1) ===",
		"=== VOLUME (1) ===", "=== RELATIONSHIPS (3) ===", "=== ERRORS (1) ===",
	} {
		if !strings.Contains(out, section) {
			t.Errorf("table output missing %q", section)
		}
	}
	for _, value := range []string{"node-a", "nginx", "nginx.service", "web", "library/nginx", "api", "volume", "10.0.0.1"} {
		if !strings.Contains(out, value) {
			t.Errorf("table output missing value %q", value)
		}
	}
	if f.MaxColumnWidth != 50 {
		t.Errorf("default MaxColumnWidth = %d, want 50", f.MaxColumnWidth)
	}
}

func TestTableFormatterSkipsWrongConcreteTypes(t *testing.T) {
	// Entities whose Type says one thing but whose concrete Go type is another
	// exercise the type-assertion guard in every typed renderer.
	entities := map[string]models.Entity{
		"host":       &models.BaseEntity{ID: "host", Type: models.EntityTypeHost},
		"process":    &models.BaseEntity{ID: "process", Type: models.EntityTypeProcess},
		"service":    &models.BaseEntity{ID: "service", Type: models.EntityTypeService},
		"container":  &models.BaseEntity{ID: "container", Type: models.EntityTypeContainer},
		"image":      &models.BaseEntity{ID: "image", Type: models.EntityTypeImage},
		"pod":        &models.BaseEntity{ID: "pod", Type: models.EntityTypePod},
		"deployment": &models.BaseEntity{ID: "deployment", Type: models.EntityTypeDeployment},
		"node":       &models.BaseEntity{ID: "node", Type: models.EntityTypeNode},
		"k8sservice": &models.BaseEntity{ID: "k8sservice", Type: models.EntityTypeK8sService},
	}
	snapshot := &models.InfraSnapshot{Timestamp: time.Now(), Entities: entities}
	out, err := (&TableFormatter{}).Format(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "No data") {
		t.Errorf("wrong concrete types should yield empty tables: %q", out)
	}
}

func TestTableFormatterHelperBranches(t *testing.T) {
	f := &TableFormatter{}

	if got := f.truncate("abcdef", 3); got != "abc" {
		t.Errorf("truncate small max = %q", got)
	}
	if got := f.truncate("ab", 3); got != "ab" {
		t.Errorf("truncate short string = %q", got)
	}
	if got := f.renderTable([]string{"A"}, nil); got != "No data\n" {
		t.Errorf("empty table = %q", got)
	}

	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{"service active", f.colorizeStatus("active"), "\033[32mactive\033[0m"},
		{"service inactive", f.colorizeStatus("inactive"), "\033[33minactive\033[0m"},
		{"service failed", f.colorizeStatus("failed"), "\033[31mfailed\033[0m"},
		{"service other", f.colorizeStatus("unknown"), "unknown"},
		{"container running", f.colorizeContainerState("running"), "\033[32mrunning\033[0m"},
		{"container exited", f.colorizeContainerState("exited"), "\033[31mexited\033[0m"},
		{"container dead", f.colorizeContainerState("dead"), "\033[31mdead\033[0m"},
		{"container paused", f.colorizeContainerState("paused"), "\033[33mpaused\033[0m"},
		{"container other", f.colorizeContainerState("creating"), "creating"},
		{"pod Running", f.colorizePodPhase("Running"), "\033[32mRunning\033[0m"},
		{"pod Succeeded", f.colorizePodPhase("Succeeded"), "\033[32mSucceeded\033[0m"},
		{"pod Failed", f.colorizePodPhase("Failed"), "\033[31mFailed\033[0m"},
		{"pod Pending", f.colorizePodPhase("Pending"), "\033[33mPending\033[0m"},
		{"pod Unknown", f.colorizePodPhase("Unknown"), "\033[33mUnknown\033[0m"},
		{"pod other", f.colorizePodPhase("Terminating"), "Terminating"},
		{"node Ready", f.colorizeNodeStatus("Ready"), "\033[32mReady\033[0m"},
		{"node NotReady", f.colorizeNodeStatus("NotReady"), "\033[31mNotReady\033[0m"},
		{"health unknown", f.colorizeHealth(models.HealthUnknown), "unknown"},
		{"bool true", f.boolToString(true), "Yes"},
		{"bool false", f.boolToString(false), "No"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	for _, tc := range []struct {
		when time.Time
		want string
	}{
		{time.Now(), "0s ago"},
		{time.Now().Add(-5 * time.Minute), "5m ago"},
		{time.Now().Add(-2 * time.Hour), "2h ago"},
		{time.Now().Add(-48 * time.Hour), "2d ago"},
	} {
		if got := f.formatTime(tc.when); got != tc.want {
			t.Errorf("formatTime(%v) = %q, want %q", tc.when, got, tc.want)
		}
	}
}

func TestNewFormatterRemainingBranches(t *testing.T) {
	for _, tc := range []struct {
		format FormatType
		want   string
	}{
		{FormatGraph, "*output.GraphFormatter"},
		{FormatType("bogus"), "*output.JSONFormatter"},
	} {
		got := fmt.Sprintf("%T", NewFormatter(tc.format))
		if got != tc.want {
			t.Errorf("NewFormatter(%q) = %s, want %s", tc.format, got, tc.want)
		}
	}
}

func TestExampleHelpersRunSuccessfully(t *testing.T) {
	snapshot := createTestSnapshot()

	for _, format := range []string{"json", "yaml", "table", "unsupported"} {
		out := captureStdout(t, func() {
			if err := ExampleDiscoverCommand(snapshot, format); err != nil {
				t.Errorf("ExampleDiscoverCommand(%s): %v", format, err)
			}
		})
		if strings.TrimSpace(out) == "" {
			t.Errorf("ExampleDiscoverCommand(%s) printed nothing", format)
		}
	}

	captureStdout(t, func() {
		if err := ExampleLongRunningOperation(); err != nil {
			t.Errorf("ExampleLongRunningOperation: %v", err)
		}
	})

	captureStdout(t, ExampleQuickFeedback)
	entities := make([]models.Entity, 0, len(snapshot.Entities))
	for _, entity := range snapshot.Entities {
		entities = append(entities, entity)
	}
	captureStdout(t, func() { ExampleFormatEntityType(entities, models.EntityTypeHost) })
	captureStdout(t, func() { ExampleErrorHandling(snapshot) })

	failing := createTestSnapshot()
	failing.Metadata.Errors = []models.CollectionError{{Layer: "docker", Message: "socket missing"}}
	failing.Metadata.PermissionIssues = []string{"no access to /var/run/docker.sock"}
	captureStdout(t, func() { ExampleErrorHandling(failing) })

	out := captureStdout(t, func() {
		if err := ExampleStreamingOutput(snapshot); err != nil {
			t.Errorf("ExampleStreamingOutput: %v", err)
		}
	})
	if strings.TrimSpace(out) == "" {
		t.Error("ExampleStreamingOutput printed nothing")
	}

	out = captureStdout(t, func() {
		if err := ExampleCustomTableFormatting(snapshot); err != nil {
			t.Errorf("ExampleCustomTableFormatting: %v", err)
		}
	})
	if !strings.Contains(out, "Infrastructure Snapshot") {
		t.Errorf("ExampleCustomTableFormatting output = %q", out)
	}
}
