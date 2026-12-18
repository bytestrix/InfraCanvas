package lxd

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bytestrix/InfraCanvas/internal/models"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    &http.Request{},
	}
}

func newTestDiscovery(fn roundTripFunc) *Discovery {
	return &Discovery{client: &http.Client{Transport: fn}, socketPath: "/tmp/lxd-test.sock", runtime: "incus"}
}

func TestIsAvailable(t *testing.T) {
	tests := []struct {
		name string
		d    *Discovery
		fn   roundTripFunc
		want bool
	}{
		{name: "missing client", d: &Discovery{}, want: false},
		{name: "healthy daemon", d: newTestDiscovery(func(*http.Request) (*http.Response, error) { return response(http.StatusOK, `{}`), nil }), want: true},
		{name: "unexpected status", d: newTestDiscovery(func(*http.Request) (*http.Response, error) { return response(http.StatusUnauthorized, `{}`), nil }), want: false},
		{name: "transport failure", d: newTestDiscovery(func(*http.Request) (*http.Response, error) { return nil, errors.New("socket closed") }), want: false},
		{name: "empty socket path", d: &Discovery{client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(200, `{}`), nil })}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.d.IsAvailable(); got != tt.want {
				t.Fatalf("IsAvailable() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewDiscoverySelectsFirstUnixSocketAndSkipsRegularFiles(t *testing.T) {
	old := socketCandidates
	t.Cleanup(func() { socketCandidates = old })
	dir := t.TempDir()
	sock := filepath.Join(dir, "incus.socket")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	regular := filepath.Join(dir, "not-a-socket")
	if err := os.WriteFile(regular, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	socketCandidates = []struct{ path, runtime string }{{regular, "lxd"}, {sock, "incus"}, {sock, "later"}}
	d := NewDiscovery()
	if d.SocketPath() != sock || d.runtime != "incus" || d.HTTPClient() == nil {
		t.Fatalf("NewDiscovery selected unexpected candidate: path=%q runtime=%q client=%v", d.SocketPath(), d.runtime, d.HTTPClient())
	}
	socketCandidates = []struct{ path, runtime string }{{regular, "lxd"}}
	d = NewDiscovery()
	if d.HTTPClient() != nil || d.SocketPath() != "" || d.IsAvailable() {
		t.Fatalf("regular file must not be accepted as daemon socket: %#v", d)
	}
}

func TestDiscoverAllUnavailableAndResponseErrors(t *testing.T) {
	if runtime, containers, err := (&Discovery{}).DiscoverAll(); err == nil || runtime != nil || containers != nil {
		t.Fatalf("unavailable daemon should return nil values and error: runtime=%#v containers=%#v err=%v", runtime, containers, err)
	}
	tests := []struct {
		name string
		list *http.Response
		want string
	}{
		{name: "list status", list: response(http.StatusInternalServerError, "failure"), want: "status 500"},
		{name: "invalid json", list: response(http.StatusOK, "{"), want: "decode instances"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			d := newTestDiscovery(func(req *http.Request) (*http.Response, error) {
				calls++
				if strings.HasSuffix(req.URL.Path, "/1.0") {
					return response(http.StatusOK, `{}`), nil
				}
				return tt.list, nil
			})
			_, _, err := d.DiscoverAll()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("DiscoverAll() error = %v, want substring %q", err, tt.want)
			}
			if calls != 2 {
				t.Fatalf("expected availability and list requests, got %d", calls)
			}
		})
	}

	d := newTestDiscovery(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/1.0") {
			return response(http.StatusOK, `{}`), nil
		}
		return nil, errors.New("connection reset")
	})
	if _, _, err := d.DiscoverAll(); err == nil || !strings.Contains(err.Error(), "list instances") {
		t.Fatalf("expected list transport error, got %v", err)
	}
}

func TestDiscoverAllMapsRuntimeAndInstanceState(t *testing.T) {
	d := newTestDiscovery(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/1.0") {
			return response(http.StatusOK, `{}`), nil
		}
		return response(http.StatusOK, `{"metadata":[
			{"name":"web","status":"Running","type":"container","config":{"image.description":"Ubuntu web"},"state":{"memory":{"usage":4096},"network":{"eth0":{"counters":{"bytes_received":100,"bytes_sent":200}},"lo":{"counters":{"bytes_received":50,"bytes_sent":60}}}}},
			{"name":"db","status":"Stopped","config":{"image.os":"Ubuntu","image.release":"24.04"}}
		]}`), nil
	})
	runtime, containers, err := d.DiscoverAll()
	if err != nil {
		t.Fatalf("DiscoverAll() error: %v", err)
	}
	if runtime == nil || runtime.ID != "lxd-runtime" || runtime.RuntimeType != "incus" || runtime.SocketPath != d.socketPath || runtime.Labels["runtime"] != "incus" {
		t.Fatalf("runtime metadata incorrect: %#v", runtime)
	}
	if len(containers) != 2 {
		t.Fatalf("got %d containers, want 2", len(containers))
	}
	web := containers[0]
	if web.ID != "incus:web" || web.ContainerID != "web" || web.Type != models.EntityTypeContainer || web.State != "running" || web.Image != "Ubuntu web" || web.MemoryUsage != 4096 || web.NetworkRxBytes != 100 || web.NetworkTxBytes != 200 {
		t.Errorf("running instance mapping incorrect: %#v", web)
	}
	if web.Labels["runtime"] != "incus" || web.Labels["lxdType"] != "container" || web.Environment == nil {
		t.Errorf("runtime/type labels and empty environment should be set: %#v", web)
	}
	db := containers[1]
	if db.State != "stopped" || db.Image != "Ubuntu 24.04" || db.Labels["lxdType"] != "container" {
		t.Errorf("stopped instance/default type/image mapping incorrect: %#v", db)
	}
}
