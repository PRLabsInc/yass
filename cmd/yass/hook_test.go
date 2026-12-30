package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func hookSample(event string) hookInput {
	in := hookInput{Event: event, SessionID: "s1", ToolName: "mcp__yass__yass_exec", ToolUseID: "toolu_1", Reason: "outside the task"}
	in.ToolInput.Sandbox = "alpha"
	in.ToolInput.Command = "rm -rf build"
	return in
}

func TestHookRequestMapsClaudeEvents(t *testing.T) {
	for event, want := range map[string]string{
		"PreToolUse":         protocol.PlaybackEventProposed,
		"PostToolUse":        protocol.PlaybackEventRan,
		"PostToolUseFailure": protocol.PlaybackEventRan,
		"PermissionDenied":   protocol.PlaybackEventBlocked,
	} {
		sandbox, req, ok := hookRequest(hookSample(event))
		if !ok || sandbox != "alpha" || req.Event != want || req.ID != "toolu_1" || req.Source != "claude" {
			t.Fatalf("%s: got %q %+v %v", event, sandbox, req, ok)
		}
		if (req.Command != "") != (want == protocol.PlaybackEventProposed) {
			t.Fatalf("%s: only a proposal carries the command: %+v", event, req)
		}
		if (req.Reason != "") != (want == protocol.PlaybackEventBlocked) {
			t.Fatalf("%s: only a blocked call carries the reason: %+v", event, req)
		}
	}
}

func TestHookRequestIgnoresOtherCalls(t *testing.T) {
	other := hookSample("PreToolUse")
	other.ToolName = "Bash"
	stop := hookSample("Stop")
	empty := hookSample("PreToolUse")
	empty.ToolInput.Command = ""
	for name, in := range map[string]hookInput{"another tool": other, "another event": stop, "no command": empty} {
		if _, _, ok := hookRequest(in); ok {
			t.Fatalf("%s should be ignored", name)
		}
	}
}

func TestHookRequestWithoutToolUseIDIsStableAcrossEvents(t *testing.T) {
	before, after := hookSample("PreToolUse"), hookSample("PostToolUse")
	before.ToolUseID, after.ToolUseID = "", ""
	_, a, _ := hookRequest(before)
	_, b, _ := hookRequest(after)
	if a.ID == "" || a.ID != b.ID {
		t.Fatalf("ids differ: %q and %q", a.ID, b.ID)
	}
	changed := before
	changed.ToolInput.Command = "ls"
	if _, c, _ := hookRequest(changed); c.ID == a.ID {
		t.Fatalf("a different command got the same id %q", c.ID)
	}
}

func TestHookInstallClaudeKeepsOtherSettingsAndRunsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{"model":"sample","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/bin/true"}]}]}}`
	if err := os.WriteFile(path, []byte(existing), 0o640); err != nil {
		t.Fatal(err)
	}
	added, err := hookInstallClaude(path, "/opt/it's here/yass")
	if err != nil || added != 4 {
		t.Fatalf("install: added %d, err %v", added, err)
	}
	raw, _ := os.ReadFile(path)
	var got struct {
		Model string `json:"model"`
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("settings are not JSON: %v", err)
	}
	if got.Model != "sample" || len(got.Hooks["PreToolUse"]) != 2 || got.Hooks["PreToolUse"][0].Hooks[0].Command != "/bin/true" {
		t.Fatalf("existing settings were not kept: %s", raw)
	}
	for _, event := range hookClaudeEvents {
		groups := got.Hooks[event]
		last := groups[len(groups)-1]
		if last.Matcher != hookMatcher || last.Hooks[0].Command != `'/opt/it'\''s here/yass' hook claude` {
			t.Fatalf("%s: wrong hook: %+v", event, last)
		}
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Fatalf("file mode changed to %v", info.Mode().Perm())
	}
	if again, err := hookInstallClaude(path, "/opt/it's here/yass"); err != nil || again != 0 {
		t.Fatalf("second install: added %d, err %v", again, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("second install rewrote the file")
	}
}

func TestHookInstallClaudeLeavesBrokenSettingsAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hookInstallClaude(path, "/usr/local/bin/yass"); err == nil {
		t.Fatal("want an error for a file that is not JSON")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{not json" {
		t.Fatalf("file was changed: %s", raw)
	}
	fresh := filepath.Join(t.TempDir(), "new", "settings.json")
	if added, err := hookInstallClaude(fresh, "/usr/local/bin/yass"); err != nil || added != 4 {
		t.Fatalf("fresh file: added %d, err %v", added, err)
	}
}

func TestPlaybackTimelineListsProposedCommandsThatDidNotRun(t *testing.T) {
	res := playbackSample()
	var plain bytes.Buffer
	writePlaybackTimeline(&plain, res)
	if strings.Contains(plain.String(), "did not run") {
		t.Fatalf("no proposals, so no section:\n%s", plain.String())
	}
	res.NotRun = []protocol.PlaybackProposal{
		{ID: "a", AfterStep: 2, Command: "rm -rf build", Status: protocol.PlaybackProposalNotRun},
		{ID: "b", AfterStep: 3, Command: "curl -s example.invalid", Status: protocol.PlaybackProposalBlocked},
	}
	var out bytes.Buffer
	writePlaybackTimeline(&out, res)
	for _, want := range []string{"Proposed by the agent, did not run:", "after step 2  not run   rm -rf build", "after step 3  blocked   curl -s example.invalid"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}
