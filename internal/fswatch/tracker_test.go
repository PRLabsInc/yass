package fswatch

import (
	"fmt"
	"reflect"
	"testing"
)

func TestTrackerStartsNeedingAScan(t *testing.T) {
	tr := newTracker()
	if state, token, _ := tr.begin(); state != "starting" || token != 0 {
		t.Fatalf("before ready: %s %d", state, token)
	}
	tr.setReady()
	tr.mark("dropped-before-first-scan")
	state, token, paths := tr.begin()
	if state != "rescan" || token == 0 || len(paths) != 0 {
		t.Fatalf("first begin: %s %d %v", state, token, paths)
	}
	tr.mark("changed-during-scan")
	if tr.scanned(token + 1) {
		t.Fatal("a wrong token confirmed the scan")
	}
	if !tr.scanned(token) {
		t.Fatal("the right token did not confirm the scan")
	}
	state, _, paths = tr.begin()
	if state != "ok" || !reflect.DeepEqual(paths, []string{"changed-during-scan"}) {
		t.Fatalf("a change seen while the scan ran must be staged next time: %s %v", state, paths)
	}
}

func TestTrackerKeepsChangesSeenAfterTheScanStarted(t *testing.T) {
	tr := newTracker()
	tr.setReady()
	_, token, _ := tr.begin()
	tr.scanned(token)
	tr.mark("b")
	tr.mark("a")
	state, token, paths := tr.begin()
	if state != "ok" || !reflect.DeepEqual(paths, []string{"a", "b"}) {
		t.Fatalf("begin: %s %v", state, paths)
	}
	tr.mark("c")
	state, token2, paths := tr.begin()
	if state != "ok" || !reflect.DeepEqual(paths, []string{"a", "b", "c"}) {
		t.Fatalf("unacknowledged paths must come back: %s %v", state, paths)
	}
	if tr.ack(token) {
		t.Fatal("a stale token acknowledged")
	}
	tr.mark("d")
	if !tr.ack(token2) {
		t.Fatal("the current token did not acknowledge")
	}
	_, _, paths = tr.begin()
	if !reflect.DeepEqual(paths, []string{"d"}) {
		t.Fatalf("after ack: %v", paths)
	}
}

func TestTrackerFallsBackToAScan(t *testing.T) {
	tr := newTracker()
	tr.setReady()
	_, token, _ := tr.begin()
	tr.scanned(token)
	tr.mark("a")
	tr.invalidate()
	state, token, paths := tr.begin()
	if state != "rescan" || len(paths) != 0 {
		t.Fatalf("after invalidate: %s %v", state, paths)
	}
	if tr.ack(token) {
		t.Fatal("ack must not clear a pending scan")
	}
	tr.scanned(token)
	for i := 0; i <= MaxDirty; i++ {
		tr.mark(fmt.Sprintf("f%d", i))
	}
	if state, _, _ := tr.begin(); state != "rescan" {
		t.Fatalf("too many changed paths: %s", state)
	}
}
