package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestParseBrowserToolArgs(t *testing.T) {
	cases := []struct {
		tool string
		argv []string
		want map[string]any
	}{
		{"navigate", []string{"http://localhost:3000"}, map[string]any{"url": "http://localhost:3000"}},
		{"snapshot", nil, map[string]any{}},
		{"snapshot", []string{"--depth", "3"}, map[string]any{"depth": 3.0}},
		{"click", []string{"e7", "--doubleClick", "--button=right"}, map[string]any{"target": "e7", "doubleClick": true, "button": "right"}},
		{"type", []string{"e4", "Ada Lovelace", "--submit"}, map[string]any{"target": "e4", "text": "Ada Lovelace", "submit": true}},
		{"type", []string{"e4", "--", "--not-a-flag"}, map[string]any{"target": "e4", "text": "--not-a-flag"}},
		{"select_option", []string{"e9", "red", "blue"}, map[string]any{"target": "e9", "values": []any{"red", "blue"}}},
		{"console_messages", []string{"--level", "error", "--all=false"}, map[string]any{"level": "error", "all": false}},
		{"tabs", []string{"new", "--url", "http://localhost:8000"}, map[string]any{"action": "new", "url": "http://localhost:8000"}},
		{"tabs", []string{"close", "--index", "1"}, map[string]any{"action": "close", "index": 1.0}},
		{"browser_wait_for", []string{"--text", "Saved", "--time", "2.5"}, map[string]any{"text": "Saved", "time": 2.5}},
		{"fill_form", []string{"--json", `{"fields":[{"target":"e4","name":"Name","type":"textbox","value":"Ada"}]}`}, map[string]any{"fields": []any{map[string]any{"target": "e4", "name": "Name", "type": "textbox", "value": "Ada"}}}},
	}
	for _, tc := range cases {
		tool, ok := protocol.FindBrowserTool(tc.tool)
		if !ok {
			t.Fatalf("tool %s not found", tc.tool)
		}
		got, err := parseBrowserToolArgs(tool, tc.argv)
		if err != nil {
			t.Fatalf("%s %v: %v", tc.tool, tc.argv, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s %v = %#v, want %#v", tc.tool, tc.argv, got, tc.want)
		}
	}
}

func TestParseBrowserToolArgsRejectsBadInput(t *testing.T) {
	cases := []struct {
		tool string
		argv []string
		want string
	}{
		{"navigate", nil, "needs <url>"},
		{"click", []string{"e7", "extra"}, "unexpected argument"},
		{"click", []string{"e7", "--filename", "x"}, "no option --filename"},
		{"snapshot", []string{"--depth", "deep"}, "needs a number"},
		{"snapshot", []string{"--depth"}, "needs a value"},
		{"type", []string{"e4", "hi", "--json", `{"filename":"x"}`}, `no argument "filename"`},
		{"type", []string{"e4", "hi", "--json", "nope"}, "not a JSON object"},
	}
	for _, tc := range cases {
		tool, _ := protocol.FindBrowserTool(tc.tool)
		_, err := parseBrowserToolArgs(tool, tc.argv)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s %v: error = %v, want it to contain %q", tc.tool, tc.argv, err, tc.want)
		}
	}
}

func TestBrowserUsageListsEveryTool(t *testing.T) {
	usage := browserUsage()
	for _, tool := range protocol.BrowserTools {
		if !strings.Contains(usage, "\n  "+tool.ShortName()) {
			t.Fatalf("usage is missing %s:\n%s", tool.ShortName(), usage)
		}
	}
}
