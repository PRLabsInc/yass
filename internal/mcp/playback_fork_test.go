package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type forkAtFake struct {
	fakeClient
	source string
	req    protocol.PlaybackForkRequest
}

func (f *forkAtFake) PlaybackFork(ctx context.Context, idOrName string, req protocol.PlaybackForkRequest) (*protocol.PlaybackForkResponse, error) {
	f.source, f.req = idOrName, req
	return &protocol.PlaybackForkResponse{Sandbox: protocol.Sandbox{ID: "yx_9", Name: req.Name}, Source: idOrName, Checkpoint: "c5", Step: 4, Restored: protocol.PlaybackForkRestored, NotChanged: protocol.PlaybackForkNotChanged}, nil
}

func TestForkToolAtAStepPutsFilesBack(t *testing.T) {
	fake := &forkAtFake{}
	out, isErr := callNamed(t, fake, "yass_fork", map[string]any{"source": "alpha", "name": "alpha-b", "at_step": 5})
	if isErr {
		t.Fatalf("tool failed: %s", out)
	}
	if fake.source != "alpha" || fake.req.Step != 5 || fake.req.Name != "alpha-b" {
		t.Fatalf("wrong request: %q %+v", fake.source, fake.req)
	}
	var res protocol.PlaybackForkResponse
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Step != 4 || res.Sandbox.ID != "yx_9" || !strings.Contains(res.NotChanged, "packages") {
		t.Fatalf("the answer must name the step used and what was not put back: %s", out)
	}
}

func TestForkToolWithoutAStepIsAPlainFork(t *testing.T) {
	fake := &forkAtFake{}
	out, isErr := callNamed(t, fake, "yass_fork", map[string]any{"source": "alpha", "name": "alpha-c"})
	if isErr || fake.source != "" || !strings.Contains(out, "yx_3") {
		t.Fatalf("a fork without at_step must not restore files: %s", out)
	}
	plain := &fakeClient{}
	if out, isErr := callNamed(t, plain, "yass_fork", map[string]any{"source": "alpha", "at_step": 0}); !isErr || !strings.Contains(out, "cannot fork at a step") {
		t.Fatalf("a client without the route must say so: %s", out)
	}
}
