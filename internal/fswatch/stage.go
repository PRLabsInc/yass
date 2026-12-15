package fswatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	MaxDirty       = 20000
	maxStagePaths  = 200000
	lsFilesChunk   = 400
	lsFilesChunkSz = 96 * 1024
)

var ErrTooMany = errors.New("too many changed paths to stage one by one")

type Git struct {
	Dir      string
	WorkTree string
	Index    string
}

func (g Git) run(ctx context.Context, stdin []byte, args ...string) ([]byte, int, error) {
	full := []string{
		"-c", "user.name=yass", "-c", "user.email=playback@yass.invalid",
		"-c", "safe.directory=*", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "core.autocrlf=false", "-c", "core.quotePath=false",
		"-c", "advice.addEmbeddedRepo=false",
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...)
	cmd.Dir = g.WorkTree
	env := make([]string, 0, len(os.Environ())+8)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	env = append(env,
		"GIT_DIR="+g.Dir, "GIT_WORK_TREE="+g.WorkTree,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	)
	if len(args) > 0 && args[0] != "check-ignore" {
		env = append(env, "GIT_LITERAL_PATHSPECS=1")
	}
	if g.Index != "" {
		env = append(env, "GIT_INDEX_FILE="+g.Index)
	}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.Bytes(), exit.ExitCode(), fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(errb.String()))
	}
	return nil, -1, err
}

func cleanRel(p string) (string, bool) {
	p = filepath.ToSlash(filepath.Clean(p))
	if p == "." || p == "" || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".git" {
			return "", false
		}
	}
	return p, true
}

func splitNul(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	parts := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func joinNul(paths []string) []byte {
	var b bytes.Buffer
	for _, p := range paths {
		b.WriteString(p)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func Stage(ctx context.Context, g Git, dirty []string) (bool, error) {
	seen := map[string]bool{}
	var roots []string
	for _, d := range dirty {
		if p, ok := cleanRel(d); ok && !seen[p] {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 {
		return false, nil
	}
	sort.Strings(roots)

	present := map[string]bool{}
	for _, p := range roots {
		abs := filepath.Join(g.WorkTree, filepath.FromSlash(p))
		info, err := os.Lstat(abs)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			present[p] = true
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() == ".git" {
				return nil
			}
			rel, rerr := filepath.Rel(g.WorkTree, path)
			if rerr != nil {
				return rerr
			}
			present[filepath.ToSlash(rel)] = true
			if len(present) > maxStagePaths {
				return ErrTooMany
			}
			return nil
		})
		if err != nil {
			return false, err
		}
	}

	tracked := map[string]bool{}
	for start := 0; start < len(roots); {
		end, size := start, 0
		for end < len(roots) && end-start < lsFilesChunk && size < lsFilesChunkSz {
			size += len(roots[end]) + 1
			end++
		}
		out, code, err := g.run(ctx, nil, append([]string{"ls-files", "-z", "--"}, roots[start:end]...)...)
		if code != 0 {
			return false, err
		}
		for _, p := range splitNul(out) {
			tracked[p] = true
		}
		start = end
	}

	var untracked []string
	for p := range present {
		if !tracked[p] {
			untracked = append(untracked, p)
		}
	}
	if len(untracked) > 0 {
		sort.Strings(untracked)
		out, code, err := g.run(ctx, joinNul(untracked), "check-ignore", "-z", "--stdin")
		if code != 0 && code != 1 {
			return false, err
		}
		for _, p := range splitNul(out) {
			delete(present, p)
		}
	}

	var remove, add []string
	for p := range tracked {
		if !present[p] {
			remove = append(remove, p)
		}
	}
	for p := range present {
		add = append(add, p)
	}
	sort.Strings(remove)
	sort.Strings(add)
	if len(remove) > 0 {
		if _, code, err := g.run(ctx, joinNul(remove), "update-index", "--force-remove", "-z", "--stdin"); code != 0 {
			return false, err
		}
	}
	if len(add) > 0 {
		if _, code, err := g.run(ctx, joinNul(add), "update-index", "--add", "--remove", "-z", "--stdin"); code != 0 {
			return false, err
		}
	}
	if _, code, _ := g.run(ctx, nil, "rev-parse", "-q", "--verify", "HEAD"); code != 0 {
		return true, nil
	}
	_, code, err := g.run(ctx, nil, "diff", "--cached", "--quiet", "HEAD")
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, err
}
