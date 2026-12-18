package host

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

// ---------- pure helpers ----------

func TestExtraCalculateHostHealthBoundaries(t *testing.T) {
	tests := []struct {
		name     string
		cpu, mem float64
		disks    []float64
		want     models.HealthStatus
	}{
		{"healthy", 50, 60, []float64{50, 80}, models.HealthHealthy},
		{"cpu exactly 90 is healthy", 90, 60, nil, models.HealthHealthy},
		{"cpu above 90", 90.1, 60, nil, models.HealthDegraded},
		{"memory exactly 90 is healthy", 50, 90, nil, models.HealthHealthy},
		{"memory above 90", 50, 90.1, nil, models.HealthDegraded},
		{"disk exactly 85 is healthy", 50, 60, []float64{85}, models.HealthHealthy},
		{"disk above 85", 50, 60, []float64{85.1}, models.HealthDegraded},
		{"all fine", 0, 0, []float64{0, 50, 84.9}, models.HealthHealthy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host := &models.Host{CPUUsagePercent: tt.cpu, MemoryUsagePercent: tt.mem}
			for _, usage := range tt.disks {
				host.Filesystems = append(host.Filesystems, models.Filesystem{UsagePercent: usage})
			}
			if got := calculateHostHealth(host); got != tt.want {
				t.Errorf("calculateHostHealth = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtraIdentifyProcessType(t *testing.T) {
	tests := []struct{ name, procName, cmdline, want string }{
		{"dockerd", "DOCKERD", "", "docker"},
		{"dockerd via cmdline", "sh", "/usr/bin/dockerd --host=unix:///var/run/docker.sock", "docker"},
		{"kubelet", "KUBELET", "", "kubelet"},
		{"containerd", "containerd", "", "containerd"},
		{"postgres", "postgres", "", "database-postgresql"},
		{"mysqld", "mysqld", "", "database-mysql"},
		{"mongod", "mongod", "", "database-mongodb"},
		{"redis", "redis-server", "", "database-redis"},
		{"nginx", "nginx", "", "webserver-nginx"},
		{"apache2", "apache2", "", "webserver-apache"},
		{"httpd", "httpd", "", "webserver-apache"},
		{"apache via cmdline", "java", "-Dcatalina.home=/opt/tomcat apache", "webserver-apache"},
		{"tomcat", "java", "com.example.tomcat.Main", "webserver-tomcat"},
		{"rabbitmq", "beam.smp", "/usr/lib/rabbitmq/beam.smp", "messagequeue-rabbitmq"},
		{"kafka", "java", "kafka.Kafka", "messagequeue-kafka"},
		{"sshd", "sshd", "", "sshd"},
		{"systemd", "systemd", "", "systemd"},
		{"unknown", "myapp", "/usr/bin/myapp --flag", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := identifyProcessType(tt.procName, tt.cmdline); got != tt.want {
				t.Errorf("identifyProcessType(%q, %q) = %q, want %q", tt.procName, tt.cmdline, got, tt.want)
			}
		})
	}
}

func TestExtraHexPort(t *testing.T) {
	tests := []struct {
		addr string
		want int
		ok   bool
	}{
		{"0100007F:1F90", 8080, true},
		{"00000000:0050", 80, true},
		{"00000000:FFFF", 65535, true},
		{"00000000:10000", 0, false},
		{"no-colon", 0, false},
		{"0100007F:ZZZZ", 0, false},
	}
	for _, tt := range tests {
		got, ok := hexPort(tt.addr)
		if got != tt.want || ok != tt.ok {
			t.Errorf("hexPort(%q) = (%d,%v), want (%d,%v)", tt.addr, got, ok, tt.want, tt.ok)
		}
	}
}

func TestExtraReadSysFileAndAppendUnique(t *testing.T) {
	path := filepath.Join(t.TempDir(), "address")
	if err := os.WriteFile(path, []byte("aa:bb:cc:dd:ee:ff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readSysFile(path); err != nil || got != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("readSysFile = %q, %v", got, err)
	}
	if _, err := readSysFile(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("expected error for missing sys file")
	}

	if got := appendUnique([]int{1, 2}, 2); len(got) != 2 || got[1] != 2 {
		t.Errorf("appendUnique duplicate = %v", got)
	}
	if got := appendUnique([]int{1, 2}, 3); len(got) != 3 || got[2] != 3 {
		t.Errorf("appendUnique new = %v", got)
	}
}

// ---------- fake commands ----------

func fakeCommandDir(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

func TestExtraUnameAndFQDNWithFakeCommands(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{
			"uname": `case "$1" in -r) echo 6.6.1-custom;; -m) echo aarch64;; esac`,
		})
		kernel, arch, err := getUnameInfo()
		if err != nil || kernel != "6.6.1-custom" || arch != "aarch64" {
			t.Fatalf("getUnameInfo = %q, %q, %v", kernel, arch, err)
		}
	})

	t.Run("empty output", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{
			"uname": `case "$1" in -r) echo "";; -m) echo x86_64;; esac`,
		})
		if _, _, err := getUnameInfo(); err == nil {
			t.Error("expected validation error for empty kernel version")
		}
	})

	t.Run("command failure", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"uname": `exit 7`})
		if _, _, err := getUnameInfo(); err == nil {
			t.Error("expected error when uname fails")
		}
	})

	t.Run("fqdn", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"hostname": `echo host.example.com`})
		got, err := getFQDN()
		if err != nil || got != "host.example.com" {
			t.Fatalf("getFQDN = %q, %v", got, err)
		}
	})

	t.Run("fqdn failure", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"hostname": `exit 2`})
		if _, err := getFQDN(); err == nil {
			t.Error("expected error when hostname -f fails")
		}
	})
}

