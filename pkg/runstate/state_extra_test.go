package runstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtraDirResolutionOrder(t *testing.T) {
	t.Run("infracanvas env wins over state directory", func(t *testing.T) {
		t.Setenv("INFRACANVAS_STATE_DIR", "/first")
		t.Setenv("STATE_DIRECTORY", "/second")
		if got := Dir(); got != "/first" {
			t.Errorf("Dir() = %q, want /first", got)
		}
		if got := Path(); got != filepath.Join("/first", "state.json") {
			t.Errorf("Path() = %q", got)
		}
	})

	t.Run("state directory used when infracanvas env empty", func(t *testing.T) {
		t.Setenv("INFRACANVAS_STATE_DIR", "")
		t.Setenv("STATE_DIRECTORY", "/systemd/state")
		if got := Dir(); got != "/systemd/state" {
			t.Errorf("Dir() = %q, want /systemd/state", got)
		}
	})

	t.Run("falls back through system dir or user cache dir", func(t *testing.T) {
		t.Setenv("INFRACANVAS_STATE_DIR", "")
		t.Setenv("STATE_DIRECTORY", "")
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)
		wantCache := filepath.Join(cacheRoot, "infracanvas")
		got := Dir()
		// /var/lib/infracanvas may exist on the test host; either fallback is valid.
		if got != wantCache && got != "/var/lib/infracanvas" {
			t.Errorf("Dir() = %q, want %q or /var/lib/infracanvas", got, wantCache)
		}
	})
}

func TestExtraReadVariants(t *testing.T) {
	t.Run("empty file yields zero state", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("INFRACANVAS_STATE_DIR", dir)
		if err := os.WriteFile(Path(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Read()
		if err != nil || !s.UpdatedAt.IsZero() || len(s.Clusters) != 0 {
			t.Fatalf("Read(empty) = %+v, %v", s, err)
		}
	})

	t.Run("invalid JSON returns parse error", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("INFRACANVAS_STATE_DIR", dir)
		if err := os.WriteFile(Path(), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Read()
		if err == nil || !strings.Contains(err.Error(), "parse state") {
			t.Fatalf("expected parse error, got %v", err)
		}
	})

	t.Run("read error other than not-exist is returned", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("INFRACANVAS_STATE_DIR", dir)
		// A directory at the state-file path makes ReadFile fail with EISDIR.
		if err := os.Mkdir(Path(), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(); err == nil {
			t.Fatal("expected an error reading a directory as the state file")
		}
	})

	t.Run("round trip of all fields", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("INFRACANVAS_STATE_DIR", dir)
		when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		want := State{
			TunnelURL:  "https://x.trycloudflare.com",
			Port:       7777,
			Token:      "ui-token",
			AgentToken: "agent-secret",
			Clusters: []ClusterEntry{{
				ID: "abc", Name: "dev", ContextName: "dev", ServerURL: "https://k8s",
				KubeconfigPath: "/tmp/dev.kubeconfig", AddedAt: when, ReadOnly: true,
			}},
			UpdatedAt: when,
		}
		if err := Update(func(s *State) { *s = want }); err != nil {
			t.Fatal(err)
		}
		got, err := Read()
		if err != nil {
			t.Fatal(err)
		}
		if got.TunnelURL != want.TunnelURL || got.Port != want.Port || got.Token != want.Token ||
			got.AgentToken != want.AgentToken || len(got.Clusters) != 1 || got.Clusters[0] != want.Clusters[0] {
			t.Fatalf("round trip mismatch: %+v", got)
		}
		if got.UpdatedAt.Before(when) {
			t.Errorf("UpdatedAt not refreshed: %v", got.UpdatedAt)
		}
	})
}

func TestExtraUpdateWriteError(t *testing.T) {
	// Point the state "directory" at a regular file so MkdirAll fails.
	base := t.TempDir()
	file := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFRACANVAS_STATE_DIR", file)
	if err := Update(func(s *State) { s.Port = 1 }); err == nil {
		t.Fatal("expected Update to fail when state dir is a file")
	}
}

func TestExtraUpdateRenameError(t *testing.T) {
	// An existing directory at the state-file path makes the atomic rename fail.
	dir := t.TempDir()
	t.Setenv("INFRACANVAS_STATE_DIR", dir)
	if err := os.Mkdir(Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Update(func(s *State) { s.Port = 1 }); err == nil {
		t.Fatal("expected Update to fail when rename target is a directory")
	}
}
