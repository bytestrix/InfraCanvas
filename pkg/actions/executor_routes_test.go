package actions

import (
	"context"
	"os"
	"strconv"
	"testing"
)

func TestValidateActionRoutesAndAvailability(t *testing.T) {
	executor := &ActionExecutor{
		hostExecutor:       NewHostExecutor(),
		dockerExecutor:     &DockerExecutor{},
		kubernetesExecutor: &KubernetesExecutor{},
		lxdExecutor:        &LXDExecutor{},
	}
	tests := []struct {
		name    string
		action  *Action
		wantErr bool
	}{
		{name: "nil", action: nil, wantErr: true},
		{name: "missing type", action: &Action{Target: ActionTarget{Layer: "host", EntityID: "h"}}, wantErr: true},
		{name: "missing layer", action: &Action{Type: ActionHostDiskUsage, Target: ActionTarget{EntityID: "host"}}, wantErr: true},
		{name: "missing entity", action: &Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "host"}}, wantErr: true},
		{name: "host read-only", action: &Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "host", EntityID: "host"}}},
		{name: "host kill current process rejected", action: &Action{Type: ActionKillProcess, Target: ActionTarget{Layer: "host", EntityID: strconv.Itoa(os.Getpid())}}, wantErr: true},
		{name: "host kill init rejected", action: &Action{Type: ActionKillProcess, Target: ActionTarget{Layer: "host", EntityID: "1"}}, wantErr: true},
		{name: "host malformed pid rejected", action: &Action{Type: ActionKillProcess, Target: ActionTarget{Layer: "host", EntityID: "abc"}}, wantErr: true},
		{name: "docker", action: &Action{Type: ActionRestartContainer, Target: ActionTarget{Layer: "docker", EntityID: "container-id"}}},
		{name: "kubernetes", action: &Action{Type: ActionK8sDeletePod, Target: ActionTarget{Layer: "kubernetes", EntityID: "pod", Namespace: "prod"}}},
		{name: "lxd", action: &Action{Type: ActionStopContainer, Target: ActionTarget{Layer: "lxd", EntityID: "instance"}}},
		{name: "unknown layer", action: &Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "unknown", EntityID: "x"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := executor.ValidateAction(tt.action)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateAction() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}

	withoutExecutors := &ActionExecutor{}
	for _, layer := range []string{"host", "docker", "kubernetes", "lxd"} {
		t.Run("unavailable "+layer, func(t *testing.T) {
			err := withoutExecutors.ValidateAction(&Action{Type: "test", Target: ActionTarget{Layer: layer, EntityID: "id"}})
			if err == nil {
				t.Fatalf("expected %s executor availability error", layer)
			}
		})
	}
}

func TestExecuteActionReturnsValidationFailure(t *testing.T) {
	executor := &ActionExecutor{hostExecutor: NewHostExecutor()}
	result, err := executor.ExecuteAction(context.Background(), &Action{
		Type: ActionType("unsupported"), Target: ActionTarget{Layer: "host", EntityID: "target"},
	})
	if err == nil || result == nil {
		t.Fatalf("expected validation error and result, got result=%#v err=%v", result, err)
	}
	if result.Success || result.Message != "Action validation failed" || result.Error == "" || result.EndTime.Before(result.StartTime) {
		t.Errorf("unexpected validation result: %#v", result)
	}

	_, err = executor.ExecuteAction(context.Background(), &Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "unknown", EntityID: "target"}})
	if err == nil {
		t.Fatal("expected unknown layer to be rejected")
	}
}

func TestRequiresConfirmationAlwaysRequiresExplicitApproval(t *testing.T) {
	e := &ActionExecutor{}
	if !e.RequiresConfirmation(nil) {
		t.Fatal("even a nil or unknown action must not bypass confirmation policy")
	}
	if !e.RequiresConfirmation(&Action{Type: ActionHostDiskUsage}) {
		t.Fatal("actions should require explicit confirmation")
	}
}
