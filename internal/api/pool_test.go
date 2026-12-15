package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
)

type poolBackend struct {
	mu      sync.Mutex
	created []string
	deleted []string
	dead    map[string]bool
	mock    *runtime.MockBackend
}

func newPoolBackend() *poolBackend {
	pb := &poolBackend{dead: map[string]bool{}}
	pb.mock = &runtime.MockBackend{
		CreateFunc: func(ctx context.Context, sb *protocol.Sandbox) error {
			pb.mu.Lock()
			defer pb.mu.Unlock()
			pb.created = append(pb.created, sb.ID)
			return nil
		},
		DeleteFunc: func(ctx context.Context, id string) error {
			pb.mu.Lock()
			defer pb.mu.Unlock()
			pb.deleted = append(pb.deleted, id)
			return nil
		},
		IsRunningFunc: func(ctx context.Context, id string) bool {
			pb.mu.Lock()
			defer pb.mu.Unlock()
			return !pb.dead[id]
		},
		ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
			return &protocol.ExecResponse{}, nil
		},
	}
	return pb
}

func (pb *poolBackend) createdCount() int {
	pb.mu.Lock()
	defer pb.mu.Unlock()
	return len(pb.created)
}

func (pb *poolBackend) wasDeleted(id string) bool {
	pb.mu.Lock()
	defer pb.mu.Unlock()
	for _, d := range pb.deleted {
		if d == id {
			return true
		}
	}
	return false
}

func (pb *poolBackend) kill(id string) {
	pb.mu.Lock()
	defer pb.mu.Unlock()
	pb.dead[id] = true
}

type poolFixture struct {
	t   *testing.T
	ts  *httptest.Server
	srv *api.Server
	st  *store.Store
	pb  *poolBackend
}

func newPoolFixture(t *testing.T) *poolFixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	pb := newPoolBackend()
	srv := api.NewServer(st, pb.mock, masterKey, "tok", dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &poolFixture{t: t, ts: ts, srv: srv, st: st, pb: pb}
}

func (f *poolFixture) addBrowserSnapshot(id string) {
	f.t.Helper()
	err := f.st.CreateSnapshot(context.Background(), &protocol.Snapshot{
		ID: id, SandboxID: "yx_builder", Name: "yass-browser", StorageRef: "yass-snap/yass-browser:latest", CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		f.t.Fatalf("create snapshot: %v", err)
	}
}

func (f *poolFixture) setSize(n int) {
	f.t.Helper()
	resp := doAuthed(f.t, "PUT", f.ts.URL+"/v1/pool", map[string]any{"browser": n})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("set pool size: status %d", resp.StatusCode)
	}
}

func (f *poolFixture) sync() {
	f.t.Helper()
	if err := f.srv.PoolSync(context.Background()); err != nil {
		f.t.Fatalf("pool sync: %v", err)
	}
}

func (f *poolFixture) status() protocol.PoolStatus {
	f.t.Helper()
	resp := doAuthed(f.t, "GET", f.ts.URL+"/v1/pool?memory=1", nil)
	defer resp.Body.Close()
	var st protocol.PoolStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		f.t.Fatalf("decode pool: %v", err)
	}
	return st
}

