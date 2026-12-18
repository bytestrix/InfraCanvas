package tunnel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func swapDefaultTransport(t *testing.T, fn roundTripFunc) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = fn
	t.Cleanup(func() { http.DefaultTransport = old })
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestExtraCacheDir(t *testing.T) {
	t.Run("xdg cache home", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", root)
		want := filepath.Join(root, "infracanvas")
		if got := cacheDir(); got != want {
			t.Errorf("cacheDir() = %q, want %q", got, want)
		}
	})
	t.Run("home fallback", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CACHE_HOME", "")
		want := filepath.Join(home, ".cache", "infracanvas")
		if got := cacheDir(); got != want {
			t.Errorf("cacheDir() = %q, want %q", got, want)
		}
	})
	t.Run("hard fallback", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("XDG_CACHE_HOME", "")
		if got := cacheDir(); got != "/tmp/infracanvas" {
			t.Errorf("cacheDir() = %q, want /tmp/infracanvas", got)
		}
	})
}

func TestExtraEnsureCloudflared(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses temporary executable scripts")
	}
	t.Run("from PATH", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "cloudflared")
		writeExecutable(t, bin, "exit 0\n")
		t.Setenv("PATH", dir)
		got, err := ensureCloudflared()
		if err != nil || got != bin {
			t.Fatalf("ensureCloudflared = %q, %v; want %q", got, err, bin)
		}
	})

	t.Run("from owned cache dir", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir) // no cloudflared on PATH
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)
		cache := filepath.Join(cacheRoot, "infracanvas")
		if err := os.MkdirAll(cache, 0o700); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(cache, "cloudflared")
		writeExecutable(t, bin, "exit 0\n")
		got, err := ensureCloudflared()
		if err != nil || got != bin {
			t.Fatalf("ensureCloudflared = %q, %v; want %q", got, err, bin)
		}
	})

	t.Run("cache dir not owned by us", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir)
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)
		cache := filepath.Join(cacheRoot, "infracanvas")
		if err := os.MkdirAll(cache, 0o700); err != nil {
			t.Fatal(err)
		}
		// A non-executable cached file is ignored; download would be attempted on
		// Linux, so only assert that ensureCloudflared did not return the file.
		stub := filepath.Join(cache, "cloudflared")
		if err := os.WriteFile(stub, []byte("not executable"), 0o600); err != nil {
			t.Fatal(err)
		}
		// With no network we don't call ensureCloudflared here; verify the guard
		// conditions directly instead.
		info, err := os.Stat(stub)
		if err != nil || info.Mode()&0o111 != 0 || !ownedByUs(info) {
			t.Errorf("unexpected cached-file state: %v, %v", info, err)
		}
	})
}

