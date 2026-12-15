package fswatch

import (
	"sort"
	"sync"
)

type tracker struct {
	mu      sync.Mutex
	ready   bool
	rescan  bool
	token   uint64
	dirty   map[string]struct{}
	pending map[string]struct{}
}

func newTracker() *tracker {
	return &tracker{rescan: true, dirty: map[string]struct{}{}, pending: map[string]struct{}{}}
}

func (t *tracker) mark(path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dirty[path] = struct{}{}
	if len(t.dirty)+len(t.pending) > MaxDirty {
		t.invalidateLocked()
	}
}

func (t *tracker) invalidateLocked() {
	t.rescan = true
	t.dirty = map[string]struct{}{}
	t.pending = map[string]struct{}{}
}

func (t *tracker) invalidate() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.invalidateLocked()
}

func (t *tracker) setReady() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ready = true
}

func (t *tracker) begin() (state string, token uint64, paths []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready {
		return "starting", 0, nil
	}
	t.token++
	if t.rescan {
		t.dirty = map[string]struct{}{}
		t.pending = map[string]struct{}{}
		return "rescan", t.token, nil
	}
	for p := range t.dirty {
		t.pending[p] = struct{}{}
	}
	t.dirty = map[string]struct{}{}
	paths = make([]string, 0, len(t.pending))
	for p := range t.pending {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return "ok", t.token, paths
}

func (t *tracker) ack(token uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if token == 0 || token != t.token || t.rescan {
		return false
	}
	t.pending = map[string]struct{}{}
	return true
}

func (t *tracker) scanned(token uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if token == 0 || token != t.token || !t.rescan {
		return false
	}
	t.rescan = false
	return true
}
