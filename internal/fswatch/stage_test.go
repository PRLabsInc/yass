package fswatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type stageRepo struct {
	t    *testing.T
	git  Git
	root string
}

func newStageRepo(t *testing.T) *stageRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	base := t.TempDir()
	r := &stageRepo{t: t, root: filepath.Join(base, "work")}
	r.git = Git{Dir: filepath.Join(base, "playback.git"), WorkTree: r.root}
	if err := os.MkdirAll(r.root, 0o755); err != nil {
		t.Fatal(err)
	}
	r.must("init", "-q")
	return r
}

func (r *stageRepo) must(args ...string) string {
	r.t.Helper()
	out, code, err := r.git.run(context.Background(), nil, args...)
	if code != 0 {
		r.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func (r *stageRepo) write(rel, body string) {
	r.t.Helper()
	abs := filepath.Join(r.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *stageRepo) commitAll() {
	r.t.Helper()
	r.must("add", "-A", ".")
	r.must("commit", "-q", "--allow-empty", "-m", "base")
}

func (r *stageRepo) fullScanTree() string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.git.Dir, "index"))
	if err != nil {
		r.t.Fatal(err)
	}
	copyPath := filepath.Join(r.t.TempDir(), "index")
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		r.t.Fatal(err)
	}
	oracle := r.git
	oracle.Index = copyPath
	if _, code, err := oracle.run(context.Background(), nil, "add", "-A", "."); code != 0 {
		r.t.Fatalf("oracle add: %v", err)
	}
	out, code, err := oracle.run(context.Background(), nil, "write-tree")
	if code != 0 {
		r.t.Fatalf("oracle write-tree: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func (r *stageRepo) stageAndCompare(wantChanged bool, dirty ...string) {
	r.t.Helper()
	want := r.fullScanTree()
	changed, err := Stage(context.Background(), r.git, dirty)
	if err != nil {
		r.t.Fatalf("Stage: %v", err)
	}
	if changed != wantChanged {
		r.t.Fatalf("changed = %v, want %v", changed, wantChanged)
	}
	if got := r.must("write-tree"); got != want {
		r.t.Fatalf("staged tree %s differs from a full scan %s\nstaged:\n%s", got, want, r.must("ls-files", "-s"))
	}
}

func TestStageMatchesAFullScan(t *testing.T) {
	cases := []struct {
		name    string
		before  func(r *stageRepo)
		change  func(r *stageRepo) []string
		changed bool
	}{
		{"edit a tracked file", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("a.txt", "two\n")
			return []string{"a.txt"}
		}, true},
		{"touch without a content change", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("a.txt", "one\n")
			return []string{"a.txt"}
		}, false},
		{"new file in a new folder", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("src/deep/b.txt", "b\n")
			r.write("src/c.txt", "c\n")
			return []string{"src"}
		}, true},
		{"created then deleted", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			return []string{"gone.tmp", "gone-dir"}
		}, false},
		{"delete a tracked file", func(r *stageRepo) { r.write("a.txt", "one\n"); r.write("b.txt", "b\n") }, func(r *stageRepo) []string {
			os.Remove(filepath.Join(r.root, "b.txt"))
			return []string{"b.txt"}
		}, true},
		{"delete a tracked folder", func(r *stageRepo) { r.write("a.txt", "one\n"); r.write("d/x.txt", "x\n"); r.write("d/e/y.txt", "y\n") }, func(r *stageRepo) []string {
			os.RemoveAll(filepath.Join(r.root, "d"))
			return []string{"d"}
		}, true},
		{"rename a folder", func(r *stageRepo) { r.write("old/x.txt", "x\n"); r.write("old/in/y.txt", "y\n") }, func(r *stageRepo) []string {
			os.Rename(filepath.Join(r.root, "old"), filepath.Join(r.root, "new"))
			return []string{"old", "new"}
		}, true},
		{"file replaced by a folder", func(r *stageRepo) { r.write("thing", "file\n") }, func(r *stageRepo) []string {
			os.Remove(filepath.Join(r.root, "thing"))
			r.write("thing/inside.txt", "in\n")
			return []string{"thing"}
		}, true},
		{"folder replaced by a file", func(r *stageRepo) { r.write("thing/inside.txt", "in\n"); r.write("thing/more/z.txt", "z\n") }, func(r *stageRepo) []string {
			os.RemoveAll(filepath.Join(r.root, "thing"))
			r.write("thing", "file\n")
			return []string{"thing", "thing/inside.txt"}
		}, true},
		{"ignored paths stay out", func(r *stageRepo) { r.write(".gitignore", "node_modules/\n*.log\n"); r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("node_modules/pkg/index.js", "x\n")
			r.write("build.log", "log\n")
			r.write("kept.txt", "k\n")
			return []string{"node_modules", "build.log", "kept.txt"}
		}, true},
		{"only ignored paths changed", func(r *stageRepo) { r.write(".gitignore", "*.log\n"); r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("build.log", "log\n")
			return []string{"build.log"}
		}, false},
		{"tracked file that matches an ignore rule", func(r *stageRepo) { r.write("keep.log", "one\n") }, func(r *stageRepo) []string {
			r.write(".gitignore", "*.log\n")
			r.write("keep.log", "two\n")
			return []string{".gitignore", "keep.log"}
		}, true},
		{"mode only change", func(r *stageRepo) { r.write("run.sh", "#!/bin/sh\n") }, func(r *stageRepo) []string {
			os.Chmod(filepath.Join(r.root, "run.sh"), 0o755)
			return []string{"run.sh"}
		}, true},
		{"newline and spaces in a name", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("odd dir/line\nbreak *.txt", "x\n")
			return []string{"odd dir"}
		}, true},
		{"symlink", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			os.Symlink("a.txt", filepath.Join(r.root, "link"))
			return []string{"link"}
		}, true},
		{"paths inside .git are never staged", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			r.write("b.txt", "b\n")
			return []string{"b.txt", ".git/config", "../outside", "/abs"}
		}, true},
		{"many files at once", func(r *stageRepo) { r.write("a.txt", "one\n") }, func(r *stageRepo) []string {
			var dirty []string
			for i := 0; i < 900; i++ {
				rel := filepath.ToSlash(filepath.Join("bulk", string(rune('a'+i%26)), "f"+strings.Repeat("x", i%7)+string(rune('0'+i%10))+".txt"))
				r.write(rel, rel)
				dirty = append(dirty, rel)
			}
			return dirty
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newStageRepo(t)
			c.before(r)
			r.commitAll()
			r.stageAndCompare(c.changed, c.change(r)...)
		})
	}
}

