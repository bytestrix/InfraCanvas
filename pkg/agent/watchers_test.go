package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/api/types/events"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

type recordingInvalidator struct {
	mu        sync.Mutex
	resources []string
}

func (r *recordingInvalidator) InvalidateCacheForResource(resourceType string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resources = append(r.resources, resourceType)
}

func (r *recordingInvalidator) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.resources...)
}

func newEventServer(t *testing.T) (*httptest.Server, chan Event) {
	t.Helper()
	eventsCh := make(chan Event, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/events" {
			var ev Event
			if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
				select {
				case eventsCh <- ev:
				default:
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server, eventsCh
}

func nextEvent(t *testing.T, ch chan Event) Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("no event was sent to the backend")
		return Event{}
	}
}

func TestWatcherManagerLifecycle(t *testing.T) {
	invalidator := &recordingInvalidator{}
	bc := NewBackendClient(&Config{BackendURL: "http://127.0.0.1:1", AuthToken: "token"})

	wm, err := NewWatcherManager(&Config{Scope: []string{"host"}}, bc, invalidator)
	if err != nil {
		t.Fatalf("NewWatcherManager: %v", err)
	}
	if wm.dockerClient != nil || wm.k8sClient != nil {
		t.Fatalf("host-only scope should not create docker/k8s clients: %#v", wm)
	}
	if err := wm.StartAll(context.Background()); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	wm.StopAll()
	if len(wm.watchers) != 0 {
		t.Fatalf("watchers not cleared: %#v", wm.watchers)
	}

	// A docker-scoped manager constructs a client without contacting a daemon.
	t.Setenv("DOCKER_HOST", "")
	dockerWM, err := NewWatcherManager(&Config{Scope: []string{"docker"}}, bc, invalidator)
	if err != nil {
		t.Fatalf("NewWatcherManager (docker): %v", err)
	}
	if dockerWM.dockerClient == nil {
		t.Log("docker client was not initialized in this environment")
	}
}

func TestWatcherManagerStopAllCancels(t *testing.T) {
	var called []string
	var mu sync.Mutex
	wm := &WatcherManager{watchers: map[string]context.CancelFunc{
		"a": func() { mu.Lock(); called = append(called, "a"); mu.Unlock() },
		"b": func() { mu.Lock(); called = append(called, "b"); mu.Unlock() },
	}}
	wm.StopAll()
	mu.Lock()
	defer mu.Unlock()
	if len(called) != 2 || len(wm.watchers) != 0 {
		t.Fatalf("StopAll called %#v, watchers %#v", called, wm.watchers)
	}
}

func TestWatchersRequireClients(t *testing.T) {
	wm := &WatcherManager{watchers: make(map[string]context.CancelFunc)}
	ctx := context.Background()
	if err := wm.StartDockerWatcher(ctx); err == nil {
		t.Error("missing docker client should be an error")
	}
	if err := wm.StartKubernetesPodWatcher(ctx); err == nil {
		t.Error("missing kubernetes client should be an error")
	}
	if err := wm.StartKubernetesEventWatcher(ctx); err == nil {
		t.Error("missing kubernetes client should be an error")
	}
}

func TestHandleDockerEvent(t *testing.T) {
	server, eventsCh := newEventServer(t)
	bc := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	wm := &WatcherManager{backendClient: bc, cacheInvalidator: &recordingInvalidator{}}

	wm.handleDockerEvent(events.Message{
		Type:   "container",
		Action: "start",
		Time:   12345,
		Actor:  events.Actor{ID: "abc123", Attributes: map[string]string{"image": "nginx"}},
	})

	ev := nextEvent(t, eventsCh)
	if ev.Type != "docker.container.start" || ev.Source != "docker" {
		t.Fatalf("event type/source = %q/%q", ev.Type, ev.Source)
	}
	if !ev.Timestamp.Equal(time.Unix(12345, 0)) {
		t.Fatalf("timestamp = %v", ev.Timestamp)
	}
	if ev.Data["type"] != "container" || ev.Data["action"] != "start" {
		t.Fatalf("event data = %#v", ev.Data)
	}
}

