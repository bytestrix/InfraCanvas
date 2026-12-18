package actions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
)

const fakeDockerVersion = "1.47"

type fakeDockerAPI struct {
	mu       sync.Mutex
	requests []string

	failCreate bool
	failStart  bool
}

func (f *fakeDockerAPI) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
}

func (f *fakeDockerAPI) saw(method, pathContains string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, req := range f.requests {
		if strings.HasPrefix(req, method+" ") && strings.Contains(req, pathContains) {
			return true
		}
	}
	return false
}

func writeDockerJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeDockerError(w http.ResponseWriter, status int, msg string) {
	writeDockerJSON(w, status, map[string]string{"message": msg})
}

func (f *fakeDockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	p := strings.TrimPrefix(r.URL.Path, "/v"+fakeDockerVersion)

	switch {
	case strings.HasSuffix(p, "/restart"):
		if strings.Contains(p, "/restartfail/") {
			writeDockerError(w, http.StatusInternalServerError, "restart failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(p, "/stop"):
		if strings.Contains(p, "/stopfail/") {
			writeDockerError(w, http.StatusInternalServerError, "stop failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.Contains(p, "/exec") && strings.HasSuffix(p, "/start") && r.Method == http.MethodPost:
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijacker", http.StatusInternalServerError)
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufrw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		_ = bufrw.Flush()
		_, _ = bufrw.WriteString("exec output")
		_ = bufrw.Flush()
	case strings.HasSuffix(p, "/start"):
		if strings.Contains(p, "/startfail/") || (f.failStart && strings.Contains(p, "/newcontainer1234567890")) {
			writeDockerError(w, http.StatusInternalServerError, "start failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case p == "/images/create":
		_, _ = io.WriteString(w, "{\"status\":\"pull complete\"}\n")
	case p == "/images/prune":
		writeDockerJSON(w, http.StatusOK, image.PruneReport{ImagesDeleted: []image.DeleteResponse{{Untagged: "old:1"}}, SpaceReclaimed: 1234})
	case strings.HasPrefix(p, "/images/") && r.Method == http.MethodDelete:
		if strings.Contains(p, "removefail") {
			writeDockerError(w, http.StatusInternalServerError, "remove failed")
			return
		}
		writeDockerJSON(w, http.StatusOK, []image.DeleteResponse{{Deleted: "img"}})
	case strings.HasSuffix(p, "/exec") && r.Method == http.MethodPost:
		if strings.Contains(p, "execfail") {
			writeDockerError(w, http.StatusInternalServerError, "exec create failed")
			return
		}
		var opts container.ExecOptions
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
			writeDockerError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !opts.AttachStdin || !opts.AttachStdout || !opts.Tty || len(opts.Env) == 0 {
			writeDockerError(w, http.StatusBadRequest, "invalid exec options")
			return
		}
		writeDockerJSON(w, http.StatusOK, container.ExecCreateResponse{ID: "exec-123"})
	case strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/resize"):
		if strings.Contains(p, "resizefail") {
			writeDockerError(w, http.StatusInternalServerError, "resize failed")
			return
		}
		if r.URL.Query().Get("h") == "" || r.URL.Query().Get("w") == "" {
			writeDockerError(w, http.StatusBadRequest, "missing dimensions")
			return
		}
		w.WriteHeader(http.StatusOK)
	case p == "/containers/create":
		if f.failCreate {
			writeDockerError(w, http.StatusInternalServerError, "create failed")
			return
		}
		writeDockerJSON(w, http.StatusCreated, container.CreateResponse{ID: "newcontainer1234567890abcdef"})
	case strings.Contains(p, "/logs"):
		if strings.Contains(p, "logsfail") {
			writeDockerError(w, http.StatusInternalServerError, "logs failed")
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "container log line\n")
	case strings.HasSuffix(p, "/json") && strings.Contains(p, "/containers/"):
		if strings.Contains(p, "inspectfail") {
			writeDockerError(w, http.StatusNotFound, "no such container")
			return
		}
		inspect := container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{
				Name:       "/mycontainer",
				HostConfig: &container.HostConfig{},
			},
			Config:          &container.Config{Image: "old:1"},
			NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{}},
		}
		writeDockerJSON(w, http.StatusOK, inspect)
	case strings.Contains(p, "/rename"):
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
		w.WriteHeader(http.StatusNoContent)
	default:
		writeDockerError(w, http.StatusNotFound, "unexpected path "+p)
	}
}

func newFakeDockerExecutor(t *testing.T, api *fakeDockerAPI) *DockerExecutor {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")
	cli, err := client.NewClientWithOpts(
		client.WithHost("tcp://"+host),
		client.WithVersion(fakeDockerVersion),
	)
	if err != nil {
		t.Fatalf("create docker client: %v", err)
	}
	return &DockerExecutor{client: cli}
}

func TestDockerValidateAction(t *testing.T) {
	d := &DockerExecutor{}
	if err := d.ValidateAction(&Action{Target: ActionTarget{EntityID: "c"}}); err != nil {
		t.Fatalf("ValidateAction() error = %v", err)
	}
	if err := d.ValidateAction(&Action{}); err == nil {
		t.Fatal("expected error for empty entity ID")
	}
}

func TestDockerExecuteActionTableDriven(t *testing.T) {
	api := &fakeDockerAPI{}
	d := newFakeDockerExecutor(t, api)
	ctx := context.Background()

	tests := []struct {
		name    string
		action  *Action
		wantOK  bool
		wantMsg string
		wantErr bool
	}{
		{name: "restart", action: &Action{Type: ActionRestartContainer, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully restarted container web"},
		{name: "restart failure", action: &Action{Type: ActionRestartContainer, Target: ActionTarget{EntityID: "restartfail"}}, wantMsg: "Failed to restart container restartfail", wantErr: true},
		{name: "stop", action: &Action{Type: ActionStopContainer, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully stopped container web"},
		{name: "stop failure", action: &Action{Type: ActionStopContainer, Target: ActionTarget{EntityID: "stopfail"}}, wantMsg: "Failed to stop container stopfail", wantErr: true},
		{name: "start", action: &Action{Type: ActionStartContainer, Target: ActionTarget{EntityID: "web"}}, wantOK: true, wantMsg: "Successfully started container web"},
		{name: "start failure", action: &Action{Type: ActionStartContainer, Target: ActionTarget{EntityID: "startfail"}}, wantMsg: "Failed to start container startfail", wantErr: true},
		{name: "pull", action: &Action{Type: ActionDockerPullImage, Parameters: map[string]string{"image": "nginx:1.25"}}, wantOK: true, wantMsg: "Pulled nginx:1.25"},
		{name: "pull missing image", action: &Action{Type: ActionDockerPullImage}, wantMsg: "image reference is required", wantErr: true},
		{name: "remove image", action: &Action{Type: ActionDockerRemoveImage, Target: ActionTarget{EntityID: "img"}}, wantOK: true, wantMsg: "Removed image img"},
		{name: "remove image failure", action: &Action{Type: ActionDockerRemoveImage, Target: ActionTarget{EntityID: "removefail"}}, wantMsg: "Failed to remove image removefail", wantErr: true},
		{name: "update image missing", action: &Action{Type: ActionDockerUpdateImage, Target: ActionTarget{EntityID: "web"}}, wantMsg: "new image is required", wantErr: true},
		{name: "unsupported", action: &Action{Type: ActionType("nope")}, wantMsg: "Unsupported action type", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := d.ExecuteAction(ctx, tt.action)
			if r == nil {
				t.Fatalf("ExecuteAction() result nil, err %v", err)
			}
			if (err != nil) != tt.wantErr || r.Success != tt.wantOK || r.Message != tt.wantMsg {
				t.Fatalf("ExecuteAction() = (%#v, %v); want success=%v msg=%q err=%v", r, err, tt.wantOK, tt.wantMsg, tt.wantErr)
			}
			if r.StartTime.After(r.EndTime) {
				t.Errorf("bad timestamps: %#v", r)
			}
		})
	}
}

func TestDockerUpdateContainerImage(t *testing.T) {
	for _, tt := range []struct {
		name         string
		failCreate   bool
		failStart    bool
		inspectID    string
		wantOK       bool
		wantMsg      string
		wantErr      bool
	}{
		{name: "success", inspectID: "web", wantOK: true, wantMsg: "Container updated to new:2"},
		{name: "inspect failure", inspectID: "inspectfail", wantMsg: "Failed to inspect container", wantErr: true},
		{name: "create failure rolls back", inspectID: "web", failCreate: true, wantMsg: "Failed to create updated container (rolled back)", wantErr: true},
		{name: "start failure rolls back", inspectID: "web", failStart: true, wantMsg: "Failed to start updated container (rolled back)", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeDockerAPI{failCreate: tt.failCreate, failStart: tt.failStart}
			d := newFakeDockerExecutor(t, api)
			r, err := d.updateContainerImage(context.Background(), tt.inspectID, "new:2", time.Now())
			if (err != nil) != tt.wantErr || r.Success != tt.wantOK || r.Message != tt.wantMsg {
				t.Fatalf("updateContainerImage() = (%#v, %v)", r, err)
			}
			if tt.wantOK {
				if r.Details["new_image"] != "new:2" || r.Details["old_image"] == nil {
					t.Errorf("details = %#v", r.Details)
				}
				if r.Details["new_container_id"] != "newcontainer" {
					t.Errorf("new id = %v", r.Details["new_container_id"])
				}
			}
			if tt.name != "inspect failure" {
				if !api.saw(http.MethodPost, "/images/create") {
					t.Error("expected image pull")
				}
				if !api.saw(http.MethodPost, "/web/rename") {
					t.Error("expected old container rename")
				}
			}
		})
	}
}

func TestDockerLogsOptions(t *testing.T) {
	api := &fakeDockerAPI{}
	d := newFakeDockerExecutor(t, api)
	reader, err := d.GetContainerLogs(context.Background(), "web", 42, true)
	if err != nil {
		t.Fatalf("GetContainerLogs() error = %v", err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(data), "container log line") {
		t.Fatalf("logs = %q, %v", data, err)
	}
	if !api.saw(http.MethodGet, "tail=42") || !api.saw(http.MethodGet, "stdout=1") || !api.saw(http.MethodGet, "follow=1") || !api.saw(http.MethodGet, "timestamps=1") {
		t.Errorf("unexpected log options: %#v", api.requests)
	}

	_, err = d.GetContainerLogs(context.Background(), "logsfail", 10, false)
	if err == nil {
		t.Fatal("expected error for failing logs endpoint")
	}
}

func TestDockerExecSession(t *testing.T) {
	api := &fakeDockerAPI{}
	d := newFakeDockerExecutor(t, api)
	ctx := context.Background()

	sess, err := d.ExecCreate(ctx, "web", []string{"/bin/sh"})
	if err != nil {
		t.Fatalf("ExecCreate() error = %v", err)
	}
	if sess.ExecID != "exec-123" {
		t.Fatalf("ExecID = %q", sess.ExecID)
	}
	defer sess.Attach.Close()

	if err := d.ExecResize(ctx, sess.ExecID, 40, 120); err != nil {
		t.Fatalf("ExecResize() error = %v", err)
	}
	if !api.saw(http.MethodPost, "/exec-123/resize?h=40&w=120") {
		t.Errorf("resize request not seen: %#v", api.requests)
	}

	if _, err := d.ExecCreate(ctx, "execfail", []string{"sh"}); err == nil {
		t.Fatal("expected exec create failure")
	}
	if err := d.ExecResize(ctx, "resizefail", 10, 10); err == nil {
		t.Fatal("expected resize failure")
	}
}

func TestDockerPruneImages(t *testing.T) {
	api := &fakeDockerAPI{}
	d := newFakeDockerExecutor(t, api)
	r, err := d.PruneImages(context.Background())
	if err != nil || !r.Success || r.Message != "Pruned 1 images, reclaimed 1234 bytes" {
		t.Fatalf("PruneImages() = (%#v, %v)", r, err)
	}
}
