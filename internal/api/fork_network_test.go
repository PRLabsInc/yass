package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func TestForkKeepsNetworkPolicy(t *testing.T) {
	var mu sync.Mutex
	created := map[string]string{}
	mb := &runtime.MockBackend{CreateFunc: func(ctx context.Context, sb *protocol.Sandbox) error {
		mu.Lock()
		created[sb.Name] = sb.NetworkPolicy
		mu.Unlock()
		return nil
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

	src := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes", map[string]any{"name": "locked", "network_policy": "deny"}))
	got := decode(doAuthed(t, "GET", ts.URL+"/v1/sandboxes/"+src.ID, nil))
	if got.NetworkPolicy != "deny" {
		t.Fatalf("stored policy = %q, want deny", got.NetworkPolicy)
	}

	fork := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/locked/fork", map[string]any{"name": "child"}))
	if fork.NetworkPolicy != "deny" {
		t.Fatalf("fork policy = %q, want deny", fork.NetworkPolicy)
	}

	snapResp := doAuthed(t, "POST", ts.URL+"/v1/sandboxes/locked/snapshots", map[string]any{"name": "locked-snap"})
	snapResp.Body.Close()
	if snapResp.StatusCode >= 300 {
		t.Fatalf("snapshot status %d", snapResp.StatusCode)
	}
	fromSnap := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/locked-snap/fork", map[string]any{"name": "from-snap"}))
	if fromSnap.NetworkPolicy != "deny" {
		t.Fatalf("fork from snapshot policy = %q, want deny", fromSnap.NetworkPolicy)
	}

	opened := decode(doAuthed(t, "POST", ts.URL+"/v1/sandboxes/locked/fork", map[string]any{"name": "opened", "network_policy": "allow"}))
	if opened.NetworkPolicy != "allow" {
		t.Fatalf("explicit allow = %q", opened.NetworkPolicy)
	}

	bad := doAuthed(t, "POST", ts.URL+"/v1/sandboxes/locked/fork", map[string]any{"name": "bad", "network_policy": "open"})
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid policy status = %d, want 400", bad.StatusCode)
	}

	mu.Lock()
	defer mu.Unlock()
	for name, want := range map[string]string{"locked": "deny", "child": "deny", "from-snap": "deny", "opened": "allow"} {
		if created[name] != want {
			t.Fatalf("backend created %s with %q, want %q", name, created[name], want)
		}
	}
}