func TestExtraDetectVirtualizationWithFakeCommands(t *testing.T) {
	t.Run("docker", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"systemd-detect-virt": `echo docker`})
		virt, hyper, err := detectVirtualization()
		if err != nil || virt != "docker" || hyper != "docker" {
			t.Fatalf("detectVirtualization = %q, %q, %v", virt, hyper, err)
		}
	})
	t.Run("none means bare metal", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"systemd-detect-virt": `echo none`})
		virt, hyper, err := detectVirtualization()
		if err != nil || virt != "bare-metal" || hyper != "" {
			t.Fatalf("detectVirtualization = %q, %q, %v", virt, hyper, err)
		}
	})
	t.Run("empty output falls through without panicking", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"systemd-detect-virt": `exit 0`})
		_, _, err := detectVirtualization()
		if err != nil {
			t.Errorf("fallback should not error: %v", err)
		}
	})
}

const fakeSystemctl = `case "$1" in
  --version) echo "systemd 255";;
  list-units)
    echo "docker.service loaded active running Docker Application Container Engine"
    echo "broken.service loaded failed failed Broken Service"
    echo "too-short";;
  show)
    case "$3" in
      --property=Requires) echo "Requires=a.service"; echo "Wants=b.service";;
      *) echo "UnitFileState=enabled"; echo "MainPID=4242"; echo "NRestarts=3";;
    esac;;
  restart|stop|start)
    if [ "$2" = "fail" ]; then echo "permission denied" >&2; exit 5; fi;;
  status)
    echo "Loaded: loaded (/lib/systemd/system/docker.service; enabled)"
    echo "Active: active (running) since Mon 2026-01-01";;
esac
exit 0
`

