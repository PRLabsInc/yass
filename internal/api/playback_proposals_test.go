package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func (e *playbackEnv) propose(t *testing.T, name string, req protocol.PlaybackProposalRequest) int {
	t.Helper()
	resp := doAuthed(t, "POST", e.ts.URL+"/v1/sandboxes/"+name+"/playback/proposals", req)
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestPlaybackShowsProposedActionsThatDidNotRun(t *testing.T) {
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		return &protocol.ExecResponse{Stdout: "ok\n"}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")

	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo one"}); status != http.StatusOK {
		t.Fatalf("exec 1: %d %s", status, body)
	}
	for _, p := range []protocol.PlaybackProposalRequest{
		{ID: "t1", Event: protocol.PlaybackEventProposed, Tool: "mcp__yass__yass_exec", Command: "rm -rf build", Source: "claude"},
		{ID: "t2", Event: protocol.PlaybackEventProposed, Tool: "mcp__yass__yass_exec", Command: "echo two", Source: "claude"},
		{ID: "t3", Event: protocol.PlaybackEventProposed, Tool: "mcp__yass__yass_exec", Command: "echo three", Source: "claude"},
		{ID: "t4", Event: protocol.PlaybackEventProposed, Tool: "mcp__yass__yass_exec", Command: "curl -s example.invalid", Source: "claude"},
		{ID: "t1", Event: protocol.PlaybackEventProposed, Tool: "mcp__yass__yass_exec", Command: "sent twice", Source: "claude"},
	} {
		if status := env.propose(t, "alpha", p); status != http.StatusNoContent {
			t.Fatalf("propose %s: status %d", p.ID, status)
		}
	}
	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo two"}); status != http.StatusOK {
		t.Fatalf("exec 2: %d %s", status, body)
	}
	if status := env.propose(t, "alpha", protocol.PlaybackProposalRequest{ID: "t3", Event: protocol.PlaybackEventRan}); status != http.StatusNoContent {
		t.Fatalf("ran: status %d", status)
	}
	if status := env.propose(t, "alpha", protocol.PlaybackProposalRequest{ID: "t4", Event: protocol.PlaybackEventBlocked, Reason: "reaches outside the sandbox"}); status != http.StatusNoContent {
		t.Fatalf("blocked: status %d", status)
	}

	for _, id := range []string{"t5", "t6"} {
		if status := env.propose(t, "alpha", protocol.PlaybackProposalRequest{ID: id, Event: protocol.PlaybackEventProposed, Command: "echo again", Source: "claude"}); status != http.StatusNoContent {
			t.Fatalf("propose %s: status %d", id, status)
		}
	}
	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo again"}); status != http.StatusOK {
		t.Fatalf("exec 3: %d %s", status, body)
	}
	again := env.playback(t, "alpha", "").NotRun
	if len(again) != 3 || again[2].ID != "t5" || again[2].AfterStep != 2 {
		t.Fatalf("the earlier of two identical proposals should stay as not run: %+v", again)
	}

	out := env.playback(t, "alpha", "")
	out.NotRun = out.NotRun[:2]
	if len(out.NotRun) != 2 {
		t.Fatalf("not run: got %d entries, want 2: %+v", len(out.NotRun), out.NotRun)
	}
	first, second := out.NotRun[0], out.NotRun[1]
	if first.ID != "t1" || first.Command != "rm -rf build" || first.Status != protocol.PlaybackProposalNotRun || first.AfterStep != 1 || first.Source != "claude" {
		t.Fatalf("first entry is wrong: %+v", first)
	}
	if second.ID != "t4" || second.Status != protocol.PlaybackProposalBlocked || second.Reason != "reaches outside the sandbox" || second.AfterStep != 1 {
		t.Fatalf("second entry is wrong: %+v", second)
	}
	if out.Summary.Steps != 3 {
		t.Fatalf("steps: got %d, want 3", out.Summary.Steps)
	}
}

func TestPlaybackProposalRejectsBadInput(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "alpha")
	for name, p := range map[string]protocol.PlaybackProposalRequest{
		"no id":         {Event: protocol.PlaybackEventProposed, Command: "ls"},
		"no command":    {ID: "a", Event: protocol.PlaybackEventProposed},
		"unknown event": {ID: "a", Event: "denied", Command: "ls"},
		"long id":       {ID: strings.Repeat("x", 201), Event: protocol.PlaybackEventRan},
	} {
		if status := env.propose(t, "alpha", p); status != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", name, status)
		}
	}
	if status := env.propose(t, "missing", protocol.PlaybackProposalRequest{ID: "a", Event: protocol.PlaybackEventRan}); status != http.StatusNotFound {
		t.Fatalf("missing sandbox: status %d, want 404", status)
	}
	if out := env.playback(t, "alpha", ""); len(out.NotRun) != 0 {
		t.Fatalf("nothing should be stored: %+v", out.NotRun)
	}
}
