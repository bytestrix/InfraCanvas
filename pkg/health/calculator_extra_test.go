package health

import (
	"strings"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

type unknownEntity struct{ models.BaseEntity }

func hasReason(reasons []string, substr string) bool {
	for _, r := range reasons {
		if strings.Contains(r, substr) {
			return true
		}
	}
	return false
}

func TestExtraCalculateHealthDefaultAndAllTypes(t *testing.T) {
	calc := NewCalculator()
	if got := calc.CalculateHealth(&unknownEntity{}); got != models.HealthUnknown {
		t.Errorf("unknown entity health = %q, want unknown", got)
	}
	if got := calc.CalculateHealth(nil); got != models.HealthUnknown {
		t.Errorf("nil entity health = %q, want unknown", got)
	}

	tests := []struct {
		name   string
		entity models.Entity
		want   models.HealthStatus
	}{
		{"host degraded", &models.Host{CPUUsagePercent: 95}, models.HealthDegraded},
		{"container running", &models.Container{State: "running"}, models.HealthHealthy},
		{"container unhealthy status", &models.Container{State: "running", Status: "Unhealthy: probe failed"}, models.HealthUnhealthy},
		{"container exited", &models.Container{State: "exited"}, models.HealthUnhealthy},
		{"container dead", &models.Container{State: "DEAD"}, models.HealthUnhealthy},
		{"container paused", &models.Container{State: "paused"}, models.HealthDegraded},
		{"container other", &models.Container{State: "created"}, models.HealthUnknown},
		{"deployment zero available", &models.Deployment{Replicas: 2}, models.HealthUnhealthy},
		{"deployment partial", &models.Deployment{Replicas: 3, AvailableReplicas: 1}, models.HealthDegraded},
		{"deployment full", &models.Deployment{Replicas: 2, AvailableReplicas: 2}, models.HealthHealthy},
		{"statefulset none ready", &models.StatefulSet{Replicas: 3}, models.HealthUnhealthy},
		{"statefulset partial", &models.StatefulSet{Replicas: 3, ReadyReplicas: 2}, models.HealthDegraded},
		{"statefulset full", &models.StatefulSet{Replicas: 1, ReadyReplicas: 1}, models.HealthHealthy},
		{"daemonset none ready", &models.DaemonSet{DesiredNumberScheduled: 3}, models.HealthUnhealthy},
		{"daemonset partial", &models.DaemonSet{DesiredNumberScheduled: 3, NumberReady: 1}, models.HealthDegraded},
		{"daemonset full", &models.DaemonSet{DesiredNumberScheduled: 2, NumberReady: 2}, models.HealthHealthy},
		{"pod failed", &models.Pod{Phase: "Failed"}, models.HealthUnhealthy},
		{"pod unknown phase", &models.Pod{Phase: "Unknown"}, models.HealthUnhealthy},
		{"pod crashloop status", &models.Pod{Phase: "Running", Status: "CrashLoopBackOff"}, models.HealthUnhealthy},
		{"pod crashloop condition", &models.Pod{Phase: "Running", Conditions: []models.PodCondition{{Reason: "CrashLoopBackOff"}}}, models.HealthUnhealthy},
		{"pod running ready", &models.Pod{Phase: "Running", Containers: []models.PodContainer{{Ready: true}}}, models.HealthHealthy},
		{"pod running no containers", &models.Pod{Phase: "Running"}, models.HealthDegraded},
		{"pod pending", &models.Pod{Phase: "Pending"}, models.HealthDegraded},
		{"pod succeeded", &models.Pod{Phase: "Succeeded"}, models.HealthHealthy},
		{"pod other", &models.Pod{Phase: "Terminating"}, models.HealthUnknown},
		{"node not ready", &models.Node{Status: "NotReady"}, models.HealthUnhealthy},
		{"node ready", &models.Node{Status: "Ready"}, models.HealthHealthy},
		{"node other", &models.Node{Status: "Unknown"}, models.HealthUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calc.CalculateHealth(tt.entity); got != tt.want {
				t.Errorf("CalculateHealth() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtraGetHealthReasonsAllBranches(t *testing.T) {
	calc := NewCalculator()

	tests := []struct {
		name    string
		entity  models.Entity
		want    []string
		wantAll bool // when true, result must be exactly ["All checks passed"]
	}{
		{
			name: "host cpu memory and multiple disks",
			entity: &models.Host{
				CPUUsagePercent: 91, MemoryUsagePercent: 92,
				Filesystems: []models.Filesystem{
					{MountPoint: "/", UsagePercent: 86},
					{MountPoint: "/data", UsagePercent: 90},
					{MountPoint: "/tmp", UsagePercent: 40},
				},
			},
			want: []string{"CPU usage is high: 91.0%", "Memory usage is high: 92.0%", "Disk usage is high on /: 86.0%", "Disk usage is high on /data: 90.0%"},
		},
		{
			name:   "container exited",
			entity: &models.Container{State: "exited"},
			want:   []string{"Container has exited"},
		},
		{
			name:   "container dead",
			entity: &models.Container{State: "dead"},
			want:   []string{"Container is dead"},
		},
		{
			name:   "container unhealthy healthcheck",
			entity: &models.Container{State: "running", Status: "UNHEALTHY"},
			want:   []string{"Health check failed"},
		},
		{
			name:   "container healthy",
			entity: &models.Container{State: "running", Status: "Up 2 minutes"},
			wantAll: true,
		},
		{
			name:   "deployment none available",
			entity: &models.Deployment{Replicas: 3},
			want:   []string{"No replicas are available"},
		},
		{
			name:   "deployment partial",
			entity: &models.Deployment{Replicas: 3, AvailableReplicas: 1},
			want:   []string{"Only 1 of 3 replicas are available"},
		},
		{
			name:   "deployment zero desired is fine",
			entity: &models.Deployment{Replicas: 0},
			wantAll: true,
		},
		{
			name:   "statefulset none ready",
			entity: &models.StatefulSet{Replicas: 2},
			want:   []string{"No replicas are ready"},
		},
		{
			name:   "statefulset partial",
			entity: &models.StatefulSet{Replicas: 4, ReadyReplicas: 3},
			want:   []string{"Only 3 of 4 replicas are ready"},
		},
		{
			name:   "daemonset none ready",
			entity: &models.DaemonSet{DesiredNumberScheduled: 4},
			want:   []string{"No pods are ready"},
		},
		{
			name:   "daemonset partial",
			entity: &models.DaemonSet{DesiredNumberScheduled: 5, NumberReady: 2},
			want:   []string{"Only 2 of 5 pods are ready"},
		},
		{
			name:   "pod failed",
			entity: &models.Pod{Phase: "Failed"},
			want:   []string{"Pod has failed"},
		},
		{
			name:   "pod unknown",
			entity: &models.Pod{Phase: "Unknown"},
			want:   []string{"Pod status is unknown"},
		},
		{
			name:   "pod crashloop from status",
			entity: &models.Pod{Phase: "Running", Status: "CrashLoopBackOff"},
			want:   []string{"Pod is in CrashLoopBackOff"},
		},
		{
			name: "pod some containers not ready",
			entity: &models.Pod{Phase: "Running", Containers: []models.PodContainer{
				{Name: "a", Ready: true}, {Name: "b", Ready: false}, {Name: "c", Ready: false},
			}},
			want: []string{"2 of 3 containers are not ready"},
		},
		{
			name:   "pod pending",
			entity: &models.Pod{Phase: "Pending"},
			want:   []string{"Pod is pending"},
		},
		{
			name:   "pod succeeded",
			entity: &models.Pod{Phase: "Succeeded"},
			wantAll: true,
		},
		{
			name:   "node not ready no conditions",
			entity: &models.Node{Status: "NotReady"},
			want:   []string{"Node is not ready"},
		},
		{
			name: "node not ready with reason and false ready condition",
			entity: &models.Node{Status: "NotReady", Conditions: []models.NodeCondition{
				{Type: "Ready", Status: "False", Reason: "KubeletStopped"},
				{Type: "MemoryPressure", Status: "True", Reason: "ignored"},
			}},
			want: []string{"Node is not ready", "Node not ready: KubeletStopped"},
		},
		{
			name: "false ready condition with no reason adds nothing",
			entity: &models.Node{Status: "Ready", Conditions: []models.NodeCondition{
				{Type: "Ready", Status: "False"},
			}},
			wantAll: true,
		},
		{
			name:    "unknown entity type",
			entity:  &unknownEntity{},
			wantAll: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calc.GetHealthReasons(tt.entity)
			if tt.wantAll {
				if len(got) != 1 || got[0] != "All checks passed" {
					t.Fatalf("reasons = %v, want [All checks passed]", got)
				}
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("reasons = %v, want exactly %v", got, tt.want)
			}
			for _, w := range tt.want {
				if !hasReason(got, w) {
					t.Errorf("reasons %v missing %q", got, w)
				}
			}
		})
	}
}

func TestExtraAggregateHealthEdgeCases(t *testing.T) {
	calc := NewCalculator()
	if got := calc.CalculateAggregateHealth(nil); got != models.HealthUnknown {
		t.Errorf("nil entities = %q, want unknown", got)
	}
	if got := calc.CalculateAggregateHealth([]models.Entity{}); got != models.HealthUnknown {
		t.Errorf("empty entities = %q, want unknown", got)
	}

	unhealthy := &models.Pod{Phase: "Failed"}
	degraded := &models.Pod{Phase: "Pending"}
	healthy := &models.Pod{Phase: "Succeeded"}
	unknown := &unknownEntity{}

	tests := []struct {
		name     string
		entities []models.Entity
		want     models.HealthStatus
	}{
		{"unhealthy dominates", []models.Entity{healthy, degraded, unhealthy}, models.HealthUnhealthy},
		{"degraded dominates healthy", []models.Entity{healthy, degraded}, models.HealthDegraded},
		{"all healthy", []models.Entity{healthy, healthy}, models.HealthHealthy},
		{"unknown mixed in", []models.Entity{healthy, unknown}, models.HealthUnknown},
		{"unknown without healthy", []models.Entity{unknown}, models.HealthUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calc.CalculateAggregateHealth(tt.entities); got != tt.want {
				t.Errorf("aggregate = %q, want %q", got, tt.want)
			}
		})
	}
}
