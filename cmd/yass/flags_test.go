package main

import (
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
)

func newTestFlagSet() (*flag.FlagSet, *bool, *bool, *string, *int) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	browser := fs.Bool("browser", false, "")
	rm := fs.Bool("rm", false, "")
	from := fs.String("from", "", "")
	timeout := fs.Int("timeout", 60, "")
	return fs, browser, rm, from, timeout
}

func TestParseFlagsAcceptsFlagsAnywhere(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		wantPos     []string
		wantBrowser bool
		wantRm      bool
		wantFrom    string
		wantTimeout int
		wantErr     bool
	}{
		{name: "no args", args: nil, wantTimeout: 60},
		{name: "flags first", args: []string{"--browser", "--from", "snap", "box"}, wantPos: []string{"box"}, wantBrowser: true, wantFrom: "snap", wantTimeout: 60},
		{name: "flags last", args: []string{"box", "--from", "snap", "--browser"}, wantPos: []string{"box"}, wantBrowser: true, wantFrom: "snap", wantTimeout: 60},
		{name: "flags between positionals", args: []string{"one", "--rm", "two", "--timeout", "5", "three"}, wantPos: []string{"one", "two", "three"}, wantRm: true, wantTimeout: 5},
		{name: "bool flag does not eat the next positional", args: []string{"--browser", "box"}, wantPos: []string{"box"}, wantBrowser: true, wantTimeout: 60},
		{name: "single dash and equals forms", args: []string{"box", "-from=snap", "-timeout=9", "-browser=true"}, wantPos: []string{"box"}, wantBrowser: true, wantFrom: "snap", wantTimeout: 9},
		{name: "explicit false bool", args: []string{"box", "--rm=false"}, wantPos: []string{"box"}, wantTimeout: 60},
		{name: "double dash ends flags", args: []string{"--rm", "--", "--browser", "-x"}, wantPos: []string{"--browser", "-x"}, wantRm: true, wantTimeout: 60},
		{name: "double dash after a positional", args: []string{"box", "--", "--rm"}, wantPos: []string{"box", "--rm"}, wantTimeout: 60},
		{name: "prompt that starts with a dash and has spaces", args: []string{"- fix the bug", "--rm"}, wantPos: []string{"- fix the bug"}, wantRm: true, wantTimeout: 60},
		{name: "lone dash is positional", args: []string{"-", "--rm"}, wantPos: []string{"-"}, wantRm: true, wantTimeout: 60},
		{name: "value flag at the end takes nothing", args: []string{"box", "--from"}, wantErr: true},
		{name: "unknown flag after positional is an error", args: []string{"box", "--nope"}, wantErr: true},
		{name: "unknown flag before positional is an error", args: []string{"--nope", "box"}, wantErr: true},
		{name: "bad value is an error", args: []string{"box", "--timeout", "soon"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, browser, rm, from, timeout := newTestFlagSet()
			err := parseFlags(fs, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseFlags(%q) = nil error, want an error (positionals %q)", tc.args, fs.Args())
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFlags(%q): %v", tc.args, err)
			}
			if len(fs.Args())+len(tc.wantPos) > 0 && !reflect.DeepEqual(fs.Args(), tc.wantPos) {
				t.Errorf("positionals = %q, want %q", fs.Args(), tc.wantPos)
			}
			if *browser != tc.wantBrowser || *rm != tc.wantRm || *from != tc.wantFrom || *timeout != tc.wantTimeout {
				t.Errorf("flags = browser:%v rm:%v from:%q timeout:%d, want browser:%v rm:%v from:%q timeout:%d",
					*browser, *rm, *from, *timeout, tc.wantBrowser, tc.wantRm, tc.wantFrom, tc.wantTimeout)
			}
		})
	}
}

func TestParseFlagsBeforeCommandLeavesTheCommandAlone(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		wantPos     []string
		wantTimeout int
		wantFrom    string
	}{
		{name: "command flags are not ours", args: []string{"box", "ls", "-la"}, wantPos: []string{"box", "ls", "-la"}, wantTimeout: 60},
		{name: "flags before the target", args: []string{"--timeout", "5", "box", "ls", "-la"}, wantPos: []string{"box", "ls", "-la"}, wantTimeout: 5},
		{name: "flags right after the target", args: []string{"box", "--timeout", "5", "--from=x", "ls", "-la"}, wantPos: []string{"box", "ls", "-la"}, wantTimeout: 5, wantFrom: "x"},
		{name: "our flag names inside the command stay there", args: []string{"box", "run", "--timeout", "5"}, wantPos: []string{"box", "run", "--timeout", "5"}, wantTimeout: 60},
		{name: "unknown dash token after the target starts the command", args: []string{"box", "-c", "echo hi"}, wantPos: []string{"box", "-c", "echo hi"}, wantTimeout: 60},
		{name: "double dash in the command", args: []string{"box", "--", "--timeout", "5"}, wantPos: []string{"box", "--timeout", "5"}, wantTimeout: 60},
		{name: "command keeps its own double dash", args: []string{"box", "npm", "test", "--", "--watch"}, wantPos: []string{"box", "npm", "test", "--", "--watch"}, wantTimeout: 60},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, _, _, from, timeout := newTestFlagSet()
			if err := parseFlagsBeforeCommand(fs, tc.args, 1); err != nil {
				t.Fatalf("parseFlagsBeforeCommand(%q): %v", tc.args, err)
			}
			if !reflect.DeepEqual(fs.Args(), tc.wantPos) {
				t.Errorf("positionals = %q, want %q", fs.Args(), tc.wantPos)
			}
			if *timeout != tc.wantTimeout || *from != tc.wantFrom {
				t.Errorf("timeout = %d from = %q, want %d %q", *timeout, *from, tc.wantTimeout, tc.wantFrom)
			}
		})
	}
}

func TestReorderFlagsTable(t *testing.T) {
	bools := map[string]bool{"f": true, "json": true}
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"empty", nil, nil},
		{"positional then flags", []string{"box", "-f", "--tail", "50"}, []string{"-f", "--tail", "50", "box"}},
		{"bool keeps the positional", []string{"--json", "box"}, []string{"--json", "box"}},
		{"equals form", []string{"box", "--source=browser"}, []string{"--source=browser", "box"}},
		{"double dash", []string{"-f", "--", "-x", "box"}, []string{"-f", "--", "-x", "box"}},
		{"unlisted flag takes a value", []string{"box", "--sandbox", "a", "b"}, []string{"--sandbox", "a", "box", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reorderFlags(tc.args, bools); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("reorderFlags(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestHoistFlagsKeepsDashPromptsAfterTheFirstPrompt(t *testing.T) {
	kind := func(name string) (bool, bool) { return name == "rm", false }
	out, missing := hoistFlagsWith([]string{"task one", "-5", "--verbose", "--rm"}, kind, 0, true)
	want := []string{"--rm", "task one", "-5", "--verbose"}
	if missing != "" || strings.Join(out, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q missing %q, want %q", out, missing, want)
	}
}