func TestExtraSystemdServicesWithFakeCommands(t *testing.T) {
	fakeCommandDir(t, map[string]string{"systemctl": fakeSystemctl})
	d := NewDiscovery()

	services, err := d.GetServices()
	if err != nil {
		t.Fatal(err)
	}
	if len(services) != 2 {
		t.Fatalf("want 2 services, got %+v", services)
	}
	byName := map[string]models.Service{}
	for _, s := range services {
		byName[s.Name] = s
	}
	dockerSvc := byName["docker.service"]
	if dockerSvc.Status != "active/running" || dockerSvc.Description != "Docker Application Container Engine" ||
		!dockerSvc.IsCritical || !dockerSvc.Enabled || dockerSvc.MainPID != 4242 || dockerSvc.RestartCount != 3 ||
		dockerSvc.Health != models.HealthHealthy {
		t.Errorf("unexpected docker service: %+v", dockerSvc)
	}
	if len(dockerSvc.Dependencies) != 2 {
		t.Errorf("dependencies = %v", dockerSvc.Dependencies)
	}
	if failed := byName["broken.service"]; failed.Health != models.HealthUnhealthy {
		t.Errorf("failed service health = %q", failed.Health)
	}

	deps, err := d.GetServiceDependencies("docker.service")
	if err != nil || len(deps) != 2 || deps[0] != "a.service" || deps[1] != "b.service" {
		t.Fatalf("GetServiceDependencies = %v, %v", deps, err)
	}

	if err := d.RestartService("docker.service"); err != nil {
		t.Errorf("RestartService: %v", err)
	}
	if err := d.StopService("docker.service"); err != nil {
		t.Errorf("StopService: %v", err)
	}
	if err := d.StartService("docker.service"); err != nil {
		t.Errorf("StartService: %v", err)
	}
	if err := d.RestartService("fail"); err == nil {
		t.Error("expected restart error for failing service")
	}
	if err := d.StopService("fail"); err == nil {
		t.Error("expected stop error for failing service")
	}
	if err := d.StartService("fail"); err == nil {
		t.Error("expected start error for failing service")
	}

	status, err := d.GetServiceStatus("docker.service")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "active" || !status.Enabled || !status.IsCritical || status.Health != models.HealthHealthy {
		t.Errorf("GetServiceStatus = %+v", status)
	}
}

func TestExtraServiceErrorBranches(t *testing.T) {
	const script = `case "$1" in
  --version) if [ "$MODE" = "versionfail" ]; then exit 1; fi; echo "systemd 255";;
  list-units)
    if [ "$MODE" = "listfail" ]; then exit 1; fi
    if [ "$MODE" = "empty" ]; then exit 0; fi
    echo "demo.service loaded active running Demo Service";;
  show)
    case "$3" in
      --property=Requires)
        if [ "$MODE" = "depfail" ]; then exit 1; fi
        echo "Requires=a.service";;
      *)
        if [ "$MODE" = "showfail" ]; then exit 1; fi
        echo "UnitFileState=enabled"; echo "MainPID=99"
        if [ "$MODE" = "badrestart" ]; then echo "NRestarts=abc"; fi;;
    esac;;
  status)
    if [ "$MODE" = "statusfailed" ]; then echo "Active: failed (result: exit-code)"; else echo "Active: active (running)"; fi;;
  restart|stop|start) exit 0;;
esac
exit 0
`
	fakeCommandDir(t, map[string]string{"systemctl": script})
	d := NewDiscovery()

	t.Run("list command failure", func(t *testing.T) {
		t.Setenv("MODE", "listfail")
		if _, err := getSystemdServices(); err == nil {
			t.Error("expected error when list-units fails")
		}
	})
	t.Run("empty output", func(t *testing.T) {
		t.Setenv("MODE", "empty")
		if _, err := getSystemdServices(); err == nil {
			t.Error("expected error for empty systemctl output")
		}
	})
	t.Run("show failure", func(t *testing.T) {
		t.Setenv("MODE", "showfail")
		services, err := getSystemdServices()
		if err != nil || len(services) != 1 || services[0].MainPID != 0 {
			t.Fatalf("services = %+v, %v", services, err)
		}
	})
	t.Run("bad restart count", func(t *testing.T) {
		t.Setenv("MODE", "badrestart")
		services, err := getSystemdServices()
		if err != nil || len(services) != 1 || services[0].RestartCount != 0 {
			t.Fatalf("services = %+v, %v", services, err)
		}
	})
	t.Run("dependency failure", func(t *testing.T) {
		t.Setenv("MODE", "depfail")
		services, err := getSystemdServices()
		if err != nil || len(services) != 1 || len(services[0].Dependencies) != 0 {
			t.Fatalf("services = %+v, %v", services, err)
		}
	})
	t.Run("failed status", func(t *testing.T) {
		t.Setenv("MODE", "statusfailed")
		svc, err := d.GetServiceStatus("demo.service")
		if err != nil || svc.Health != models.HealthUnhealthy {
			t.Fatalf("GetServiceStatus = %+v, %v", svc, err)
		}
	})
	t.Run("systemd unavailable for service actions", func(t *testing.T) {
		t.Setenv("MODE", "versionfail")
		if err := d.StopService("demo.service"); err == nil {
			t.Error("expected error from StopService")
		}
		if err := d.StartService("demo.service"); err == nil {
			t.Error("expected error from StartService")
		}
		if _, err := d.GetServiceStatus("demo.service"); err == nil {
			t.Error("expected error from GetServiceStatus")
		}
	})
}

