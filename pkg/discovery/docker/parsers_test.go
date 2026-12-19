package docker

import (
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/internal/models"
	"github.com/bytestrix/InfraCanvas/internal/redactor"
	containertypes "github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	networktypes "github.com/docker/docker/api/types/network"
	volumetypes "github.com/docker/docker/api/types/volume"
	"github.com/docker/go-connections/nat"
)

func TestParseContainerMapsHealthPortsMountsAndRedactedEnvironment(t *testing.T) {
	d := &Discovery{redactor: redactor.NewRedactor(true)}
	containerSummary := containertypes.Summary{ID: "0123456789abcdef", Names: []string{"/api"}, Image: "example/api:v2", ImageID: "sha256:image", Status: "Up 5 minutes"}
	networkSettings := &containertypes.NetworkSettings{
		Networks: map[string]*networktypes.EndpointSettings{"store_default": {}},
	}
	networkSettings.Ports = nat.PortMap{
		"8080/tcp":   []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: "18080"}, {HostIP: "0.0.0.0", HostPort: "bad"}},
		"broken/tcp": []nat.PortBinding{{HostPort: "1"}},
	}
	inspect := containertypes.InspectResponse{
		ContainerJSONBase: &containertypes.ContainerJSONBase{Created: "2026-12-18T09:00:00Z", RestartCount: 3, State: &containertypes.State{Status: "running", StartedAt: "2026-12-18T09:01:00Z", FinishedAt: "0001-01-01T00:00:00Z", Health: &containertypes.Health{Status: "healthy"}}, HostConfig: &containertypes.HostConfig{NetworkMode: "store_default"}},
		Config:            &containertypes.Config{Env: []string{"MODE=prod", "API_TOKEN=do-not-leak", "NO_EQUALS"}, Labels: map[string]string{"com.docker.compose.project": "store", "com.docker.compose.service": "api"}},
		NetworkSettings:   networkSettings,
		Mounts:            []containertypes.MountPoint{{Type: "volume", Source: "db-data", Destination: "/var/lib/db", Mode: "rw"}},
	}
	got := d.parseContainer(containerSummary, inspect)
	if got.ID != "container:0123456789ab" || got.ContainerID != "0123456789ab" || got.Name != "api" || got.Image != "example/api:v2" || got.ImageID != "sha256:image" {
		t.Fatalf("container identity or image mismatch: %+v", got)
	}
	if got.State != "running" || got.Health != models.HealthHealthy || got.RestartCount != 3 || got.NetworkMode != "store_default" || got.ComposeProject != "store" || got.ComposeService != "api" {
		t.Fatalf("container state or labels mismatch: %+v", got)
	}
	if got.Environment["MODE"] != "prod" || got.Environment["API_TOKEN"] != "[REDACTED]" {
		t.Fatalf("environment values not correctly filtered: %#v", got.Environment)
	}
	if len(got.PortMappings) != 1 || got.PortMappings[0].HostIP != "127.0.0.1" || got.PortMappings[0].HostPort != 18080 || got.PortMappings[0].ContainerPort != 8080 || got.PortMappings[0].Protocol != "tcp" {
		t.Fatalf("port mappings parsed incorrectly: %+v", got.PortMappings)
	}
	if len(got.Mounts) != 1 || got.Mounts[0].Source != "db-data" || got.Mounts[0].Destination != "/var/lib/db" || got.Mounts[0].Type != "volume" || len(got.Networks) != 1 || got.Networks[0] != "store_default" {
		t.Fatalf("mounts or network attachments parsed incorrectly: %+v %+v", got.Mounts, got.Networks)
	}
}

