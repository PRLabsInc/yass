package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func (e *playbackEnv) forkAt(t *testing.T, name string, req protocol.PlaybackForkRequest) (int, protocol.PlaybackForkResponse, string) {
	t.Helper()
	resp := doAuthed(t, "POST", e.ts.URL+"/v1/sandboxes/"+name+"/playback/fork", req)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out protocol.PlaybackForkResponse
	if resp.StatusCode == http.StatusCreated {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode fork: %v", err)
		}
	}
	return resp.StatusCode, out, string(raw)
}

func playbackForkEnv(t *testing.T) (*playbackEnv, *fakeGit, map[int]string) {
	t.Helper()
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		if strings.HasPrefix(req.Command, "write ") {
			f := []protocol.PlaybackFile{{Path: strings.TrimPrefix(req.Command, "write "), Status: protocol.PlaybackFileAdded, Added: 1}}
			git.change(f, f)
		}
		return &protocol.ExecResponse{Stdout: "ok\n"}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")
	for _, c := range []string{"write a.txt", "look", "write b.txt"} {
		if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: c}); status != http.StatusOK {
			t.Fatalf("exec %q: %d %s", c, status, body)
		}
	}
	saved := map[int]string{}
	for _, step := range env.playback(t, "alpha", "").Steps {
		for _, cp := range step.Checkpoints {
			saved[step.Seq] = cp.ID
		}
	}
	if saved[1] == "" || saved[3] == "" || saved[2] != "" {
		t.Fatalf("want file states at steps 1 and 3 only: %v", saved)
	}
	return env, git, saved
}

func TestPlaybackForkPutsFilesBackToAStep(t *testing.T) {
	env, git, saved := playbackForkEnv(t)

	status, out, body := env.forkAt(t, "alpha", protocol.PlaybackForkRequest{Step: 2, Name: "alpha-step-2"})
	if status != http.StatusCreated {
		t.Fatalf("fork at step 2: %d %s", status, body)
	}
	if out.Checkpoint != saved[1] || out.Step != 1 || out.Source != "alpha" || out.Sandbox.Name != "alpha-step-2" || out.Sandbox.Status != "running" {
		t.Fatalf("fork at step 2 used the wrong file state: %+v", out)
	}
	if out.Restored != protocol.PlaybackForkRestored || out.NotChanged != protocol.PlaybackForkNotChanged {
		t.Fatalf("the answer must say what was and was not put back: %+v", out)
	}
	git.mu.Lock()
	restores := append([]string(nil), git.restores...)
	var script string
	for _, c := range git.internal {
		if strings.Contains(c, "g read-tree --reset") {
			script = c
		}
	}
	git.mu.Unlock()
	if len(restores) != 1 || restores[0] != out.Sandbox.ID {
		t.Fatalf("the restore must run once, in the fork: %v", restores)
	}
	if !strings.Contains(script, "cp='"+saved[1]+"'") {
		t.Fatalf("the restore script does not name the file state:\n%s", script)
	}
	got := env.playback(t, "alpha", "")
	if len(got.Steps) != 3 {
		t.Fatalf("the source must be unchanged: %d steps", len(got.Steps))
	}
	if len(got.Forks) != 1 || got.Forks[0].Name != "alpha-step-2" || got.Forks[0].Step != 1 || got.Forks[0].Checkpoint != saved[1] || got.ForkedFrom != nil {
		t.Fatalf("the source must list its fork and the step it came from: %+v", got.Forks)
	}
	if from := env.playback(t, "alpha-step-2", "").ForkedFrom; from == nil || from.Name != "alpha" || from.Step != 1 || from.Checkpoint != saved[1] {
		t.Fatalf("the fork must say where it came from: %+v", from)
	}

	status, out, body = env.forkAt(t, "alpha", protocol.PlaybackForkRequest{Checkpoint: saved[3][:12]})
	if status != http.StatusCreated || out.Checkpoint != saved[3] || out.Step != 3 {
		t.Fatalf("fork at a file state id: %d %s", status, body)
	}
}