func TestExtraSystemdUnavailable(t *testing.T) {
	fakeCommandDir(t, map[string]string{"systemctl": `exit 1`})
	d := NewDiscovery()
	if _, err := d.GetServices(); err == nil {
		t.Error("expected error when systemd is unavailable")
	}
	if err := d.RestartService("x"); err == nil {
		t.Error("expected error restarting service without systemd")
	}
}

func TestExtraGetIPAddressesWithFakeCommand(t *testing.T) {
	t.Run("parses inet and inet6 lines", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{
			"ip": `echo "2: eth0: <BROADCAST,MULTICAST,UP> mtu 1500"
echo "    inet 192.168.1.10/24 brd 192.168.1.255 scope global eth0"
echo "    inet6 fe80::1/64 scope link"`,
		})
		got, err := getIPAddresses("eth0")
		if err != nil || len(got) != 2 || got[0] != "192.168.1.10/24" || got[1] != "fe80::1/64" {
			t.Fatalf("getIPAddresses = %v, %v", got, err)
		}
	})

	t.Run("falls back when ip fails", func(t *testing.T) {
		fakeCommandDir(t, map[string]string{"ip": `exit 1`})
		got, err := getIPAddresses("eth0")
		if err != nil || got == nil {
			t.Fatalf("fallback = %v, %v", got, err)
		}
		fromProc, err := getIPAddressesFromProc("eth0")
		if err != nil || fromProc == nil {
			t.Fatalf("getIPAddressesFromProc = %v, %v", fromProc, err)
		}
	})
}

func TestExtraGetProcessListeningPortsAndLogs(t *testing.T) {
	d := NewDiscovery()
	ports, err := d.GetProcessListeningPorts(os.Getpid())
	if err != nil || ports == nil {
		t.Fatalf("GetProcessListeningPorts = %v, %v", ports, err)
	}
	reader, err := d.GetLogs(context.Background(), LogOptions{})
	if err == nil || reader != nil {
		t.Errorf("GetLogs = %v, %v; want not-implemented error", reader, err)
	}
}

// ---------- fake HTTP for cloud metadata ----------

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
		Request:    req,
	}
}

func TestExtraMetadataFetchHelpers(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/ok":
			return jsonResponse(req, 200, "  value-1 \n"), nil
		case "/bad":
			return jsonResponse(req, 500, "nope"), nil
		case "/latest/api/token":
			if req.Method != http.MethodPut {
				return nil, fmt.Errorf("unexpected method %s", req.Method)
			}
			return jsonResponse(req, 200, "imds-token"), nil
		case "/tags/instance":
			return jsonResponse(req, 200, "Name\nenv\n"), nil
		case "/tags/instance/Name":
			return jsonResponse(req, 200, "demo"), nil
		case "/tags/instance/env":
			return jsonResponse(req, 200, "prod"), nil
		default:
			return nil, fmt.Errorf("unexpected path %s", req.URL.Path)
		}
	})}

	if got, err := fetchMetadata(client, "http://meta/ok"); err != nil || got != "value-1" {
		t.Errorf("fetchMetadata = %q, %v", got, err)
	}
	if _, err := fetchMetadata(client, "http://meta/bad"); err == nil {
		t.Error("expected error for non-200 response")
	}
	if got, err := fetchMetadataWithRetry(client, "http://meta/ok"); err != nil || got != "value-1" {
		t.Errorf("fetchMetadataWithRetry = %q, %v", got, err)
	}
	if got, err := getIMDSv2Token(client); err != nil || got != "imds-token" {
		t.Errorf("getIMDSv2Token = %q, %v", got, err)
	}
	tags, err := fetchAWSTags(client, "http://meta/")
	if err != nil || tags["Name"] != "demo" || tags["env"] != "prod" {
		t.Errorf("fetchAWSTags = %v, %v", tags, err)
	}

	noToken := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 403, "forbidden"), nil
	})}
	if got, err := getIMDSv2Token(noToken); err == nil || got != "" {
		t.Errorf("getIMDSv2Token(403) = %q, %v", got, err)
	}
	if tags, err := fetchAWSTags(noToken, "http://meta/"); err != nil || len(tags) != 0 {
		t.Errorf("fetchAWSTags(no token) = %v, %v", tags, err)
	}
}