func TestContainerHealthStates(t *testing.T) {
	for _, tt := range []struct {
		status, probe string
		want          models.HealthStatus
	}{
		{"running", "healthy", models.HealthHealthy},
		{"running", "unhealthy", models.HealthUnhealthy},
		{"running", "starting", models.HealthUnknown},
		{"running", "", models.HealthHealthy},
		{"exited", "", models.HealthUnhealthy},
		{"dead", "", models.HealthUnhealthy},
		{"paused", "", models.HealthDegraded},
		{"created", "", models.HealthUnknown},
	} {
		t.Run(tt.status+"/"+tt.probe, func(t *testing.T) {
			state := &containertypes.State{Status: tt.status}
			if tt.probe != "" {
				state.Health = &containertypes.Health{Status: tt.probe}
			}
			if got := calculateContainerHealth(state); got != tt.want {
				t.Errorf("health = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParseImageNetworkVolumeAndUsage(t *testing.T) {
	d := &Discovery{}
	created := time.Unix(1700000000, 0)
	img := d.parseImage(image.Summary{ID: "sha256:0123456789abcdef", RepoTags: []string{"ghcr.io/acme/api:v3"}, RepoDigests: []string{"ghcr.io/acme/api@sha256:deadbeef"}, Size: 1234, Created: created.Unix(), Labels: map[string]string{"team": "ops"}})
	if img.ID != "image:0123456789ab" || img.Registry != "ghcr.io" || img.Repository != "acme/api" || img.Tag != "v3" || img.Digest != "sha256:deadbeef" || img.Size != 1234 || !img.Created.Equal(created) {
		t.Fatalf("image summary mismatch: %+v", img)
	}
	digestOnly := d.parseImage(image.Summary{ID: "sha256:fedcba9876543210", RepoDigests: []string{"docker.io/library/alpine@sha256:abc"}})
	if digestOnly.Repository != "library/alpine" || digestOnly.Tag != "<none>" || digestOnly.Digest != "sha256:abc" {
		t.Errorf("digest-only image parsed incorrectly: %+v", digestOnly)
	}
	untagged := d.parseImage(image.Summary{ID: "image-id"})
	if untagged.Repository != "<none>" || untagged.Tag != "<none>" || untagged.ID != "image:image-id" {
		t.Errorf("untagged image parsed incorrectly: %+v", untagged)
	}

	net := d.parseNetwork(networktypes.Inspect{ID: "0123456789abcdef", Name: "bridge", Driver: "bridge", Scope: "local", Labels: map[string]string{"managed": "true"}, IPAM: networktypes.IPAM{Config: []networktypes.IPAMConfig{{Subnet: "172.17.0.0/16", Gateway: "172.17.0.1"}}}})
	if net.ID != "network:0123456789ab" || net.NetworkID != "0123456789ab" || net.Subnet != "172.17.0.0/16" || net.Gateway != "172.17.0.1" || net.Driver != "bridge" {
		t.Fatalf("network details mismatch: %+v", net)
	}
	vol := d.parseVolume(&volumetypes.Volume{Name: "db-data", Driver: "local", Mountpoint: "/var/lib/docker/volumes/db-data", CreatedAt: "2026-12-18T09:00:00Z", Labels: map[string]string{"app": "db"}})
	if vol.ID != "volume:db-data" || vol.Driver != "local" || vol.MountPoint != "/var/lib/docker/volumes/db-data" || vol.Created.IsZero() {
		t.Fatalf("volume fields mismatch: %+v", vol)
	}

	images := TrackImageUsage([]models.Image{{ImageID: "sha256:one"}, {ImageID: "sha256:two"}}, []models.Container{{ContainerID: "c1", ImageID: "sha256:one"}, {ContainerID: "c2", ImageID: "sha256:one"}, {ContainerID: "c3", ImageID: "missing"}})
	usedContainers := map[string][]string{}
	for _, item := range images {
		usedContainers[item.ImageID] = item.UsedByContainers
	}
	if len(usedContainers["sha256:one"]) != 2 || len(usedContainers["sha256:two"]) != 0 {
		t.Fatalf("image usage not attributed to exact image IDs: %+v", usedContainers)
	}
	networks := TrackNetworkUsage([]models.Network{{Name: "bridge"}, {Name: "store_default"}}, []models.Container{{ContainerID: "c1", NetworkMode: "bridge"}, {ContainerID: "c2", NetworkMode: "store_default"}, {ContainerID: "c3", NetworkMode: "default"}})
	connected := map[string][]string{}
	for _, item := range networks {
		connected[item.Name] = item.ConnectedContainers
	}
	if len(connected["bridge"]) != 1 || connected["bridge"][0] != "c1" || len(connected["store_default"]) != 1 || connected["store_default"][0] != "c2" {
		t.Fatalf("network usage mapping mismatch: %+v", connected)
	}
	volumes := TrackVolumeUsage([]models.Volume{{Name: "db-data"}, {Name: "unused"}}, []models.Container{{ContainerID: "c1", Mounts: []models.Mount{{Type: "volume", Source: "db-data"}, {Type: "bind", Source: "unused"}}}})
	usage := map[string][]string{}
	for _, item := range volumes {
		usage[item.Name] = item.UsedByContainers
	}
	if len(usage["db-data"]) != 1 || usage["db-data"][0] != "c1" || len(usage["unused"]) != 0 {
		t.Fatalf("volume usage mapping mismatch: %+v", usage)
	}
}
