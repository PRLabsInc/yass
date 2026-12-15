//go:build linux

package fswatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startWatcher(t *testing.T, root string) (string, context.CancelFunc, chan error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "watch")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, root, dir) }()
	t.Cleanup(cancel)
	deadline := time.Now().Add(20 * time.Second)
	for {
		state, token, _, err := begin(dir)
		if err == nil && state == "rescan" {
			if !confirm(dir, "scanned", token) {
				t.Fatal("the first scan was not confirmed")
			}
			return dir, cancel, done
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watcher did not get ready: %s %v", state, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *stageRepo) watchAndCompare(dir, want string) {
	r.t.Helper()
	tree := r.fullScanTree()
	got := StageFromWatcher(context.Background(), dir, r.git)
	if got != want {
		r.t.Fatalf("StageFromWatcher = %q, want %q", got, want)
	}
	if staged := r.must("write-tree"); staged != tree {
		r.t.Fatalf("staged tree %s differs from a full scan %s\nstaged:\n%s", staged, tree, r.must("ls-files", "-s"))
	}
	if want == "staged" {
		r.must("commit", "-q", "-m", "step")
	}
}

func TestWatcherStagesExactlyWhatAFullScanWould(t *testing.T) {
	r := newStageRepo(t)
	r.write(".gitignore", "node_modules/\n*.log\n")
	for d := 0; d < 40; d++ {
		for f := 0; f < 5; f++ {
			r.write(fmt.Sprintf("src/m%d/f%d.js", d, f), fmt.Sprintf("export const v = %d;\n", d*f))
		}
	}
	r.write("old/x.txt", "x\n")
	r.write("old/in/y.txt", "y\n")
	r.write("gone/a.txt", "a\n")
	r.write("gone/deep/b.txt", "b\n")
	r.write("thing", "file\n")
	r.write("run.sh", "#!/bin/sh\n")
	r.commitAll()
	dir, cancel, done := startWatcher(t, r.root)

	r.watchAndCompare(dir, "clean")

	r.write("src/m3/f1.js", "export const v = 'edited';\n")
	r.watchAndCompare(dir, "staged")

	r.write("fresh/a.txt", "a\n")
	for i := 0; i < 60; i++ {
		r.write(fmt.Sprintf("fresh/sub%d/deep/f%d.txt", i%6, i), "x\n")
	}
	r.watchAndCompare(dir, "staged")

	r.write("fresh/sub1/deep/later.txt", "later\n")
	r.watchAndCompare(dir, "staged")

	if err := os.Rename(filepath.Join(r.root, "old"), filepath.Join(r.root, "new")); err != nil {
		t.Fatal(err)
	}
	r.write("new/in/after-rename.txt", "z\n")
	r.watchAndCompare(dir, "staged")

	os.RemoveAll(filepath.Join(r.root, "gone"))
	os.Remove(filepath.Join(r.root, "src/m5/f0.js"))
	r.watchAndCompare(dir, "staged")

	os.Remove(filepath.Join(r.root, "thing"))
	r.write("thing/inside.txt", "in\n")
	r.watchAndCompare(dir, "staged")

	os.RemoveAll(filepath.Join(r.root, "thing"))
	r.write("thing", "file again\n")
	r.watchAndCompare(dir, "staged")

	if err := os.Chmod(filepath.Join(r.root, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.watchAndCompare(dir, "staged")

	r.write("odd dir/line\nbreak *.txt", "x\n")
	if err := os.Symlink("run.sh", filepath.Join(r.root, "link")); err != nil {
		t.Fatal(err)
	}
	r.watchAndCompare(dir, "staged")

	r.write("node_modules/pkg/index.js", "x\n")
	r.write("build.log", "log\n")
	r.write("tmp-file", "x\n")
	os.Remove(filepath.Join(r.root, "tmp-file"))
	r.watchAndCompare(dir, "clean")

	r.write("src/m7/f2.js", "export const v = 14;\n")
	r.watchAndCompare(dir, "clean")

	for i := 0; i < 3000; i++ {
		r.write(fmt.Sprintf("src/m%d/burst%d.txt", i%40, i), "b\n")
	}
	r.watchAndCompare(dir, "staged")

	if !confirm(dir, "invalidate", 0) {
		t.Fatal("invalidate was refused")
	}
	if got := StageFromWatcher(context.Background(), dir, r.git); !strings.HasPrefix(got, "rescan ") || got == "rescan 0" {
		t.Fatalf("after invalidate: %q", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := StageFromWatcher(context.Background(), dir, r.git); got != "nowatch" {
		t.Fatalf("after the watcher stopped: %q", got)
	}
}

func TestWatcherAsksForAFullScanWhenIgnoreRulesChange(t *testing.T) {
	r := newStageRepo(t)
	r.write(".gitignore", "*.log\n")
	r.write("a.txt", "one\n")
	r.write("old.log", "already here\n")
	r.commitAll()
	dir, _, _ := startWatcher(t, r.root)
	r.watchAndCompare(dir, "clean")
	r.write(".gitignore", "")
	got := StageFromWatcher(context.Background(), dir, r.git)
	if !strings.HasPrefix(got, "rescan ") || got == "rescan 0" {
		t.Fatalf("an ignore-rule change must ask for a full scan: %q", got)
	}
}

func TestWatcherStopsOnRequest(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	r.commitAll()
	dir, _, done := startWatcher(t, r.root)
	if code := Main([]string{"stop", "--dir", dir}); code != 0 {
		t.Fatalf("stop exit code %d", code)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the watcher kept running after stop")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the watcher folder was left behind: %v", err)
	}
}

func TestWatcherKeepsUnstagedChangesWhenStagingFails(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	r.commitAll()
	dir, _, _ := startWatcher(t, r.root)
	r.write("a.txt", "two\n")
	broken := r.git
	broken.Dir = filepath.Join(t.TempDir(), "missing.git")
	if got := StageFromWatcher(context.Background(), dir, broken); !strings.HasPrefix(got, "rescan ") {
		t.Fatalf("a failed stage must ask for a full scan: %q", got)
	}
}

func TestWatcherSecondInstanceLeavesTheFirstRunning(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	r.commitAll()
	dir, _, _ := startWatcher(t, r.root)
	if err := Run(context.Background(), r.root, dir); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	r.write("a.txt", "two\n")
	r.watchAndCompare(dir, "staged")
}

func TestWatcherStopsWhenItsRootGoesAway(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	r.commitAll()
	_, _, done := startWatcher(t, r.root)
	if err := os.RemoveAll(r.root); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the watcher kept running without its root")
	}
}
