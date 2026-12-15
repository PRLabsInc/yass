package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
)

func newBrowserTestServer(t *testing.T, mb *runtime.MockBackend) (*httptest.Server, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	srv := api.NewServer(st, mb, masterKey, "tok", dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func doAuthed(t *testing.T, method, url string, body any) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func TestStartBrowserReportsMissingStack(t *testing.T) {
	for _, tc := range []struct {
		name     string
		res      protocol.ExecResponse
		wantOK   bool
		wantMiss bool
	}{
		{"started", protocol.ExecResponse{ExitCode: 0}, true, false},
		{"missing via exit code", protocol.ExecResponse{ExitCode: 3, Stderr: "browser stack not installed: Xvfb is missing"}, false, true},
		// nerdctl exec reports a failed command as exit status 1.
		{"missing via nerdctl", protocol.ExecResponse{ExitCode: 1, Stderr: "browser stack not installed: Xvfb is missing\nexec failed with exit code 3"}, false, true},
		{"services down", protocol.ExecResponse{ExitCode: 1, Stderr: "desktop (noVNC :6080) did not start"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.res
			ts, _ := newBrowserTestServer(t, &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
				return &res, nil
			}})
			resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "b"})
			resp.Body.Close()
			resp = doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes/b/browser/start", nil)
			defer resp.Body.Close()
			var out struct {
				OK      bool `json:"ok"`
				Missing bool `json:"missing"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
			if out.OK != tc.wantOK || out.Missing != tc.wantMiss {
				t.Fatalf("got ok=%v missing=%v, want ok=%v missing=%v", out.OK, out.Missing, tc.wantOK, tc.wantMiss)
			}
		})
	}
}

func TestDeleteSnapshotFreesName(t *testing.T) {
	ts, st := newBrowserTestServer(t, &runtime.MockBackend{})
	if err := st.CreateSnapshot(context.Background(), &protocol.Snapshot{ID: "ys_1", SandboxID: "yx_1", Name: "yass-browser", StorageRef: "yass-snap/yass-browser:latest", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	resp := doAuthed(t, http.MethodDelete, ts.URL+"/v1/snapshots/yass-browser", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: status %d", resp.StatusCode)
	}
	if _, err := st.GetSnapshot(context.Background(), "yass-browser"); err != store.ErrNotFound {
		t.Fatalf("snapshot still present: %v", err)
	}
	resp = doAuthed(t, http.MethodDelete, ts.URL+"/v1/snapshots/yass-browser", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second delete: status %d, want 404", resp.StatusCode)
	}
}

func TestBrowserStartScriptNeverConnectsToTheVNCPort(t *testing.T) {
	if strings.Contains(api.BrowserStackStartScript, "port_open 5900") {
		t.Fatalf("the start script must not open a connection to x11vnc: each bare connection costs it seconds of CPU")
	}
	if !strings.Contains(api.BrowserStackStartScript, "pgrep -x x11vnc") {
		t.Fatalf("the start script must check for x11vnc by process")
	}
}