func TestHandleKubernetesEventsAndWatchLoops(t *testing.T) {
	server, eventsCh := newEventServer(t)
	bc := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	invalidator := &recordingInvalidator{}
	wm := &WatcherManager{backendClient: bc, cacheInvalidator: invalidator}

	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nginx", Namespace: "default"}}
	wm.handleKubernetesPodEvent(watch.Event{Type: watch.Added, Object: pod})
	ev := nextEvent(t, eventsCh)
	if ev.Type != "kubernetes.pod.ADDED" || ev.Source != "kubernetes" || ev.Data["event_type"] != "ADDED" || ev.Data["object"] == nil {
		t.Fatalf("pod event = %#v", ev)
	}

	k8sEvent := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "evt", Namespace: "default"}, Reason: "Started"}
	wm.handleKubernetesEvent(watch.Event{Type: watch.Modified, Object: k8sEvent})
	ev = nextEvent(t, eventsCh)
	if ev.Type != "kubernetes.event.MODIFIED" || ev.Data["event_type"] != "MODIFIED" || ev.Data["object"] == nil {
		t.Fatalf("k8s event = %#v", ev)
	}

	got := invalidator.snapshot()
	if len(got) != 2 || got[0] != "pods:" || got[1] != "events:" {
		t.Fatalf("cache invalidations = %#v", got)
	}

	// watchPods / watchEvents forward events from a fake watcher and stop on
	// context cancellation.
	ctx, cancel := context.WithCancel(context.Background())
	podWatcher := watch.NewFake()
	podDone := make(chan struct{})
	go func() { wm.watchPods(ctx, podWatcher); close(podDone) }()
	podWatcher.Add(pod)
	podWatcher.Modify(pod)
	for i := 0; i < 2; i++ {
		ev := nextEvent(t, eventsCh)
		if ev.Type != "kubernetes.pod.ADDED" && ev.Type != "kubernetes.pod.MODIFIED" {
			t.Fatalf("unexpected pod event from watch loop: %#v", ev)
		}
	}

	eventWatcher := watch.NewFake()
	eventDone := make(chan struct{})
	go func() { wm.watchEvents(ctx, eventWatcher); close(eventDone) }()
	eventWatcher.Add(k8sEvent)
	if ev := nextEvent(t, eventsCh); ev.Type != "kubernetes.event.ADDED" {
		t.Fatalf("event watch loop gave %#v", ev)
	}

	// Closing the result channel also terminates the loops.
	podWatcher.Stop()
	eventWatcher.Stop()
	select {
	case <-podDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watchPods did not stop")
	}
	select {
	case <-eventDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watchEvents did not stop")
	}
	cancel()

	// A nil invalidator is tolerated.
	wm.cacheInvalidator = nil
	wm.handleKubernetesPodEvent(watch.Event{Type: watch.Deleted, Object: pod})
	_ = nextEvent(t, eventsCh)
	wm.handleKubernetesEvent(watch.Event{Type: watch.Deleted, Object: k8sEvent})
	_ = nextEvent(t, eventsCh)
}

