package images

import (
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

func TestTrackWorkloadImageDeduplicates(t *testing.T) {
	tracker := NewTracker()
	workload := []models.Deployment{{
		BaseEntity: models.BaseEntity{ID: "deployment/default/web"},
		Name:       "web",
		Namespace:  "default",
		Containers: []models.ContainerSpec{
			{Name: "web", Image: "nginx:1.25"},
			{Name: "sidecar", Image: "docker.io/library/busybox:latest"},
		},
	}}
	tracker.TrackKubernetesWorkloads(workload, nil, nil)
	tracker.TrackKubernetesWorkloads(workload, nil, nil)
	if got := len(tracker.GetAllImages()); got != 2 {
		t.Fatalf("duplicate workloads created %d images, want 2", got)
	}
}

func TestFindOrCreateImageFromK8sDigestMatch(t *testing.T) {
	tracker := NewTracker()
	tracker.TrackDockerImages([]models.Image{{
		BaseEntity: models.BaseEntity{ID: "existing"},
		ImageID:    "sha256:deadbeef",
		Registry:   "docker.io",
		Repository: "library/nginx",
		Tag:        "1.25",
	}})
	pods := []models.Pod{{
		BaseEntity: models.BaseEntity{ID: "pod/default/web"},
		Name:       "web",
		Namespace:  "default",
		Containers: []models.PodContainer{{
			Name:    "web",
			Image:   "nginx:1.25",
			ImageID: "docker-pullable://nginx@sha256:deadbeef",
		}},
	}}
	tracker.TrackKubernetesPods(pods)
	images := tracker.GetAllImages()
	if len(images) != 1 {
		t.Fatalf("digest match should reuse the existing image, got %d images", len(images))
	}
	if len(images[0].UsedByPods) != 1 || images[0].UsedByPods[0] != "pod/default/web" {
		t.Errorf("pod not attached to matched image: %v", images[0].UsedByPods)
	}

	// An exact (prefix-trimmed) ID lookup and an empty image ID both hit the
	// remaining lookup/creation branches.
	tracker.TrackKubernetesPods([]models.Pod{{
		BaseEntity: models.BaseEntity{ID: "pod/default/other"},
		Containers: []models.PodContainer{{
			Image:   "nginx:1.25",
			ImageID: "docker://sha256:deadbeef",
		}, {
			Image: "busybox",
		}},
	}})
	images = tracker.GetAllImages()
	if len(images) != 2 {
		t.Fatalf("expected exact-match reuse plus one fallback image, got %d", len(images))
	}
}
