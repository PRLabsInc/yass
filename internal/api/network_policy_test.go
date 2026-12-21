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

func TestNoInternetSurvivesTyposAndSnapshots(t *testing.T) {
	var mu sync.Mutex
	created := map[string]string{}
	mb := &runtime.MockBackend{CreateFunc: func(ctx context.Context, sb *protocol.Sandbox) error {
		mu.Lock()
		created[sb.Name] = sb.NetworkPolicy
		mu.Unlock()
		return nil
	}}
	ts, _ := newBrowserTestServer(t, mb)

	do := func(method, path string, body map[string]any, want int) {
		t.Helper()
		resp := doAuthed(t, method, ts.URL+path, body)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s %v = %d, want %d", method, path, body, resp.StatusCode, want)
		}
	}

	for _, bad := range []string{"denied", "none", "Deny"} {
		do("POST", "/v1/sandboxes", map[string]any{"name": "typo", "network_policy": bad}, http.StatusBadRequest)
	}

	do("POST", "/v1/sandboxes", map[string]any{"name": "locked", "network_policy": "deny"}, http.StatusCreated)
	do("POST", "/v1/sandboxes/locked/snapshots", map[string]any{"name": "locked-snap"}, http.StatusCreated)
	do("POST", "/v1/sandboxes", map[string]any{"name": "open"}, http.StatusCreated)
	do("POST", "/v1/sandboxes/open/snapshots", map[string]any{"name": "open-snap"}, http.StatusCreated)
	do("DELETE", "/v1/sandboxes/locked", nil, http.StatusOK)
	do("DELETE", "/v1/sandboxes/open", nil, http.StatusOK)

	do("POST", "/v1/sandboxes/locked-snap/fork", map[string]any{"name": "forked"}, http.StatusCreated)
	do("POST", "/v1/sandboxes", map[string]any{"name": "from", "from": "locked-snap"}, http.StatusCreated)
	do("POST", "/v1/sandboxes", map[string]any{"name": "from-allow", "from": "locked-snap", "network_policy": "allow"}, http.StatusCreated)
	do("POST", "/v1/sandboxes/open-snap/fork", map[string]any{"name": "open-forked"}, http.StatusCreated)
	do("POST", "/v1/sandboxes", map[string]any{"name": "open-from", "from": "open-snap"}, http.StatusCreated)
	do("POST", "/v1/sandboxes", map[string]any{"name": "open-deny", "from": "open-snap", "network_policy": "deny"}, http.StatusCreated)

	resp := doAuthed(t, "GET", ts.URL+"/v1/snapshots", nil)
	defer resp.Body.Close()
	var list struct {
		Snapshots []protocol.Snapshot `json:"snapshots"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range list.Snapshots {
		got[s.Name] = s.NetworkPolicy
	}
	if got["locked-snap"] != "deny" || got["open-snap"] != "allow" {
		t.Fatalf("snapshots list %v", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if _, ok := created["typo"]; ok {
		t.Fatal("a sandbox was created from an unknown network setting")
	}
	for name, want := range map[string]string{
		"forked": "deny", "from": "deny", "from-allow": "allow",
		"open-forked": "allow", "open-from": "allow", "open-deny": "deny",
	} {
		if created[name] != want {
			t.Fatalf("backend created %s with %q, want %q", name, created[name], want)
		}
	}
}