func TestStartAllWithClients(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	dockerClient, err := dockerclient.NewClientWithOpts(
		dockerclient.WithAPIVersionNegotiation(),
		dockerclient.WithHost("unix:///nonexistent-infracanvas-test.sock"),
	)
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	k8sClient, err := kubernetes.NewForConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("kubernetes client: %v", err)
	}

	server, eventsCh := newEventServer(t)
	bc := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	wm := &WatcherManager{
		config:           &Config{Scope: []string{"docker", "kubernetes"}},
		backendClient:    bc,
		dockerClient:     dockerClient,
		k8sClient:        k8sClient,
		watchers:         make(map[string]context.CancelFunc),
		cacheInvalidator: &recordingInvalidator{},
	}

	// A cancelled context lets the watcher goroutines exit after their first
	// connection failure without contacting any real daemon or cluster.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := wm.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	if len(wm.watchers) != 3 {
		t.Fatalf("expected three watchers, got %#v", wm.watchers)
	}
	for name := range wm.watchers {
		if name != "docker-events" && name != "k8s-pods" && name != "k8s-events" {
			t.Fatalf("unexpected watcher %q", name)
		}
	}
	wm.StopAll()
	if len(wm.watchers) != 0 {
		t.Fatal("StopAll did not clear watchers")
	}
	_ = eventsCh
}

func TestNewWatcherManagerKubernetesScope(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "kubeconfig")
	config := `apiVersion: v1
kind: Config
clusters:
- cluster:
    server: http://127.0.0.1:1
  name: c
contexts:
- context:
    cluster: c
    user: u
  name: ctx
current-context: ctx
users:
- name: u
  user: {}
`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	bc := NewBackendClient(&Config{BackendURL: "http://127.0.0.1:1", AuthToken: "t"})
	wm, err := NewWatcherManager(&Config{Scope: []string{"kubernetes"}}, bc, &recordingInvalidator{})
	if err != nil || wm.k8sClient == nil {
		t.Fatalf("kubernetes-scoped manager: wm=%v err=%v", wm, err)
	}
}

func TestWatcherReconnectAndErrorPaths(t *testing.T) {
	// The fake API server returns a single watch event and closes the stream,
	// which drives watchPods/watchEvents to return and reconnect.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"ADDED","object":{"kind":"Pod","apiVersion":"v1","metadata":{"name":"p"}}}` + "\n"))
	}))
	defer api.Close()
	k8sClient, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}

	server, eventsCh := newEventServer(t)
	bc := NewBackendClient(&Config{BackendURL: server.URL, AuthToken: "token"})
	wm := &WatcherManager{
		backendClient:    bc,
		k8sClient:        k8sClient,
		watchers:         make(map[string]context.CancelFunc),
		cacheInvalidator: &recordingInvalidator{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := wm.StartKubernetesPodWatcher(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wm.StartKubernetesEventWatcher(ctx); err != nil {
		t.Fatal(err)
	}
	_ = nextEvent(t, eventsCh)
	_ = nextEvent(t, eventsCh)

	// A docker client with an unreachable socket triggers the read-error path.
	t.Setenv("DOCKER_HOST", "")
	dockerClient, err := dockerclient.NewClientWithOpts(
		dockerclient.WithAPIVersionNegotiation(),
		dockerclient.WithHost("unix:///nonexistent-infracanvas-test.sock"),
	)
	if err != nil {
		t.Fatal(err)
	}
	dockerWM := &WatcherManager{
		backendClient: bc,
		dockerClient:  dockerClient,
		watchers:      make(map[string]context.CancelFunc),
	}
	if err := dockerWM.StartDockerWatcher(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
}

func TestGetKubernetesClient(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	dir := t.TempDir()

	badPath := filepath.Join(dir, "bad-config")
	if err := os.WriteFile(badPath, []byte("this: [is: not: valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", badPath)
	if _, err := getKubernetesClient(); err == nil {
		t.Error("malformed kubeconfig should produce an error")
	}

	goodPath := filepath.Join(dir, "config")
	config := `apiVersion: v1
kind: Config
clusters:
- cluster:
    server: http://127.0.0.1:1
  name: test-cluster
contexts:
- context:
    cluster: test-cluster
    user: test-user
  name: test-context
current-context: test-context
users:
- name: test-user
  user: {}
`
	if err := os.WriteFile(goodPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", goodPath)
	client, err := getKubernetesClient()
	if err != nil || client == nil {
		t.Fatalf("valid kubeconfig: client=%v err=%v", client, err)
	}
}
