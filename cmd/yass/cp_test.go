package main

import (
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/filecopy"
)

func TestParseCpArgs(t *testing.T) {
	src, dst, ex, err := parseCpArgs([]string{"--exclude", ".git", "./app", "-x", "node_modules", "box:/workspace/app", "--exclude=.env"})
	if err != nil || src != "./app" || dst != "box:/workspace/app" || strings.Join(ex, ",") != ".git,node_modules,.env" {
		t.Fatalf("src %q dst %q ex %v err %v", src, dst, ex, err)
	}
	src, dst, _, err = parseCpArgs([]string{"-", "box:/workspace"})
	if err != nil || src != "-" || dst != "box:/workspace" {
		t.Fatalf("stdin form: %q %q %v", src, dst, err)
	}
	for _, bad := range [][]string{{}, {"one"}, {"a", "b", "c"}, {"a", "b", "--exclude"}} {
		if _, _, _, err := parseCpArgs(bad); err == nil {
			t.Fatalf("%v was accepted", bad)
		}
	}
}

func TestCpSummary(t *testing.T) {
	for want, sum := range map[string]filecopy.Summary{
		"✓ Copied 1 file to box:/workspace/a.txt":                                            {Files: 1, Target: "box:/workspace/a.txt"},
		"✓ Copied 12 files to ./out (2 skipped: special files and links that point outside)": {Files: 12, Skipped: 2, Target: "./out"},
		"✓ Copied the archive to box:/workspace/repo":                                        {Target: "box:/workspace/repo"},
	} {
		if got := cpSummary(sum); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}