func TestExtraCloudMetadataErrorBranches(t *testing.T) {
	broken := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network down")
	})}
	if _, err := fetchMetadata(broken, "http://meta/x"); err == nil {
		t.Error("expected transport error from fetchMetadata")
	}
	badBody := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(errorReader{}), Header: make(http.Header), Request: req}, nil
	})}
	if _, err := fetchMetadata(badBody, "http://meta/x"); err == nil {
		t.Error("expected body read error from fetchMetadata")
	}
	if _, err := getIMDSv2Token(badBody); err == nil {
		t.Error("expected body read error from getIMDSv2Token")
	}

	// Token endpoint fails for individual tag values: those keys are skipped.
	partial := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/latest/api/token":
			return jsonResponse(req, 200, "tok"), nil
		case "/tags/instance":
			return jsonResponse(req, 200, "Name\nenv\n"), nil
		default:
			return nil, fmt.Errorf("tag value unavailable")
		}
	})}
	if tags, err := fetchAWSTags(partial, "http://meta/"); err != nil || len(tags) != 0 {
		t.Errorf("fetchAWSTags with failing value fetches = %v, %v", tags, err)
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, fmt.Errorf("read failed") }

func TestExtraGetHostInfoFallbackFQDN(t *testing.T) {
	fakeCommandDir(t, map[string]string{
		"uname":               `case "$1" in -r) echo 6.6.6;; -m) echo x86_64;; esac`,
		"hostname":            `exit 1`,
		"systemd-detect-virt": `echo none`,
	})
	d := NewDiscovery()
	host, err := d.GetHostInfo()
	if err != nil {
		t.Fatal(err)
	}
	if host.FQDN != host.Hostname {
		t.Errorf("FQDN = %q, want hostname %q on getFQDN failure", host.FQDN, host.Hostname)
	}
}

func TestExtraDiscoverAllWithFakeCloud(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, `{"compute":{"vmId":"vm-fake","vmSize":"small","location":"westus","tags":"env:test"}}`), nil
	})
	// Fake command helpers keep the remaining collectors deterministic.
	fakeCommandDir(t, map[string]string{
		"uname":               `case "$1" in -r) echo 6.6.6;; -m) echo x86_64;; esac`,
		"hostname":            `echo fake.example.com`,
		"systemd-detect-virt": `echo none`,
	})

	d := NewDiscovery()
	host, processes, services, err := d.DiscoverAll()
	if err != nil {
		t.Fatalf("DiscoverAll: %v", err)
	}
	if host == nil || host.CloudProvider != "azure" || host.InstanceID != "vm-fake" {
		t.Fatalf("cloud metadata not applied: %+v", host)
	}
	if processes == nil || services == nil {
		t.Error("processes/services slices must be non-nil")
	}
}

func TestExtraProcessErrorBranches(t *testing.T) {
	missing := 99999999
	if _, err := parseProcCmdline(missing); err == nil {
		t.Error("expected error reading cmdline of missing pid")
	}
	if _, err := parseProcStatus(missing); err == nil {
		t.Error("expected error reading status of missing pid")
	}
	if _, err := resolveUID("999999"); err == nil {
		t.Error("expected error resolving unknown UID")
	}
	d := NewDiscovery()
	if _, err := d.GetProcessListeningPorts(missing); err == nil {
		t.Error("expected error reading fd dir of missing pid")
	}
}

func TestExtraParseListeningPortsMoreCases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tcp")
	fixture := "sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n" +
		"0: 0100007F:GGGG 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 1\n" + // bad hex
		"1: malformed 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 2\n" + // bad addr
		"2: 00000000:0050 00000000:0000 01 00000000:00000000 00:00000000 00000000 1000 0 3\n" + // not listening
		"3: 00000000 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 4\n" // no colon
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	ports, err := parseListeningPorts(path, "tcp")
	if err != nil || len(ports) != 0 {
		t.Errorf("expected no valid ports, got %v, %v", ports, err)
	}
}

