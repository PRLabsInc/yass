package container

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutFileScriptWritesTheFileWithItsMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "bin", "tool")
	script, err := putFileScript(target, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", script)
	cmd.Stdin = strings.NewReader("payload")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script: %v: %s", err, out)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "payload" {
		t.Fatalf("content = %q err = %v", data, err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v err = %v", info.Mode().Perm(), err)
	}
	entries, _ := os.ReadDir(filepath.Dir(target))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestPutFileScriptRejectsUnsafePaths(t *testing.T) {
	for _, p := range []string{"", "relative/path", "/ends/with/", "/has'quote", "/has\nnewline"} {
		if _, err := putFileScript(p, 0o644); err == nil {
			t.Fatalf("path %q was accepted", p)
		}
	}
}
