package tunnel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTunnelStateAndBackoff(t *testing.T) {
	var updates []string
	tun := &Tunnel{done: make(chan struct{}), cancel: func() {}, onChange: func(value string) { updates = append(updates, value) }}
	if tun.URL() != "" || (*Tunnel)(nil).URL() != "" || (*Tunnel)(nil).Wait() != nil {
		t.Fatal("new or nil tunnel should expose empty URL and nil wait error")
	}
	tun.set("https://first.trycloudflare.com")
	tun.set("https://first.trycloudflare.com") // same URL must not notify twice
	tun.set("https://second.trycloudflare.com")
	if tun.URL() != "https://second.trycloudflare.com" || len(updates) != 2 {
		t.Fatalf("URL/callback state incorrect: url=%q updates=%v", tun.URL(), updates)
	}
	if got := nextBackoff(2*time.Second, 30*time.Second); got != 4*time.Second {
		t.Fatalf("nextBackoff() = %s, want 4s", got)
	}
	if got := nextBackoff(20*time.Second, 30*time.Second); got != 30*time.Second {
		t.Fatalf("nextBackoff() should cap at maximum, got %s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(ctx, time.Hour) {
		t.Fatal("sleepCtx should stop when context is canceled")
	}
	if !sleepCtx(context.Background(), time.Millisecond) {
		t.Fatal("sleepCtx should report timer completion")
	}
	close(tun.done)
	if err := tun.Wait(); err != nil {
		t.Fatal(err)
	}
	tun.Stop()
}

func TestScanForURL(t *testing.T) {
	input := "starting cloudflared\nINF | https://alpha.trycloudflare.com connected\nhttps://beta.trycloudflare.com\n"
	ch := make(chan string, 1)
	scanForURL(strings.NewReader(input), ch)
	if got := <-ch; got != "https://alpha.trycloudflare.com" {
		t.Fatalf("first published URL = %q", got)
	}
	select {
	case got := <-ch:
		t.Fatalf("scanner should not block or overwrite first URL, got %q", got)
	default:
	}
	if trycloudflareRE.MatchString("https://example.com") {
		t.Fatal("ordinary public URL must not be mistaken for a Quick Tunnel")
	}
}

func TestEnsureOwnCacheDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "new-private-cache")
	if err := ensureOwnCacheDir(missing); err != nil {
		t.Fatalf("create cache dir: %v", err)
	}
	info, err := os.Stat(missing)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("new cache permissions = %o, want 700", info.Mode().Perm())
	}
	if err := os.Chmod(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureOwnCacheDir(missing); err != nil {
		t.Fatalf("secure existing owned cache dir: %v", err)
	}
	info, err = os.Stat(missing)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("existing cache mode = %v, err=%v; want 700", info, err)
	}
	if !ownedByUs(info) {
		t.Fatal("temporary cache should be owned by this test process")
	}
}

func TestDownload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, "binary payload")
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "cloudflared")
	if err := download(server.URL+"/binary", dest); err != nil {
		t.Fatalf("download success response: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "binary payload" {
		t.Fatalf("downloaded bytes = %q, err=%v", data, err)
	}
	info, err := os.Stat(dest)
	if err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("downloaded binary mode = %v, err=%v; want executable", info, err)
	}
	if err := download(server.URL+"/missing", dest); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected HTTP 404 error, got %v", err)
	}
	if err := download(server.URL+"/binary", filepath.Join(t.TempDir(), "no", "such", "dir", "file")); err == nil {
		t.Fatal("expected error opening destination in missing directory")
	}
}

func TestStartPublishesQuickTunnelURLAndStopsChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a temporary executable script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	script := "#!/bin/sh\necho 'INF | https://test-tunnel.trycloudflare.com is ready' >&2\nexec sleep 60\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed := make(chan string, 1)
	tun, err := Start(ctx, "http://127.0.0.1:7777", func(url string) { changed <- url })
	if err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	if got := tun.URL(); got != "https://test-tunnel.trycloudflare.com" {
		t.Fatalf("published URL = %q", got)
	}
	select {
	case got := <-changed:
		if got != tun.URL() {
			t.Fatalf("callback URL = %q, current URL = %q", got, tun.URL())
		}
	case <-time.After(time.Second):
		t.Fatal("initial URL should be published through the callback")
	}
	tun.Stop()
}

func TestStartCanceledContext(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a temporary executable script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tun, err := Start(ctx, "http://127.0.0.1:7777", nil); err == nil || tun != nil {
		t.Fatalf("Start with canceled context = (%#v, %v), want context error", tun, err)
	}
}