func TestPlaybackForkIsRemovedWhenFilesCannotBePutBack(t *testing.T) {
	env, git, _ := playbackForkEnv(t)
	git.mu.Lock()
	git.restoreReply = api.PlaybackMarker + " error could not put the files back\n"
	git.mu.Unlock()

	status, _, body := env.forkAt(t, "alpha", protocol.PlaybackForkRequest{Step: 3, Name: "alpha-broken"})
	if status != http.StatusBadGateway || !strings.Contains(body, "could not put the files back") || !strings.Contains(body, "removed") {
		t.Fatalf("want a 502 that says the fork was removed: %d %s", status, body)
	}
	if status, _ := env.get(t, "/v1/sandboxes/alpha-broken", nil); status != http.StatusNotFound {
		t.Fatalf("the failed fork is still there: status %d", status)
	}
	if got := env.playback(t, "alpha", ""); len(got.Forks) != 0 {
		t.Fatalf("a removed fork must not be listed: %+v", got.Forks)
	}
}

func TestPlaybackForkRejectsBadInput(t *testing.T) {
	env, _, _ := playbackForkEnv(t)
	env.create(t, "empty")
	for name, c := range map[string]struct {
		sandbox string
		req     protocol.PlaybackForkRequest
		want    int
	}{
		"missing sandbox":    {"nope", protocol.PlaybackForkRequest{Step: 1}, http.StatusNotFound},
		"bad id":             {"alpha", protocol.PlaybackForkRequest{Checkpoint: "not-hex"}, http.StatusBadRequest},
		"unknown id":         {"alpha", protocol.PlaybackForkRequest{Checkpoint: strings.Repeat("ef", 20)}, http.StatusNotFound},
		"negative step":      {"alpha", protocol.PlaybackForkRequest{Step: -1}, http.StatusBadRequest},
		"nothing saved yet":  {"empty", protocol.PlaybackForkRequest{Step: 5}, http.StatusConflict},
		"name already taken": {"alpha", protocol.PlaybackForkRequest{Step: 3, Name: "empty"}, http.StatusConflict},
	} {
		if status, _, body := env.forkAt(t, c.sandbox, c.req); status != c.want {
			t.Fatalf("%s: status %d, want %d: %s", name, status, c.want, body)
		}
	}
}

func TestPlaybackForkRestoresRealFilesAndKeepsRecording(t *testing.T) {
	env, work := newExportEnv(t)
	env.create(t, "alpha")
	for _, c := range []string{
		`printf 'ignored/\n' > .gitignore && mkdir ignored && echo keep > ignored/big.bin && echo one > a.txt && echo base > b.txt`,
		`echo two >> a.txt && echo new > c.txt`,
		`rm b.txt && echo three >> a.txt && mkdir sub && echo late > sub/d.txt && echo more >> ignored/big.bin`,
	} {
		if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: c}); status != http.StatusOK {
			t.Fatalf("exec %q: %d %s", c, status, body)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "unsaved.txt"), []byte("made after the last step\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	status, out, body := env.forkAt(t, "alpha", protocol.PlaybackForkRequest{Step: 2, Name: "alpha-b"})
	if status != http.StatusCreated || out.Step != 2 {
		t.Fatalf("fork at step 2: %d %s", status, body)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(work, name))
		if err != nil {
			return "missing"
		}
		return string(data)
	}
	for name, want := range map[string]string{
		"a.txt":           "one\ntwo\n",
		"b.txt":           "base\n",
		"c.txt":           "new\n",
		"sub/d.txt":       "missing",
		"unsaved.txt":     "missing",
		"ignored/big.bin": "keep\nmore\n",
	} {
		if got := read(name); got != want {
			t.Fatalf("%s after the fork = %q, want %q", name, got, want)
		}
	}

	if status, body := env.exec(t, "alpha-b", protocol.ExecRequest{Command: `echo forked >> a.txt`}); status != http.StatusOK {
		t.Fatalf("exec in the fork: %d %s", status, body)
	}
	pb := env.playback(t, "alpha-b", "")
	if len(pb.Steps) != 1 || len(pb.Steps[0].Checkpoints) != 1 || len(pb.Files) != 1 || pb.Files[0].Path != "a.txt" || pb.Files[0].Added != 1 || pb.Files[0].Removed != 0 {
		t.Fatalf("the fork's own record must start at the restored files and show only its change: steps %+v files %+v", pb.Steps, pb.Files)
	}
}
