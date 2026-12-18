package agent

import (
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func testEntity(id string, kind models.EntityType, health models.HealthStatus) models.Entity {
	return &models.BaseEntity{ID: id, Type: kind, Health: health}
}

func TestStrategyManagerDelta(t *testing.T) {
	sm := NewStrategyManager(DefaultConfig(), nil)
	initial := &models.InfraSnapshot{Entities: map[string]models.Entity{
		"same":    testEntity("same", models.EntityTypePod, models.HealthHealthy),
		"removed": testEntity("removed", models.EntityTypeService, models.HealthHealthy),
	}}
	if delta := sm.CalculateDelta(nil, initial); len(delta.Added) != 2 || len(delta.Modified) != 0 || len(delta.Removed) != 0 {
		t.Fatalf("nil previous snapshot should treat every current entity as added: %#v", delta)
	}

	current := &models.InfraSnapshot{Entities: map[string]models.Entity{
		"same": testEntity("same", models.EntityTypePod, models.HealthDegraded),
		"new":  testEntity("new", models.EntityTypeDeployment, models.HealthHealthy),
	}}
	delta := sm.CalculateDelta(initial, current)
	if len(delta.Added) != 1 || delta.Added["new"] == nil {
		t.Errorf("expected only new entity in Added, got %#v", delta.Added)
	}
	if len(delta.Modified) != 1 || delta.Modified["same"] == nil {
		t.Errorf("health change should be reported as modified, got %#v", delta.Modified)
	}
	if len(delta.Removed) != 1 || delta.Removed[0] != "removed" {
		t.Errorf("expected removed entity id, got %#v", delta.Removed)
	}
}

func TestStrategyManagerSnapshotsAndCache(t *testing.T) {
	sm := NewStrategyManager(DefaultConfig(), nil)
	base := &models.InfraSnapshot{
		Timestamp: time.Unix(1, 0), HostID: "host-a",
		Entities: map[string]models.Entity{
			"keep":    testEntity("keep", models.EntityTypeHost, models.HealthHealthy),
			"replace": testEntity("replace", models.EntityTypePod, models.HealthHealthy),
		},
		Relations: []models.Relation{{SourceID: "host-a", TargetID: "keep"}},
	}
	partial := &models.InfraSnapshot{
		Timestamp: time.Unix(2, 0), HostID: "ignored-host",
		Entities: map[string]models.Entity{
			"replace": testEntity("replace", models.EntityTypePod, models.HealthDegraded),
			"added":   testEntity("added", models.EntityTypePod, models.HealthHealthy),
		},
		Metadata: models.SnapshotMetadata{Scope: []string{"kubernetes"}},
	}

	if got := sm.MergeSnapshots(nil, partial); got != partial {
		t.Fatal("nil base should return the partial snapshot unchanged")
	}
	merged := sm.MergeSnapshots(base, partial)
	if merged.HostID != "host-a" || !merged.Timestamp.Equal(partial.Timestamp) || len(merged.Entities) != 3 {
		t.Fatalf("merged snapshot metadata/entities incorrect: %#v", merged)
	}
	if merged.Entities["replace"].GetHealth() != models.HealthDegraded || merged.Entities["keep"] == nil || merged.Entities["added"] == nil {
		t.Fatalf("partial entities should replace/add while base entities remain: %#v", merged.Entities)
	}
	if len(merged.Relations) != 1 || len(merged.Metadata.Scope) != 1 || merged.Metadata.Scope[0] != "kubernetes" {
		t.Fatalf("expected base relations and partial metadata: %#v", merged)
	}

	sm.UpdateLastSnapshot(base)
	if sm.GetLastSnapshot() != base {
		t.Fatal("last snapshot was not retained")
	}
	sm.CacheStatic("machine", "host-a")
	if got, ok := sm.GetCachedStatic("machine"); !ok || got != "host-a" {
		t.Fatalf("cached value = (%v, %v), want (host-a, true)", got, ok)
	}
	if got, ok := sm.GetCachedStatic("missing"); ok || got != nil {
		t.Fatalf("missing cache key = (%v, %v), want (nil, false)", got, ok)
	}
}
