package models

import (
	"testing"
	"time"
)

func TestBaseEntityAccessors(t *testing.T) {
	now := time.Unix(123, 0)
	entity := &BaseEntity{
		ID: "pod-a", Type: EntityTypePod, Health: HealthDegraded, Timestamp: now,
		Labels: map[string]string{"app": "api"}, Annotations: map[string]string{"owner": "team-a"},
	}
	if entity.GetID() != "pod-a" || entity.GetType() != EntityTypePod || entity.GetHealth() != HealthDegraded || !entity.GetTimestamp().Equal(now) {
		t.Fatalf("identity/health/timestamp accessors mismatch: %#v", entity)
	}
	if entity.GetLabels()["app"] != "api" || entity.GetAnnotations()["owner"] != "team-a" {
		t.Fatalf("metadata accessors mismatch: labels=%v annotations=%v", entity.GetLabels(), entity.GetAnnotations())
	}
}