func TestExtraCloudMetadataWithFakeTransport(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })

	t.Run("azure", func(t *testing.T) {
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "169.254.169.254") && strings.Contains(req.URL.Path, "/metadata/instance") {
				if req.Header.Get("Metadata") != "true" {
					return jsonResponse(req, 401, "missing header"), nil
				}
				return jsonResponse(req, 200, `{"compute":{"vmId":"vm-1","vmSize":"Standard_B1","location":"eastus","zone":"1","tags":"env:prod;team:platform"}}`), nil
			}
			return nil, fmt.Errorf("unexpected request %s", req.URL)
		})
		got, err := getAzureMetadata()
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "azure" || got.InstanceID != "vm-1" || got.InstanceType != "Standard_B1" ||
			got.Region != "eastus" || got.AvailabilityZone != "1" || got.Tags["env"] != "prod" || got.Tags["team"] != "platform" {
			t.Errorf("azure metadata = %+v", got)
		}
		viaDiscovery, err := NewDiscovery().GetCloudMetadata()
		if err != nil || viaDiscovery.Provider != "azure" {
			t.Errorf("GetCloudMetadata = %+v, %v", viaDiscovery, err)
		}
	})

	t.Run("gcp", func(t *testing.T) {
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "169.254.169.254") {
				return jsonResponse(req, 404, "not azure"), nil
			}
			if req.Header.Get("Metadata-Flavor") != "Google" {
				return jsonResponse(req, 401, "missing header"), nil
			}
			switch req.URL.Path {
			case "/computeMetadata/v1/instance/id":
				return jsonResponse(req, 200, "123456789"), nil
			case "/computeMetadata/v1/instance/machine-type":
				return jsonResponse(req, 200, "projects/1/zones/us-central1-a/machineTypes/e2-micro"), nil
			case "/computeMetadata/v1/instance/zone":
				return jsonResponse(req, 200, "projects/1/zones/us-central1-a"), nil
			case "/computeMetadata/v1/instance/attributes/":
				return jsonResponse(req, 200, "env\n"), nil
			case "/computeMetadata/v1/instance/attributes/env":
				return jsonResponse(req, 200, "staging"), nil
			default:
				return nil, fmt.Errorf("unexpected GCP path %s", req.URL.Path)
			}
		})
		got, err := getGCPMetadata()
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "gcp" || got.InstanceID != "123456789" || got.InstanceType != "e2-micro" ||
			got.AvailabilityZone != "us-central1-a" || got.Region != "us-central1" || got.Tags["env"] != "staging" {
			t.Errorf("gcp metadata = %+v", got)
		}
	})

	t.Run("aws", func(t *testing.T) {
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "metadata.google.internal") {
				return nil, fmt.Errorf("gcp unavailable")
			}
			if strings.Contains(req.URL.Path, "/metadata/instance") {
				return jsonResponse(req, 404, "not azure"), nil
			}
			switch req.URL.Path {
			case "/latest/meta-data/", "/latest/meta-data/instance-id":
				return jsonResponse(req, 200, "i-0123456789"), nil
			case "/latest/meta-data/instance-type":
				return jsonResponse(req, 200, "t3.micro"), nil
			case "/latest/meta-data/placement/availability-zone":
				return jsonResponse(req, 200, "us-east-1a"), nil
			case "/latest/api/token":
				return jsonResponse(req, 200, "aws-token"), nil
			case "/latest/meta-data/tags/instance":
				return jsonResponse(req, 200, "Name\n"), nil
			case "/latest/meta-data/tags/instance/Name":
				if req.Header.Get("X-aws-ec2-metadata-token") != "aws-token" {
					return jsonResponse(req, 401, "missing token"), nil
				}
				return jsonResponse(req, 200, "web-server"), nil
			default:
				return nil, fmt.Errorf("unexpected AWS path %s", req.URL.Path)
			}
		})
		got, err := getAWSMetadata()
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != "aws" || got.InstanceID != "i-0123456789" || got.InstanceType != "t3.micro" ||
			got.AvailabilityZone != "us-east-1a" || got.Region != "us-east-1" || got.Tags["Name"] != "web-server" {
			t.Errorf("aws metadata = %+v", got)
		}
	})
}