func TestStageNestedRepoFilesAreStagedAsFiles(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	r.commitAll()
	r.write("app/main.go", "package main\n")
	r.write("app/.gitignore", "dist/\n")
	r.write("app/dist/out.bin", "bin\n")
	r.write("app/.git/HEAD", "ref: refs/heads/main\n")
	r.write("app/.git/objects/keep", "")
	changed, err := Stage(context.Background(), r.git, []string{"app"})
	if err != nil || !changed {
		t.Fatalf("Stage: changed=%v err=%v", changed, err)
	}
	if got := r.must("ls-files"); got != "a.txt\napp/.gitignore\napp/main.go" {
		t.Fatalf("staged files:\n%s", got)
	}
	r.write("app/main.go", "package main\n\nfunc main() {}\n")
	r.stageAndCompare(true, "app/main.go")
}

func TestStageWithNoHeadReportsAChange(t *testing.T) {
	r := newStageRepo(t)
	r.write("a.txt", "one\n")
	changed, err := Stage(context.Background(), r.git, []string{"a.txt"})
	if err != nil || !changed {
		t.Fatalf("Stage: changed=%v err=%v", changed, err)
	}
	if changed, err := Stage(context.Background(), r.git, nil); err != nil || changed {
		t.Fatalf("empty list: changed=%v err=%v", changed, err)
	}
}
