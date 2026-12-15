package main

import (
	"os"
	"strings"
	"testing"
)

func TestUsageListsEveryCommand(t *testing.T) {
	usage := usageText()
	commands := []string{
		"init", "server", "setup", "status", "inspect", "logs", "doctor", "top",
		"new", "exec", "ssh", "stop", "pause", "resume", "snapshot", "fork",
		"run", "prompt", "interrupt", "desktop", "cdp", "verify", "browser",
		"pool", "playback", "bench", "events", "mcp", "forward", "accounts",
		"secrets", "rm", "update", "version",
	}
	for _, c := range commands {
		if !strings.Contains(usage, "\n  yass "+c+" ") {
			t.Errorf("usage has no line for `yass %s`", c)
		}
	}
	for _, want := range []string{
		"yass init --local",
		"yass init --lima",
		"yass secrets add",
		"yass secrets ls",
		"yass secrets rm",
		"yass setup [--browser]",
	} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage is missing %q", want)
		}
	}
}

func TestUsageRunLineMatchesRunFlags(t *testing.T) {
	var runLine string
	for _, line := range strings.Split(usageText(), "\n") {
		if strings.HasPrefix(line, "  yass run ") {
			runLine = line
		}
	}
	if runLine == "" {
		t.Fatal("usage has no `yass run` line")
	}
	if strings.Contains(runLine, "--network") {
		t.Errorf("usage offers --network on run, which run does not accept: %q", runLine)
	}
	for _, f := range []string{"--agent", "--from", "--timeout", "--rm", "--public", "--browser", "--ephemeral"} {
		if !strings.Contains(runLine, f) {
			t.Errorf("usage run line is missing %s: %q", f, runLine)
		}
	}
}

func TestHostLabel(t *testing.T) {
	cases := map[string]string{
		"darwin":  "your Mac",
		"linux":   "this machine",
		"windows": "this machine",
		"":        "this machine",
	}
	for goos, want := range cases {
		if got := hostLabel(goos); got != want {
			t.Errorf("hostLabel(%q) = %q, want %q", goos, got, want)
		}
	}
}

func TestCLITextUsesDollarsAndNoFixedOS(t *testing.T) {
	for _, file := range []string{"main.go", "observability.go", "browser.go", "pool.go", "update.go", "flags.go", "signals.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "₹") {
			t.Errorf("%s still prints a rupee sign", file)
		}
		if strings.Contains(string(src), "on your Mac") {
			t.Errorf("%s still says \"on your Mac\" for every OS", file)
		}
	}
}