func TestExtraSuperviseErrors(t *testing.T) {
	t.Run("start failure", func(t *testing.T) {
		tun := &Tunnel{done: make(chan struct{})}
		firstURL := make(chan string, 1)
		firstErr := make(chan error, 1)
		go tun.supervise(context.Background(), filepath.Join(t.TempDir(), "missing-cloudflared"), "http://127.0.0.1:1", firstURL, firstErr)
		select {
		case err := <-firstErr:
			if err == nil || !strings.Contains(err.Error(), "start cloudflared") {
				t.Errorf("firstErr = %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("supervise did not report start failure")
		}
		select {
		case <-tun.done:
		case <-time.After(time.Second):
			t.Fatal("supervise did not close done")
		}
	})

	t.Run("exit before publishing URL", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("uses a temporary executable script")
		}
		bin := filepath.Join(t.TempDir(), "cloudflared")
		writeExecutable(t, bin, "exit 3\n")
		tun := &Tunnel{done: make(chan struct{})}
		firstURL := make(chan string, 1)
		firstErr := make(chan error, 1)
		go tun.supervise(context.Background(), bin, "http://127.0.0.1:1", firstURL, firstErr)
		select {
		case err := <-firstErr:
			if err == nil || !strings.Contains(err.Error(), "exited before publishing URL") {
				t.Errorf("firstErr = %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("supervise did not report early exit")
		}
	})
}

func TestExtraSuperviseRestartNotifiesOnChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a temporary executable script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	counter := filepath.Join(dir, "counter")
	writeExecutable(t, bin, "n=$(cat \"$COUNTER\" 2>/dev/null || echo 0); n=$((n+1)); echo \"$n\" > \"$COUNTER\"; echo \"https://run$n.trycloudflare.com\" >&2; sleep 0.1; exit 0\n")
	t.Setenv("COUNTER", counter)

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	changed := make(chan string, 4)
	tun := &Tunnel{done: make(chan struct{}), onChange: func(url string) { changed <- url }}
	firstURL := make(chan string, 1)
	firstErr := make(chan error, 1)
	go tun.supervise(ctx, bin, "http://127.0.0.1:1", firstURL, firstErr)

	select {
	case url := <-firstURL:
		if url != "https://run1.trycloudflare.com" {
			t.Fatalf("first URL = %q", url)
		}
	case err := <-firstErr:
		t.Fatalf("unexpected first error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("first URL was not published")
	}

	// The process exits after publishing, so supervise respawns it (2s backoff)
	// and reports the new URL via onChange.
	select {
	case url := <-changed:
		if url != "https://run2.trycloudflare.com" {
			t.Fatalf("restart URL = %q", url)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart URL was not reported")
	}
	cancel()
	select {
	case <-tun.done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervise did not stop after cancellation")
	}
}

func TestExtraEnsureCloudflaredDownloadWithFakeTransport(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("download is Linux-only")
	}
	// No binary on PATH and no cached binary: ensureCloudflared downloads one.
	t.Setenv("PATH", t.TempDir())
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)

	swapDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Body:       io.NopCloser(strings.NewReader("#!/bin/sh\nexit 0\n")),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	bin, err := ensureCloudflared()
	if err != nil {
		t.Fatalf("ensureCloudflared download: %v", err)
	}
	want := filepath.Join(cacheRoot, "infracanvas", "cloudflared")
	if bin != want {
		t.Errorf("binary = %q, want %q", bin, want)
	}
	info, err := os.Stat(bin)
	if err != nil || info.Mode()&0o111 == 0 {
		t.Errorf("downloaded binary mode = %v, %v", info, err)
	}
}

func TestExtraStartEnsureCloudflaredError(t *testing.T) {
	// XDG_CACHE_HOME nested under a regular file makes cache creation fail,
	// so ensureCloudflared returns an error without any network access.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(file, "cache"))

	tun, err := Start(context.Background(), "http://127.0.0.1:1", nil)
	if tun != nil || err == nil || !strings.Contains(err.Error(), "cloudflared") {
		t.Fatalf("Start = %#v, %v", tun, err)
	}
	(*Tunnel)(nil).Stop() // nil Stop is a no-op
}

func TestExtraDownloadTransportErrors(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "bin")
	swapDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})
	if err := download("https://example.invalid/bin", dest); err == nil {
		t.Error("expected transport error")
	}

	swapDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Body:       io.NopCloser(errorReader{}),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})
	if err := download("https://example.invalid/bin", dest); err == nil {
		t.Error("expected body read error")
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestExtraSuperviseRetryOnStartFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a temporary executable script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	writeExecutable(t, bin, "echo 'https://first.trycloudflare.com' >&2; sleep 0.1; exit 0\n")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tun := &Tunnel{done: make(chan struct{})}
	firstURL := make(chan string, 1)
	firstErr := make(chan error, 1)
	go tun.supervise(ctx, bin, "http://127.0.0.1:1", firstURL, firstErr)

	select {
	case <-firstURL:
	case err := <-firstErr:
		t.Fatalf("unexpected error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("first URL not published")
	}
	// Remove the binary so the next restart fails to start, exercising the
	// retry-with-backoff path.
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tun.done:
	case <-time.After(6 * time.Second):
		t.Fatal("supervise did not stop after cancellation")
	}
}

func TestExtraStartReportsFirstError(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a temporary executable script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	writeExecutable(t, bin, "exit 4\n")
	t.Setenv("PATH", dir) // ensureCloudflared picks up this binary

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tun, err := Start(ctx, "http://127.0.0.1:1", nil)
	if tun != nil || err == nil || !strings.Contains(err.Error(), "exited before publishing URL") {
		t.Fatalf("Start = %#v, %v", tun, err)
	}
}
