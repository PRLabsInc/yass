package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func TestForkStartsBrowserOnlyForBrowserSandboxes(t *testing.T) {
	var mu sync.Mutex
	started := map[string]int{}
	mb := &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		if req.Command == api.BrowserStackStartScript {
			mu.Lock()
			started[id]++
			mu.Unlock()
		}
		return &protocol.ExecResponse{}, nil
	}}
	ts, _ := newBrowserTestServer(t, mb)

	decode := func(resp *http.Response) protocol.Sandbox {
		t.Helper()
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		var sb protocol.Sandbox
		if err := json.NewDecoder(resp.Body).Decode(&sb); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return sb
	}

	decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes", map[string]any{"name": "web", "browser": true}))
	decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes", map[string]any{"name": "plain"}))

	webFork := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/web/fork", map[string]any{"name": "web-child"}))
	if !webFork.Browser {
		t.Fatalf("fork of a browser sandbox lost its browser flag")
	}
	plainFork := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/plain/fork", map[string]any{"name": "plain-child"}))

	snapResp := doAuthed(t, "POST", ts.URL+"/v1/sandboxes/web/snapshots", map[string]any{"name": "web-snap"})
	snapResp.Body.Close()
	if snapResp.StatusCode >= 300 {
		t.Fatalf("snapshot status %d", snapResp.StatusCode)
	}
	snapFork := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/web-snap/fork", map[string]any{"name": "snap-child"}))

	mu.Lock()
	defer mu.Unlock()
	if started[webFork.ID] != 1 {
		t.Fatalf("browser start ran %d times on the fork, want 1", started[webFork.ID])
	}
	if started[snapFork.ID] != 1 {
		t.Fatalf("browser start ran %d times on the fork from a snapshot, want 1", started[snapFork.ID])
	}
	if started[plainFork.ID] != 0 {
		t.Fatalf("browser start ran %d times on a plain fork, want 0", started[plainFork.ID])
	}
}
