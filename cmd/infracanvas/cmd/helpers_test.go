package cmd

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestScopeAndEnvironmentHelpers(t *testing.T) {
	if got := splitComma("host, docker,,kubernetes,"); strings.Join(got, "|") != "host| docker|kubernetes" {
		t.Fatalf("splitComma() = %#v", got)
	}
	if got := splitOn("one::three", ':'); strings.Join(got, "|") != "one||three" {
		t.Fatalf("splitOn() = %#v", got)
	}
	if !containsStr([]string{"host", "docker"}, "docker") || containsStr(nil, "docker") {
		t.Fatal("containsStr should report exact membership")
	}

	t.Setenv("IC_TEST_BOOL", "true")
	if got, ok := parseBoolEnv("IC_TEST_BOOL"); !ok || !got {
		t.Fatalf("parse true = (%v,%v)", got, ok)
	}
	t.Setenv("IC_TEST_BOOL", "0")
	if got, ok := parseBoolEnv("IC_TEST_BOOL"); !ok || got {
		t.Fatalf("parse false = (%v,%v)", got, ok)
	}
	t.Setenv("IC_TEST_BOOL", "sometimes")
	if _, ok := parseBoolEnv("IC_TEST_BOOL"); ok {
		t.Fatal("invalid boolean should be treated as unset")
	}
	t.Setenv("IC_TEST_BOOL", "")
	if _, ok := parseBoolEnv("IC_TEST_BOOL"); ok {
		t.Fatal("empty boolean should be treated as unset")
	}
}

func TestGetHelpersApplyTypeNamespaceStatusAndLabels(t *testing.T) {
	oldNS, oldStatus, oldLabels := getNamespace, getStatus, getLabels
	t.Cleanup(func() { getNamespace, getStatus, getLabels = oldNS, oldStatus, oldLabels })

	pod := &models.Pod{BaseEntity: models.BaseEntity{ID: "p1", Type: models.EntityTypePod, Labels: map[string]string{"namespace": "prod", "app": "api"}}, Name: "api", Namespace: "prod", Phase: "Running"}
	wrongStatus := &models.Pod{BaseEntity: models.BaseEntity{ID: "p2", Type: models.EntityTypePod, Labels: map[string]string{"namespace": "prod", "app": "api"}}, Name: "api-old", Namespace: "prod", Phase: "Pending"}
	wrongNS := &models.Pod{BaseEntity: models.BaseEntity{ID: "p3", Type: models.EntityTypePod, Labels: map[string]string{"namespace": "dev", "app": "api"}}, Name: "api-dev", Namespace: "dev", Phase: "Running"}
	container := &models.Container{BaseEntity: models.BaseEntity{ID: "c1", Type: models.EntityTypeContainer, Labels: map[string]string{"namespace": "prod", "app": "api"}}, Name: "api-container", State: "running"}
	service := &models.Service{BaseEntity: models.BaseEntity{ID: "s1", Type: models.EntityTypeService, Labels: map[string]string{"namespace": "prod", "app": "api"}}, Name: "api.service"}
	snapshot := &models.InfraSnapshot{Entities: map[string]models.Entity{"p1": pod, "p2": wrongStatus, "p3": wrongNS, "c1": container, "s1": service}}
	if got := filterEntitiesByType(snapshot, models.EntityTypePod); len(got) != 3 {
		t.Fatalf("filterEntitiesByType returned %d pods, want 3", len(got))
	}
	getNamespace, getStatus, getLabels = "prod", "Running", []string{"app=api"}
	got := applyFilters([]models.Entity{pod, wrongStatus, wrongNS, container, service})
	if len(got) != 2 {
		t.Fatalf("namespace/status/label filters returned %d entities, want matching pod and status-agnostic service", len(got))
	}
	getNamespace, getStatus, getLabels = "missing", "", nil
	if got := applyFilters([]models.Entity{pod}); len(got) != 0 {
		t.Fatalf("entity without matching namespace label must be filtered, got %#v", got)
	}
	getNamespace, getStatus, getLabels = "", "running", []string{"app=api", "namespace=prod"}
	if got := applyFilters([]models.Entity{pod, container, service}); len(got) != 2 {
		t.Fatalf("status filtering should apply to containers while all label predicates are required: %#v", got)
	}
}

func TestServeTokenAndJoinAddress(t *testing.T) {
	oldUIToken, oldAgentToken, oldPrivate := serveUIToken, serveAgentToken, servePrivate
	t.Cleanup(func() { serveUIToken, serveAgentToken, servePrivate = oldUIToken, oldAgentToken, oldPrivate })
	oldUIEnv, hadUIEnv := os.LookupEnv("INFRACANVAS_UI_TOKEN")
	oldAgentEnv, hadAgentEnv := os.LookupEnv("INFRACANVAS_AGENT_TOKEN")
	t.Cleanup(func() {
		if hadUIEnv {
			_ = os.Setenv("INFRACANVAS_UI_TOKEN", oldUIEnv)
		} else {
			_ = os.Unsetenv("INFRACANVAS_UI_TOKEN")
		}
		if hadAgentEnv {
			_ = os.Setenv("INFRACANVAS_AGENT_TOKEN", oldAgentEnv)
		} else {
			_ = os.Unsetenv("INFRACANVAS_AGENT_TOKEN")
		}
	})
	serveUIToken, serveAgentToken = "flag-ui", "flag-agent"
	if resolveToken() != "flag-ui" || resolveAgentToken() != "flag-agent" {
		t.Fatal("flags should take priority for tokens")
	}
	serveUIToken, serveAgentToken = "", ""
	t.Setenv("INFRACANVAS_UI_TOKEN", "env-ui")
	t.Setenv("INFRACANVAS_AGENT_TOKEN", "env-agent")
	if resolveToken() != "env-ui" || resolveAgentToken() != "env-agent" {
		t.Fatal("environment tokens should be used when flags are empty")
	}
	if got := randomToken(16); len(got) != 32 {
		t.Fatalf("randomToken(16) length = %d, want 32 hex chars", len(got))
	}

	servePrivate = false
	if got, note := joinAddress(7777, "203.0.113.4", "https://tunnel.trycloudflare.com"); got != "http://203.0.113.4:7777" || note != "" {
		t.Fatalf("public address should take priority: (%q,%q)", got, note)
	}
	if got, note := joinAddress(7777, "", "https://tunnel.trycloudflare.com"); got != "https://tunnel.trycloudflare.com" || !strings.Contains(note, "change on restart") {
		t.Fatalf("tunnel address/caveat incorrect: (%q,%q)", got, note)
	}
	servePrivate = true
	if got, note := joinAddress(7777, "203.0.113.4", ""); got != "" || note != "" {
		t.Fatalf("private mode without tunnel should hide join address, got (%q,%q)", got, note)
	}
}

func TestBindWithFallbackReportsOccupiedPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if _, gotPort, err := bindWithFallback("127.0.0.1", port, false); err == nil || gotPort != 0 || !isAddrInUse(err) {
		t.Fatalf("explicit occupied port result = (%d,%v), want address-in-use error", gotPort, err)
	}
	if isAddrInUse(errors.New("permission denied")) || isAddrInUse(nil) {
		t.Fatal("isAddrInUse should only match address conflicts")
	}
}
