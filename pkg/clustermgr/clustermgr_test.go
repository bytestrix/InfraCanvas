package clustermgr

import (
	"errors"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/bytestrix/InfraCanvas/pkg/runstate"
)

const testKubeconfig = `apiVersion: v1
kind: Config
current-context: dev
clusters:
- name: dev
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: dev
  context:
    cluster: dev
    user: dev
- name: other
  context:
    cluster: dev
    user: dev
users:
- name: dev
  user:
    token: abc
`

func stubPing(t *testing.T, err error) {
	t.Helper()
	orig := pingCluster
	pingCluster = func(*rest.Config) error { return err }
	t.Cleanup(func() { pingCluster = orig })
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())
	m := NewManager("ws://127.0.0.1:1", "tok", 30)
	t.Cleanup(func() {
		entries, _ := m.List()
		for _, e := range entries {
			_ = m.Remove(e.ID)
		}
	})
	return m
}

func TestParseContexts(t *testing.T) {
	ctxs, err := ParseContexts([]byte(testKubeconfig))
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxs) != 2 {
		t.Fatalf("want 2 contexts, got %d", len(ctxs))
	}
	for _, c := range ctxs {
		if c.ServerURL != "https://127.0.0.1:1" {
			t.Errorf("context %s: server %q", c.Name, c.ServerURL)
		}
		if c.Current != (c.Name == "dev") {
			t.Errorf("context %s: current=%v", c.Name, c.Current)
		}
	}
	if _, err := ParseContexts([]byte("not yaml: [")); err == nil {
		t.Error("expected error for invalid kubeconfig")
	}
}

func TestAddUnreachableClusterIsNotPersisted(t *testing.T) {
	m := newTestManager(t)
	stubPing(t, errors.New("connection refused"))

	if _, err := m.Add("", []byte(testKubeconfig), "dev", false); err == nil {
		t.Fatal("expected Add to fail for an unreachable cluster")
	}
	s, err := runstate.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Clusters) != 0 {
		t.Fatalf("unreachable cluster was persisted: %+v", s.Clusters)
	}
}

func TestAddSameContextTwiceUpdatesInPlace(t *testing.T) {
	m := newTestManager(t)
	stubPing(t, nil)

	first, err := m.Add("", []byte(testKubeconfig), "dev", false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Add("renamed", []byte(testKubeconfig), "dev", true)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("re-adding the same context created a new entry: %s vs %s", first.ID, second.ID)
	}

	entries, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 cluster, got %d", len(entries))
	}
	if entries[0].Name != "renamed" || !entries[0].ReadOnly {
		t.Errorf("entry not updated: %+v", entries[0])
	}

	// A different context on the same server is a different cluster entry.
	if _, err := m.Add("", []byte(testKubeconfig), "other", false); err != nil {
		t.Fatal(err)
	}
	entries, _ = m.List()
	if len(entries) != 2 {
		t.Fatalf("want 2 clusters, got %d", len(entries))
	}
}

func TestAddSameContextWithTrailingSlashServerURLUpdatesInPlace(t *testing.T) {
	m := newTestManager(t)
	stubPing(t, nil)

	first, err := m.Add("", []byte(testKubeconfig), "dev", false)
	if err != nil {
		t.Fatal(err)
	}
	// Same cluster and context, but the server URL is written with a
	// trailing slash. This is the same connection, not a new one.
	variant := []byte("apiVersion: v1\nkind: Config\ncurrent-context: dev\nclusters:\n- name: dev\n  cluster:\n    server: https://127.0.0.1:1/\ncontexts:\n- name: dev\n  context:\n    cluster: dev\n    user: dev\nusers:\n- name: dev\n  user:\n    token: test\n")
	second, err := m.Add("", variant, "dev", false)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("re-adding with a trailing-slash server URL created a new entry: %s vs %s", first.ID, second.ID)
	}
	entries, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 cluster, got %d", len(entries))
	}
}

func TestDedupeClustersKeepsMostRecent(t *testing.T) {
	clusters := []runstate.ClusterEntry{
		{ID: "old", ContextName: "kind-kind", ServerURL: "https://127.0.0.1:6443"},
		{ID: "other", ContextName: "prod", ServerURL: "https://example.com:6443"},
		{ID: "new", ContextName: "kind-kind", ServerURL: "https://127.0.0.1:6443/"},
	}
	kept, dropped := dedupeClusters(clusters)
	if len(kept) != 2 || len(dropped) != 1 {
		t.Fatalf("kept %d dropped %d, want 2 and 1", len(kept), len(dropped))
	}
	if kept[0].ID != "new" || dropped[0].ID != "old" {
		t.Fatalf("kept[0]=%s dropped[0]=%s, want new and old", kept[0].ID, dropped[0].ID)
	}
}
