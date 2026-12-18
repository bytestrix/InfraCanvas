package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestParseListeningPorts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tcp")
	fixture := "sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n" +
		"0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 12345\n" + // listen, 8080
		"1: 00000000:0050 00000000:0000 01 00000000:00000000 00:00000000 00000000 1000 0 12346\n" + // established
		"2: 00000000:GGGG 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 12347\n" + // malformed port
		"3: malformed 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 12348\n" + // malformed address
		"4: 00000000:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000 1000 0 12349\n" + // non-listening state
		"short row\n"
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}

	ports, err := parseListeningPorts(path, "tcp")
	if err != nil {
		t.Fatalf("parseListeningPorts returned error: %v", err)
	}
	if len(ports) != 1 || ports[0].Port != 8080 || ports[0].Protocol != "tcp" {
		t.Fatalf("expected only tcp/8080 listener, got %#v", ports)
	}

	ports, err = parseListeningPorts(path, "udp")
	if err != nil {
		t.Fatalf("parseListeningPorts(udp) returned error: %v", err)
	}
	if len(ports) != 3 {
		t.Fatalf("UDP parser should retain valid rows regardless of TCP state; got %#v", ports)
	}
	for _, port := range ports {
		if port.Protocol != "udp" {
			t.Errorf("expected udp protocol, got %#v", port)
		}
	}
}

func TestParseListeningPortsMissingFile(t *testing.T) {
	if _, err := parseListeningPorts(filepath.Join(t.TempDir(), "missing"), "tcp"); err == nil {
		t.Fatal("expected an error for a missing proc file")
	}
}

func TestFormatIPv6(t *testing.T) {
	if got, want := formatIPv6("00000000000000000000000000000001"), "0000:0000:0000:0000:0000:0000:0000:0001"; got != want {
		t.Fatalf("formatIPv6() = %q, want %q", got, want)
	}
	if got := formatIPv6("not-an-ipv6-value"); got != "not-an-ipv6-value" {
		t.Fatalf("formatIPv6 should preserve malformed-length input, got %q", got)
	}
}

func TestParseServiceLine(t *testing.T) {
	tests := []struct {
		name        string
		line        string
		status      string
		health      models.HealthStatus
		critical    bool
		description string
		wantError   bool
	}{
		{name: "healthy critical service", line: "docker.service loaded active running Docker Application Container Engine", status: "active/running", health: models.HealthHealthy, critical: true, description: "Docker Application Container Engine"},
		{name: "failed service", line: "api.service loaded failed failed API worker", status: "failed/failed", health: models.HealthUnhealthy, description: "API worker"},
		{name: "inactive service", line: "timer.service loaded inactive dead Scheduled timer", status: "inactive/dead", health: models.HealthUnknown, description: "Scheduled timer"},
		{name: "activating service", line: "worker.service loaded activating start Worker", status: "activating/start", health: models.HealthDegraded, description: "Worker"},
		{name: "short line", line: "too few fields", wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, err := parseServiceLine(tt.line)
			if tt.wantError {
				if err == nil {
					t.Fatal("expected parse error")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseServiceLine returned error: %v", err)
			}
			if service.Status != tt.status || service.Health != tt.health || service.IsCritical != tt.critical || service.Description != tt.description {
				t.Errorf("parsed service mismatch: %#v", service)
			}
			if service.Name == "" || service.ID == "" || service.Timestamp.IsZero() {
				t.Errorf("expected service identity and timestamp, got %#v", service)
			}
		})
	}
}

func TestIsCriticalService(t *testing.T) {
	for _, name := range []string{"docker.service", "dockerd.service", "kubelet.service", "containerd.service", "sshd.service", "ssh.service", "systemd-networkd.service", "NetworkManager.service", "systemd-resolved.service"} {
		if !isCriticalService(name) {
			t.Errorf("%q should be critical", name)
		}
	}
	if isCriticalService("example.service") {
		t.Error("arbitrary service should not be critical")
	}
}
