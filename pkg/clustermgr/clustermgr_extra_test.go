package clustermgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bytestrix/InfraCanvas/pkg/runstate"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func loadKubeconfigForTest(data []byte) (*clientcmdapi.Config, error) {
	return clientcmd.Load(data)
}

func previewKubeconfig(t *testing.T, serverURL string) []byte {
	t.Helper()
	return []byte(`apiVersion: v1
kind: Config
current-context: preview
clusters:
- name: preview
  cluster:
    server: ` + serverURL + `
contexts:
- name: preview
  context:
    cluster: preview
    user: preview
users:
- name: preview
  user:
    token: fake
`)
}

func fakeAccessReviewServer(allowed map[string]bool) *httptest.Server {
	type attributes struct {
		Verb        string `json:"verb"`
		Group       string `json:"group"`
		Resource    string `json:"resource"`
		Subresource string `json:"subresource"`
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Spec struct {
				ResourceAttributes attributes `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		a := body.Spec.ResourceAttributes
		key := a.Verb + "|" + a.Group + "|" + a.Resource + "|" + a.Subresource
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "authorization.k8s.io/v1",
			"kind":       "SelfSubjectAccessReview",
			"status":     map[string]any{"allowed": allowed[key]},
		})
	}))
}

func TestExtraPreviewPermissions(t *testing.T) {
	t.Run("all capabilities allowed", func(t *testing.T) {
		all := map[string]bool{
			"list||pods|":                    true,
			"list|apps|deployments|":         true,
			"list||secrets|":                 true,
			"create||pods|exec":              true,
			"delete||pods|":                  true,
			"patch|apps|deployments|":        true,
		}
		srv := fakeAccessReviewServer(all)
		defer srv.Close()

		got, err := PreviewPermissions(previewKubeconfig(t, srv.URL), "")
		if err != nil {
			t.Fatal(err)
		}
		if !got.CanView || !got.CanViewSecrets || !got.CanExec || !got.CanRestartOrKill || !got.CanScaleOrEdit {
			t.Errorf("expected all capabilities, got %+v", got)
		}
		if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "Secret") {
			t.Errorf("expected only the secrets warning, got %v", got.Warnings)
		}
	})

	t.Run("nothing allowed", func(t *testing.T) {
		srv := fakeAccessReviewServer(map[string]bool{})
		defer srv.Close()

		got, err := PreviewPermissions(previewKubeconfig(t, srv.URL), "preview")
		if err != nil {
			t.Fatal(err)
		}
		if got.CanView || got.CanViewSecrets || got.CanExec || got.CanRestartOrKill || got.CanScaleOrEdit {
			t.Errorf("expected no capabilities, got %+v", got)
		}
		if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "little or nothing") {
			t.Errorf("expected view warning, got %v", got.Warnings)
		}
	})

	t.Run("partial capabilities via fallback verbs", func(t *testing.T) {
		// CanView via deployments (pods list denied); secrets via get; scale via update.
		srv := fakeAccessReviewServer(map[string]bool{
			"list|apps|deployments|":  true,
			"get||secrets|":           true,
			"create||pods|exec":       true,
			"update|apps|deployments|": true,
		})
		defer srv.Close()

		got, err := PreviewPermissions(previewKubeconfig(t, srv.URL), "preview")
		if err != nil {
			t.Fatal(err)
		}
		if !got.CanView || !got.CanViewSecrets || !got.CanExec || got.CanRestartOrKill || !got.CanScaleOrEdit {
			t.Errorf("unexpected preview: %+v", got)
		}
		if len(got.Warnings) != 1 {
			t.Errorf("expected only secret warning, got %v", got.Warnings)
		}
	})

	t.Run("invalid inputs", func(t *testing.T) {
		if _, err := PreviewPermissions([]byte("not yaml: ["), ""); err == nil || !strings.Contains(err.Error(), "invalid kubeconfig") {
			t.Errorf("invalid kubeconfig error = %v", err)
		}
		if _, err := PreviewPermissions(previewKubeconfig(t, "http://127.0.0.1:1"), "missing-context"); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("missing context error = %v", err)
		}
		noContexts := []byte("apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n")
		if _, err := PreviewPermissions(noContexts, ""); err == nil {
			t.Error("expected error for kubeconfig with no contexts")
		}
	})
}

func TestExtraRestConfigForContextAndParseContexts(t *testing.T) {
	cfgBytes := []byte(testKubeconfig)
	if _, err := ParseContexts([]byte("apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n")); err == nil || !strings.Contains(err.Error(), "no contexts") {
		t.Errorf("ParseContexts(no contexts) = %v", err)
	}

	// Direct helper coverage for missing contexts.
	loaded, err := loadKubeconfigForTest(cfgBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restConfigForContext(loaded, "does-not-exist"); err == nil {
		t.Error("expected error for missing context")
	}
	restCfg, err := restConfigForContext(loaded, "dev")
	if err != nil || restCfg == nil || restCfg.Host != "https://127.0.0.1:1" {
		t.Errorf("restConfigForContext = %+v, %v", restCfg, err)
	}
}

func seedClusters(t *testing.T) {
	t.Helper()
	t.Setenv("INFRACANVAS_STATE_DIR", t.TempDir())
	added := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := runstate.Update(func(s *runstate.State) {
		s.Clusters = []runstate.ClusterEntry{
			{ID: "id-a", Name: "alpha", ContextName: "ctx-a", ServerURL: "https://a", KubeconfigPath: filepath.Join(t.TempDir(), "a"), AddedAt: added},
			{ID: "id-b", Name: "beta", ContextName: "ctx-b", ServerURL: "https://b", KubeconfigPath: filepath.Join(t.TempDir(), "b"), AddedAt: added, ReadOnly: true},
		}
		s.Token = "token"
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExtraManagerReadOnlyAndRename(t *testing.T) {
	seedClusters(t)
	m := NewManager("ws://127.0.0.1:1", "tok", 30)

	if m.IsReadOnly("id-a") {
		t.Error("id-a should not be read-only")
	}
	if !m.IsReadOnly("id-b") {
		t.Error("id-b should be read-only")
	}
	if m.IsReadOnly("missing") {
		t.Error("unknown IDs report false")
	}

	t.Run("set read only", func(t *testing.T) {
		entry, err := m.SetReadOnly("id-a", true)
		if err != nil || entry.ID != "id-a" || !entry.ReadOnly {
			t.Fatalf("SetReadOnly = %+v, %v", entry, err)
		}
		if !m.IsReadOnly("id-a") {
			t.Error("state not updated")
		}
		entry, err = m.SetReadOnly("id-a", false)
		if err != nil || entry.ReadOnly {
			t.Fatalf("SetReadOnly(false) = %+v, %v", entry, err)
		}
		if m.IsReadOnly("id-a") {
			t.Error("flag not cleared")
		}
		if _, err := m.SetReadOnly("missing", true); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("SetReadOnly(missing) = %v", err)
		}
		s, err := runstate.Read()
		if err != nil {
			t.Fatal(err)
		}
		if s.Token != "token" {
			t.Error("unrelated state must be preserved")
		}
	})

	t.Run("rename", func(t *testing.T) {
		entry, err := m.Rename("id-a", "  new name  ")
		if err != nil || entry.Name != "new name" {
			t.Fatalf("Rename = %+v, %v", entry, err)
		}
		s, _ := runstate.Read()
		if s.Clusters[0].Name != "new name" {
			t.Errorf("persisted name = %q", s.Clusters[0].Name)
		}
		if _, err := m.Rename("id-a", "   "); err == nil || !strings.Contains(err.Error(), "cannot be empty") {
			t.Errorf("Rename(blank) = %v", err)
		}
		if _, err := m.Rename("missing", "x"); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("Rename(missing) = %v", err)
		}
	})
}

func TestExtraManagerListOnlineStatus(t *testing.T) {
	seedClusters(t)
	m := NewManager("ws://127.0.0.1:1", "tok", 30)

	entries, err := m.List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("List = %+v, %v", entries, err)
	}
	for _, e := range entries {
		if e.Online {
			t.Errorf("cluster %s without running agent should be offline", e.ID)
		}
	}

	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.mu.Lock()
	m.cancels["id-a"] = cancel
	m.cancels["id-b"] = cancel
	m.lastError["id-a"] = nil
	m.lastError["id-b"] = errors.New("last discovery failed")
	m.mu.Unlock()

	entries, err = m.List()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Entry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	if !byID["id-a"].Online {
		t.Error("cluster with running agent and no error should be online")
	}
	if byID["id-b"].Online {
		t.Error("cluster with last error should be offline")
	}
}

func TestExtraManagerLoadPersistedAndRemove(t *testing.T) {
	seedClusters(t)
	m := NewManager("ws://127.0.0.1:1", "tok", 30)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m.LoadPersisted(ctx)
	if m.rootCtx != ctx {
		t.Error("LoadPersisted did not store the root context")
	}
	// The seeded kubeconfig paths do not exist; agents exit quickly without panicking.
	entries, err := m.List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("List after LoadPersisted = %+v, %v", entries, err)
	}

	if err := m.Remove("id-a"); err != nil {
		t.Fatal(err)
	}
	entries, _ = m.List()
	if len(entries) != 1 || entries[0].ID != "id-b" {
		t.Fatalf("after Remove: %+v", entries)
	}
	if err := m.Remove("id-b"); err != nil {
		t.Fatal(err)
	}
	entries, _ = m.List()
	if len(entries) != 0 {
		t.Fatalf("expected empty list, got %+v", entries)
	}
	// Removing an unknown ID is harmless.
	if err := m.Remove("missing"); err != nil {
		t.Fatal(err)
	}
}

func TestExtraManagerAddNameDefaultAndPersist(t *testing.T) {
	m := newTestManager(t)
	stubPing(t, nil)

	entry, err := m.Add("", []byte(testKubeconfig), "dev", true)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != "dev" || !entry.ReadOnly || entry.ServerURL != "https://127.0.0.1:1" {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	if len(entry.ID) != 16 {
		t.Errorf("randomID = %q, want 16 hex chars", entry.ID)
	}
	if _, err := os.Stat(entry.KubeconfigPath); err != nil {
		t.Fatalf("kubeconfig not persisted: %v", err)
	}
	info, err := os.Stat(entry.KubeconfigPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("kubeconfig permissions = %v, %v", info, err)
	}
	s, err := runstate.Read()
	if err != nil || len(s.Clusters) != 1 {
		t.Fatalf("state = %+v, %v", s, err)
	}

	if _, err := m.Add("named", []byte(testKubeconfig), "missing-context", false); err == nil {
		t.Error("Add with missing context should fail")
	}
	if _, err := m.Add("named", []byte("not yaml: ["), "dev", false); err == nil || !strings.Contains(err.Error(), "invalid kubeconfig") {
		t.Errorf("Add with invalid kubeconfig = %v", err)
	}
}

func TestExtraStartAgentBadKubeconfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", dir)
	m := NewManager("ws://127.0.0.1:1", "tok", 30)

	invalidPath := filepath.Join(dir, "invalid.kubeconfig")
	if err := os.WriteFile(invalidPath, []byte("not yaml: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(dir, "valid.kubeconfig")
	if err := os.WriteFile(validPath, []byte(testKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.startAgent(ctx, runstate.ClusterEntry{ID: "bad-yaml", Name: "bad", ContextName: "dev", KubeconfigPath: invalidPath})
	m.startAgent(ctx, runstate.ClusterEntry{ID: "bad-context", Name: "bad", ContextName: "missing", KubeconfigPath: validPath})
	// Give the goroutines a chance to parse and log before the parent is cancelled.
	time.Sleep(20 * time.Millisecond)

	if len(m.cancels) != 2 {
		t.Errorf("expected two registered cancels, got %d", len(m.cancels))
	}
}

func TestExtraRandomIDUnique(t *testing.T) {
	a, b := randomID(), randomID()
	if a == b || len(a) != 16 || len(b) != 16 {
		t.Errorf("randomID values = %q, %q", a, b)
	}
}