func (f *poolFixture) readyIDs() []string {
	f.t.Helper()
	var ids []string
	for _, e := range f.status().Browser.Sandboxes {
		if e.Status == "ready" {
			ids = append(ids, e.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (f *poolFixture) create(body map[string]any) (int, protocol.Sandbox) {
	f.t.Helper()
	resp := doAuthed(f.t, "POST", f.ts.URL+"/v1/sandboxes", body)
	defer resp.Body.Close()
	var sb protocol.Sandbox
	_ = json.NewDecoder(resp.Body).Decode(&sb)
	return resp.StatusCode, sb
}

func (f *poolFixture) filled(n int) []string {
	f.t.Helper()
	f.addBrowserSnapshot("ys_one")
	f.setSize(n)
	f.sync()
	ids := f.readyIDs()
	if len(ids) != n {
		f.t.Fatalf("pool has %d ready, want %d", len(ids), n)
	}
	return ids
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestPoolIsOffByDefaultAndNeedsTheSnapshot(t *testing.T) {
	f := newPoolFixture(t)
	f.addBrowserSnapshot("ys_one")
	f.sync()
	if st := f.status(); st.Browser.Size != 0 || len(st.Browser.Sandboxes) != 0 || !st.Browser.Snapshot {
		t.Fatalf("default pool = %+v", st.Browser)
	}
	if f.pb.createdCount() != 0 {
		t.Fatalf("a pool that is off started sandboxes")
	}

	g := newPoolFixture(t)
	g.setSize(2)
	g.sync()
	if st := g.status(); st.Browser.Size != 2 || st.Browser.Ready != 0 || st.Browser.Snapshot {
		t.Fatalf("pool without the snapshot = %+v", st.Browser)
	}
	if g.pb.createdCount() != 0 {
		t.Fatalf("pool filled without the browser snapshot")
	}
}

func TestPoolHandsOverAReadySandbox(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(2)
	if st := f.status(); st.Browser.Sandboxes[0].MemoryMB != 64 {
		t.Fatalf("pool status has no memory: %+v", st.Browser.Sandboxes[0])
	}
	before := f.pb.createdCount()

	status, sb := f.create(map[string]any{"name": "web", "browser": true, "idle_timeout_sec": 90, "metadata": map[string]string{"team": "qa"}})
	if status != http.StatusCreated {
		t.Fatalf("create status %d", status)
	}
	if !contains(ids, sb.ID) {
		t.Fatalf("create did not hand over a pooled sandbox: got %s, pool %v", sb.ID, ids)
	}
	if f.pb.createdCount() != before {
		t.Fatalf("handover started a new sandbox")
	}
	if sb.Name != "web" || !sb.Browser || !sb.BrowserReady || sb.Status != "running" || sb.IdleTimeoutSec != 90 || sb.Metadata["team"] != "qa" || sb.VCPUs != 2 || sb.MemoryMB != 2048 {
		t.Fatalf("handed-over sandbox = %+v", sb)
	}

	got, err := f.st.GetSandbox(context.Background(), "web")
	if err != nil || got.ID != sb.ID {
		t.Fatalf("handed-over sandbox not visible by name: %v %+v", err, got)
	}
	if left := f.readyIDs(); len(left) != 1 || left[0] == sb.ID {
		t.Fatalf("pool after handover = %v", left)
	}
	f.sync()
	if left := f.readyIDs(); len(left) != 2 || contains(left, sb.ID) {
		t.Fatalf("pool after refill = %v", left)
	}

	resp := doAuthed(t, "DELETE", f.ts.URL+"/v1/sandboxes/web", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !f.pb.wasDeleted(sb.ID) {
		t.Fatalf("delete of a handed-over sandbox: status %d", resp.StatusCode)
	}
}

func TestPoolEntriesAreHidden(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(2)

	list, err := f.st.ListSandboxes(context.Background())
	if err != nil || len(list) != 0 {
		t.Fatalf("pooled sandboxes are listed: %v %+v", err, list)
	}
	active, total, _ := f.st.SandboxCounts(context.Background())
	if active != 0 || total != 0 {
		t.Fatalf("pooled sandboxes are counted: %d %d", active, total)
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/v1/sandboxes/" + ids[0]},
		{"DELETE", "/v1/sandboxes/" + ids[0]},
		{"POST", "/v1/sandboxes/" + ids[0] + "/fork"},
		{"POST", "/v1/sandboxes/" + ids[0] + "/snapshots"},
		{"POST", "/v1/sandboxes/" + ids[0] + "/stop"},
		{"POST", "/v1/sandboxes/" + ids[0] + "/exec"},
	} {
		resp := doAuthed(t, tc.method, f.ts.URL+tc.path, map[string]any{"name": "x", "command": "true"})
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s on a pooled sandbox = %d, want 404", tc.method, tc.path, resp.StatusCode)
		}
	}
	if got := f.readyIDs(); len(got) != 2 {
		t.Fatalf("pool changed after hidden requests: %v", got)
	}
	if f.pb.wasDeleted(ids[0]) {
		t.Fatalf("a pooled sandbox was deleted through the public API")
	}
}

func TestPoolOnlyServesTheDefaultShape(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(1)
	if err := f.st.CreateSnapshot(context.Background(), &protocol.Snapshot{ID: "ys_other", SandboxID: "yx_b", Name: "other", StorageRef: "yass-snap/other:latest", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	for name, body := range map[string]map[string]any{
		"plain":   {"name": "a"},
		"deny":    {"name": "b", "browser": true, "network_policy": "deny"},
		"memory":  {"name": "c", "browser": true, "memory_mb": 4096},
		"vcpus":   {"name": "d", "browser": true, "vcpus": 4},
		"from":    {"name": "e", "browser": true, "from": "other"},
		"fromOwn": {"name": "f", "browser": true, "from": "yass-browser"},
		"image":   {"name": "g", "browser": true, "image": "debian:12"},
	} {
		status, sb := f.create(body)
		if status != http.StatusCreated {
			t.Fatalf("%s: create status %d", name, status)
		}
		if sb.ID == ids[0] {
			t.Fatalf("%s: request was served from the pool", name)
		}
	}
	if got := f.readyIDs(); len(got) != 1 || got[0] != ids[0] {
		t.Fatalf("pool after non-matching requests = %v", got)
	}
}

func TestPoolDuplicateNameKeepsTheEntry(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(1)
	if status, _ := f.create(map[string]any{"name": "taken"}); status != http.StatusCreated {
		t.Fatalf("create status %d", status)
	}
	resp := doAuthed(t, "POST", f.ts.URL+"/v1/sandboxes", map[string]any{"name": "taken", "browser": true})
	defer resp.Body.Close()
	var e protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&e)
	if resp.StatusCode != http.StatusConflict || e.Code != "already_exists" {
		t.Fatalf("duplicate name = %d %+v", resp.StatusCode, e)
	}
	if got := f.readyIDs(); len(got) != 1 || got[0] != ids[0] {
		t.Fatalf("pool after a duplicate name = %v", got)
	}
}

func TestPoolConcurrentCreatesHandEachEntryOutOnce(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(3)
	const n = 8
	results := make([]protocol.Sandbox, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], results[i] = f.create(map[string]any{"browser": true})
		}(i)
	}
	wg.Wait()

	seen := map[string]bool{}
	fromPool := 0
	for i := 0; i < n; i++ {
		if codes[i] != http.StatusCreated {
			t.Fatalf("create %d status %d", i, codes[i])
		}
		if seen[results[i].ID] {
			t.Fatalf("sandbox %s was handed out twice", results[i].ID)
		}
		seen[results[i].ID] = true
		if contains(ids, results[i].ID) {
			fromPool++
		}
	}
	if fromPool != 3 {
		t.Fatalf("%d creates came from a pool of 3", fromPool)
	}
	if got := f.readyIDs(); len(got) != 0 {
		t.Fatalf("pool after the burst = %v", got)
	}
	list, _ := f.st.ListSandboxes(context.Background())
	if len(list) != n {
		t.Fatalf("%d sandboxes listed after %d creates", len(list), n)
	}
}

func TestPoolDrainsWhenItsInputsChange(t *testing.T) {
	t.Run("size lowered", func(t *testing.T) {
		f := newPoolFixture(t)
		ids := f.filled(3)
		f.setSize(1)
		f.sync()
		got := f.readyIDs()
		if len(got) != 1 {
			t.Fatalf("pool = %v", got)
		}
		for _, id := range ids {
			if id != got[0] && !f.pb.wasDeleted(id) {
				t.Fatalf("extra entry %s was not removed", id)
			}
		}
		f.setSize(0)
		f.sync()
		if len(f.status().Browser.Sandboxes) != 0 {
			t.Fatalf("pool not empty after turning it off")
		}
	})
	t.Run("snapshot deleted", func(t *testing.T) {
		f := newPoolFixture(t)
		ids := f.filled(2)
		resp := doAuthed(t, "DELETE", f.ts.URL+"/v1/snapshots/yass-browser", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("delete snapshot status %d", resp.StatusCode)
		}
		if len(f.status().Browser.Sandboxes) != 0 || !f.pb.wasDeleted(ids[0]) || !f.pb.wasDeleted(ids[1]) {
			t.Fatalf("pool survived its snapshot being deleted")
		}
		before := f.pb.createdCount()
		status, sb := f.create(map[string]any{"name": "builder", "browser": true})
		if status != http.StatusCreated || contains(ids, sb.ID) || f.pb.createdCount() != before+1 {
			t.Fatalf("create after snapshot delete = %d %+v", status, sb)
		}
	})
	t.Run("snapshot rebuilt", func(t *testing.T) {
		f := newPoolFixture(t)
		ids := f.filled(2)
		if _, err := f.st.DeleteSnapshot(context.Background(), "yass-browser"); err != nil {
			t.Fatalf("delete snapshot: %v", err)
		}
		f.addBrowserSnapshot("ys_two")
		if got := f.readyIDs(); len(got) != 0 {
			t.Fatalf("entries from the old snapshot still count as ready: %v", got)
		}
		_, sb := f.create(map[string]any{"name": "web", "browser": true})
		if contains(ids, sb.ID) {
			t.Fatalf("an entry from the old snapshot was handed over")
		}
		f.sync()
		got := f.readyIDs()
		if len(got) != 2 || contains(got, ids[0]) || contains(got, ids[1]) {
			t.Fatalf("pool after a snapshot rebuild = %v (old %v)", got, ids)
		}
	})
	t.Run("server upgraded", func(t *testing.T) {
		f := newPoolFixture(t)
		ids := f.filled(2)
		old := version.Version
		version.Version = old + "-next"
		t.Cleanup(func() { version.Version = old })
		if got := f.readyIDs(); len(got) != 0 {
			t.Fatalf("entries from the old server version still count as ready: %v", got)
		}
		_, sb := f.create(map[string]any{"name": "web", "browser": true})
		if contains(ids, sb.ID) {
			t.Fatalf("an entry from the old server version was handed over")
		}
		f.sync()
		got := f.readyIDs()
		if len(got) != 2 || contains(got, ids[0]) || contains(got, ids[1]) {
			t.Fatalf("pool after a server upgrade = %v (old %v)", got, ids)
		}
	})
	t.Run("secret added and removed", func(t *testing.T) {
		f := newPoolFixture(t)
		ids := f.filled(1)
		resp := doAuthed(t, "POST", f.ts.URL+"/v1/secrets", map[string]any{"name": "EXAMPLE_TOKEN", "value": "v", "allowed_hosts": []string{"api.example.com"}})
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("add secret status %d", resp.StatusCode)
		}
		_, sb := f.create(map[string]any{"name": "web", "browser": true})
		if sb.ID == ids[0] {
			t.Fatalf("an entry created before the secret was handed over")
		}
		f.sync()
		withSecret := f.readyIDs()
		if len(withSecret) != 1 || withSecret[0] == ids[0] || !f.pb.wasDeleted(ids[0]) {
			t.Fatalf("pool after adding a secret = %v", withSecret)
		}
		resp = doAuthed(t, "DELETE", f.ts.URL+"/v1/secrets/EXAMPLE_TOKEN", nil)
		resp.Body.Close()
		f.sync()
		if got := f.readyIDs(); len(got) != 1 || got[0] == withSecret[0] {
			t.Fatalf("pool after removing a secret = %v", got)
		}
	})
}

func TestPoolReplacesDeadAndHalfStartedEntries(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(2)
	f.pb.kill(ids[0])
	half := &protocol.Sandbox{ID: "yx_half", Name: "sbx-half", Runtime: "mock", Image: "yass-snap/yass-browser:latest", Status: "creating", VCPUs: 2, MemoryMB: 2048, Browser: true, NetworkPolicy: "allow", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := f.st.CreatePooledSandbox(context.Background(), half, "stale"); err != nil {
		t.Fatalf("seed half-started entry: %v", err)
	}

	gotLive := false
	for _, name := range []string{"web-a", "web-b"} {
		status, sb := f.create(map[string]any{"name": name, "browser": true})
		if status != http.StatusCreated || sb.ID == ids[0] || sb.ID == "yx_half" {
			t.Fatalf("create with a dead entry in the pool = %d %+v", status, sb)
		}
		gotLive = gotLive || sb.ID == ids[1]
	}
	if !gotLive {
		t.Fatalf("the live entry was not handed over")
	}
	if !f.pb.wasDeleted(ids[0]) {
		t.Fatalf("the dead entry was not removed at handover")
	}
	if _, err := f.st.GetSandbox(context.Background(), ids[0]); err == nil {
		t.Fatalf("the dead entry is still stored")
	}

	f.sync()
	got := f.readyIDs()
	if len(got) != 2 || contains(got, ids[0]) || contains(got, "yx_half") || !f.pb.wasDeleted("yx_half") {
		t.Fatalf("pool after cleanup = %v", got)
	}
}

func TestPoolFillFailureLeavesNothingBehind(t *testing.T) {
	f := newPoolFixture(t)
	f.addBrowserSnapshot("ys_one")
	f.setSize(1)
	f.pb.mock.ExecFunc = func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		return &protocol.ExecResponse{ExitCode: 1}, nil
	}
	if err := f.srv.PoolSync(context.Background()); err == nil {
		t.Fatalf("sync reported success although the browser did not start")
	}
	if st := f.status(); len(st.Browser.Sandboxes) != 0 {
		t.Fatalf("a failed fill left an entry: %+v", st.Browser.Sandboxes)
	}
	if f.pb.createdCount() != 1 || !f.pb.wasDeleted(f.pb.created[0]) {
		t.Fatalf("a failed fill left its container")
	}
}

func TestPoolRejectsBadSizes(t *testing.T) {
	f := newPoolFixture(t)
	for _, body := range []map[string]any{{}, {"browser": -1}, {"browser": protocol.PoolMaxSize + 1}} {
		resp := doAuthed(t, "PUT", f.ts.URL+"/v1/pool", body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("PUT /v1/pool %v = %d, want 400", body, resp.StatusCode)
		}
	}
	if f.status().Browser.Size != 0 {
		t.Fatalf("a rejected size was stored")
	}
}

func TestStartPoolFillsAndRefillsOnItsOwn(t *testing.T) {
	f := newPoolFixture(t)
	f.addBrowserSnapshot("ys_one")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.srv.StartPool(ctx, time.Hour)
		close(done)
	}()
	waitReady := func(n int, not string) []string {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			ids := f.readyIDs()
			if len(ids) == n && !contains(ids, not) {
				return ids
			}
			if time.Now().After(deadline) {
				t.Fatalf("pool did not reach %d ready: %v", n, ids)
			}
			runtimeGosched()
		}
	}
	f.setSize(2)
	waitReady(2, "")
	_, sb := f.create(map[string]any{"name": "web", "browser": true})
	waitReady(2, sb.ID)
	cancel()
	<-done
}

func TestPoolDropsAnEntryWhoseBrowserDied(t *testing.T) {
	f := newPoolFixture(t)
	ids := f.filled(2)
	f.pb.mock.ExecFunc = func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		if id == ids[0] {
			return &protocol.ExecResponse{ExitCode: 1}, nil
		}
		return &protocol.ExecResponse{}, nil
	}
	f.sync()
	got := f.readyIDs()
	if len(got) != 2 || contains(got, ids[0]) || !contains(got, ids[1]) || !f.pb.wasDeleted(ids[0]) {
		t.Fatalf("pool after a browser died = %v (was %v)", got, ids)
	}
}
