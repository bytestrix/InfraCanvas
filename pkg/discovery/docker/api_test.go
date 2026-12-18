package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

// fakeDockerAPI emulates just enough of the Docker Engine API for Discovery.
// It is local-only (httptest) and deterministic: no real daemon is contacted.
type fakeDockerAPI struct {
	fail          map[string]bool // endpoint name -> return HTTP 500
	inspectFailID string          // container ID whose inspect call fails
	platformName  string          // platform reported by /version
	badStatsJSON  bool
}

func newFakeDockerAPI() *fakeDockerAPI {
	return &fakeDockerAPI{
		fail:         map[string]bool{},
		platformName: "Docker Engine - Community",
	}
}

func (f *fakeDockerAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.41")
		if strings.HasPrefix(r.URL.Path, "/_ping") {
			w.WriteHeader(http.StatusOK)
			return
		}
		// Strip the negotiated version prefix (e.g. /v1.41/containers/json).
		path := r.URL.Path
		if i := strings.Index(path, "/v1."); i == 0 {
			if j := strings.Index(path[1:], "/"); j >= 0 {
				path = path[j+1:]
			}
		}

		fail := func(key string) bool {
			if !f.fail[key] {
				return false
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"injected failure"}`))
			return true
		}

		switch {
		case path == "/info":
			if fail("info") {
				return
			}
			_, _ = w.Write([]byte(`{"Driver":"overlay2","CgroupDriver":"systemd","Containers":2}`))
		case path == "/version":
			if fail("version") {
				return
			}
			_, _ = w.Write([]byte(`{"Version":"24.0.7","Platform":{"Name":"` + f.platformName + `"}}`))
		case path == "/containers/json":
			if fail("containers") {
				return
			}
			_, _ = w.Write([]byte(`[
				{"Id":"0123456789abcdef0123","Names":["/api"],"Image":"nginx:latest","ImageID":"sha256:aaa","State":"running","Status":"Up 2 minutes"},
				{"Id":"fedcba9876543210fedc","Names":["/stopped"],"Image":"alpine","ImageID":"sha256:bbb","State":"exited","Status":"Exited (0)"},
				{"Id":"aaaaaaaaaaaaaaaaaaaa","Names":["/hidden"],"Image":"nginx","ImageID":"sha256:ccc","State":"running","Status":"Up 1 minute"}
			]`))
		case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			if id == f.inspectFailID || fail("inspect") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"inspect failure"}`))
				return
			}
			state := "running"
			if id == "fedcba9876543210fedc" {
				state = "exited"
			}
			_, _ = w.Write([]byte(`{
				"Id":"` + id + `","Created":"2026-12-18T09:00:00Z","RestartCount":2,
				"State":{"Status":"` + state + `","StartedAt":"2026-12-18T09:01:00Z","FinishedAt":"0001-01-01T00:00:00Z","Health":{"Status":"healthy"}},
				"Config":{"Env":["MODE=prod","API_TOKEN=do-not-leak","NO_EQUALS"],"Labels":{"com.docker.compose.project":"store","com.docker.compose.service":"api"}},
				"HostConfig":{"NetworkMode":"bridge"},
				"NetworkSettings":{"Ports":{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"18080"}]},"Networks":{"bridge":{}}},
				"Mounts":[{"Type":"volume","Source":"db-data","Destination":"/var/lib/db","Mode":"rw"}]
			}`))
		case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stats"):
			if fail("stats") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"stats failure"}`))
				return
			}
			if f.badStatsJSON {
				_, _ = w.Write([]byte(`not json`))
				return
			}
			_, _ = w.Write([]byte(`{
				"cpu_stats":{"cpu_usage":{"total_usage":6000},"system_cpu_usage":12000,"online_cpus":2},
				"precpu_stats":{"cpu_usage":{"total_usage":1000},"system_cpu_usage":2000},
				"memory_stats":{"usage":4096,"limit":8192},
				"networks":{"eth0":{"rx_bytes":100,"tx_bytes":200},"lo":{"rx_bytes":5,"tx_bytes":6}},
				"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":300},{"op":"Write","value":400},{"op":"Total","value":700}]}
			}`))
		case path == "/images/json":
			if fail("images") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"images failure"}`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"Id":"sha256:0123456789abcdef","RepoTags":["nginx:latest"],"RepoDigests":["nginx@sha256:deadbeef"],"Size":1234,"Created":1700000000,"Labels":{"team":"ops"}},
				{"Id":"no-sha-prefix","RepoTags":[],"RepoDigests":[],"Size":0,"Created":0}
			]`))
		case path == "/volumes":
			if fail("volumes") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"volumes failure"}`))
				return
			}
			_, _ = w.Write([]byte(`{"Volumes":[{"Name":"db-data","Driver":"local","Mountpoint":"/var/lib/docker/volumes/db-data","CreatedAt":"2026-12-18T09:00:00Z","Labels":{"app":"db"}}]}`))
		case path == "/networks":
			if fail("networks") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"networks failure"}`))
				return
			}
			_, _ = w.Write([]byte(`[{"Id":"0123456789abcdef0123","Name":"bridge","Driver":"bridge","Scope":"local","Labels":{"managed":"true"},"IPAM":{"Config":[{"Subnet":"172.17.0.0/16","Gateway":"172.17.0.1"}]}}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"unknown endpoint ` + path + `"}`))
		}
	}))
}

func newTestDiscovery(t *testing.T, api *fakeDockerAPI) (*Discovery, func()) {
	t.Helper()
	srv := api.server(t)
	t.Setenv("DOCKER_HOST", strings.Replace(srv.URL, "http://", "tcp://", 1))
	d, err := NewDiscovery(true)
	if err != nil {
		srv.Close()
		t.Fatalf("NewDiscovery against fake API failed: %v", err)
	}
	return d, func() {
		_ = d.Close()
		srv.Close()
	}
}

func TestDiscoveryAgainstFakeAPI(t *testing.T) {
	api := newFakeDockerAPI()
	d, cleanup := newTestDiscovery(t, api)
	defer cleanup()

	if !d.IsAvailable() {
		t.Fatal("IsAvailable should be true for the fake API server")
	}
	if d.resolvedHost == "" {
		t.Fatal("resolvedHost should reflect DOCKER_HOST")
	}

	ctx := context.Background()
	runtime, err := d.GetRuntimeInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.RuntimeType != "docker" || runtime.Version != "24.0.7" || runtime.StorageDriver != "overlay2" || runtime.CgroupDriver != "systemd" {
		t.Fatalf("runtime mismatch: %+v", runtime)
	}
	if runtime.SocketPath != d.resolvedHost {
		t.Fatalf("socket path = %q, want %q", runtime.SocketPath, d.resolvedHost)
	}
	if runtime.Health != models.HealthHealthy || runtime.ID != "docker-runtime" {
		t.Fatalf("runtime entity metadata mismatch: %+v", runtime)
	}

	containers, err := d.GetContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(containers) != 3 {
		t.Fatalf("got %d containers, want 3", len(containers))
	}
	byName := map[string]models.Container{}
	for _, c := range containers {
		byName[c.Name] = c
	}
	apiContainer := byName["api"]
	if apiContainer.ID != "container:0123456789ab" || apiContainer.State != "running" || apiContainer.RestartCount != 2 || apiContainer.ComposeProject != "store" {
		t.Fatalf("container metadata mismatch: %+v", apiContainer)
	}
	if apiContainer.Environment["MODE"] != "prod" || apiContainer.Environment["API_TOKEN"] != "[REDACTED]" {
		t.Fatalf("environment redaction mismatch: %+v", apiContainer.Environment)
	}
	if apiContainer.CPUPercent != 100 || apiContainer.MemoryUsage != 4096 || apiContainer.MemoryLimit != 8192 || apiContainer.NetworkRxBytes != 105 || apiContainer.NetworkTxBytes != 206 || apiContainer.BlockReadBytes != 300 || apiContainer.BlockWriteBytes != 400 {
		t.Fatalf("stats were not applied to running container: %+v", apiContainer)
	}
	if len(apiContainer.PortMappings) != 1 || apiContainer.PortMappings[0].HostPort != 18080 || len(apiContainer.Mounts) != 1 || len(apiContainer.Networks) != 1 {
		t.Fatalf("parsed container detail mismatch: %+v", apiContainer)
	}
	if byName["stopped"].State != "exited" || byName["stopped"].Health != models.HealthUnhealthy || byName["stopped"].CPUPercent != 0 {
		t.Fatalf("stopped container should not have stats: %+v", byName["stopped"])
	}

	images, err := d.GetImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 || images[0].Repository != "library/nginx" || images[0].Tag != "latest" || images[0].Digest != "sha256:deadbeef" {
		t.Fatalf("images mismatch: %+v", images)
	}
	if images[1].Repository != "<none>" || images[1].ID != "image:no-sha-prefix" {
		t.Fatalf("untagged image mismatch: %+v", images[1])
	}

	volumes, err := d.GetVolumes(ctx)
	if err != nil || len(volumes) != 1 || volumes[0].Name != "db-data" || volumes[0].Created.IsZero() {
		t.Fatalf("volumes mismatch: %+v %v", volumes, err)
	}
	networks, err := d.GetNetworks(ctx)
	if err != nil || len(networks) != 1 || networks[0].Subnet != "172.17.0.0/16" || networks[0].Gateway != "172.17.0.1" {
		t.Fatalf("networks mismatch: %+v %v", networks, err)
	}
}

func TestDiscoverAllAgainstFakeAPI(t *testing.T) {
	api := newFakeDockerAPI()
	d, cleanup := newTestDiscovery(t, api)
	defer cleanup()

	runtime, containers, images, volumes, networks, err := d.DiscoverAll()
	if err != nil {
		t.Fatalf("DiscoverAll failed: %v", err)
	}
	if runtime == nil || len(containers) != 3 || len(images) != 2 || len(volumes) != 1 || len(networks) != 1 {
		t.Fatalf("unexpected discovery result: runtime=%v containers=%d images=%d volumes=%d networks=%d",
			runtime, len(containers), len(images), len(volumes), len(networks))
	}
}

func TestDiscoverAllFailurePaths(t *testing.T) {
	t.Run("unavailable", func(t *testing.T) {
		d := &Discovery{}
		if _, _, _, _, _, err := d.DiscoverAll(); err == nil || !strings.Contains(err.Error(), "not available") {
			t.Fatalf("expected unavailable error, got %v", err)
		}
		if d.IsAvailable() {
			t.Fatal("nil client must be unavailable")
		}
		if err := d.Close(); err != nil {
			t.Fatalf("Close with nil client: %v", err)
		}
	})

	for _, endpoint := range []string{"containers", "images", "volumes", "networks"} {
		t.Run("list "+endpoint, func(t *testing.T) {
			api := newFakeDockerAPI()
			api.fail[endpoint] = true
			d, cleanup := newTestDiscovery(t, api)
			defer cleanup()
			runtime, _, _, _, _, err := d.DiscoverAll()
			if err == nil || !strings.Contains(err.Error(), "failed to get "+endpoint) {
				t.Fatalf("expected error mentioning %s, got %v", endpoint, err)
			}
			if runtime == nil {
				t.Fatal("runtime should still be returned when a collector fails")
			}
		})
	}

	t.Run("runtime info", func(t *testing.T) {
		api := newFakeDockerAPI()
		api.fail["info"] = true
		d, cleanup := newTestDiscovery(t, api)
		defer cleanup()
		if _, _, _, _, _, err := d.DiscoverAll(); err == nil || !strings.Contains(err.Error(), "runtime info") {
			t.Fatalf("expected runtime info error, got %v", err)
		}
	})

	t.Run("version", func(t *testing.T) {
		api := newFakeDockerAPI()
		api.fail["version"] = true
		d, cleanup := newTestDiscovery(t, api)
		defer cleanup()
		if _, err := d.GetRuntimeInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "version") {
			t.Fatalf("expected version error, got %v", err)
		}
	})

	t.Run("podman platform", func(t *testing.T) {
		api := newFakeDockerAPI()
		api.platformName = "Podman Engine"
		d, cleanup := newTestDiscovery(t, api)
		defer cleanup()
		runtime, err := d.GetRuntimeInfo(context.Background())
		if err != nil || runtime.RuntimeType != "podman" {
			t.Fatalf("podman detection failed: %+v %v", runtime, err)
		}
	})
}

func TestContainerCollectionSkipsFailedInspects(t *testing.T) {
	api := newFakeDockerAPI()
	api.inspectFailID = "aaaaaaaaaaaaaaaaaaaa"
	d, cleanup := newTestDiscovery(t, api)
	defer cleanup()
	containers, err := d.GetContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(containers) != 2 {
		t.Fatalf("container with failed inspect should be skipped, got %d containers", len(containers))
	}
}

func TestContainerStatsErrors(t *testing.T) {
	api := newFakeDockerAPI()
	api.fail["stats"] = true
	d, cleanup := newTestDiscovery(t, api)
	defer cleanup()
	if _, err := d.GetContainerStats(context.Background(), "abc"); err == nil || !strings.Contains(err.Error(), "failed to get container stats") {
		t.Fatalf("expected stats error, got %v", err)
	}
	api.fail["stats"] = false
	api.badStatsJSON = true
	if _, err := d.GetContainerStats(context.Background(), "abc"); err == nil || !strings.Contains(err.Error(), "failed to parse stats") {
		t.Fatalf("expected parse error, got %v", err)
	}
}

func TestCollectorListErrors(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     string
		call     func(d *Discovery) error
	}{
		{"containers", "failed to list containers", func(d *Discovery) error { _, e := d.GetContainers(context.Background()); return e }},
		{"images", "failed to list images", func(d *Discovery) error { _, e := d.GetImages(context.Background()); return e }},
		{"volumes", "failed to list volumes", func(d *Discovery) error { _, e := d.GetVolumes(context.Background()); return e }},
		{"networks", "failed to list networks", func(d *Discovery) error { _, e := d.GetNetworks(context.Background()); return e }},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			api := newFakeDockerAPI()
			api.fail[tc.endpoint] = true
			d, cleanup := newTestDiscovery(t, api)
			defer cleanup()
			err := tc.call(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestEmptyContainerList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.41")
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/_ping") {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", strings.Replace(srv.URL, "http://", "tcp://", 1))
	d, err := NewDiscovery(true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	containers, err := d.GetContainers(context.Background())
	if err != nil || len(containers) != 0 {
		t.Fatalf("empty container list = %v, %v", containers, err)
	}
}
