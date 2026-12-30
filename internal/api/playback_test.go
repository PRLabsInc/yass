package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
)

type playbackEnv struct {
	ts  *httptest.Server
	srv *api.Server
	st  *store.Store
	dir string
}

func newPlaybackEnv(t *testing.T, mb *runtime.MockBackend) *playbackEnv {
	t.Helper()
	return newPlaybackEnvWith(t, mb)
}

func newPlaybackEnvWith(t *testing.T, mb runtime.Backend) *playbackEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	srv := api.NewServer(st, mb, masterKey, "tok", dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &playbackEnv{ts: ts, srv: srv, st: st, dir: dir}
}

func (e *playbackEnv) create(t *testing.T, name string) protocol.Sandbox {
	t.Helper()
	resp := doAuthed(t, "POST", e.ts.URL+"/v1/sandboxes", map[string]any{"name": name})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create sandbox: status %d", resp.StatusCode)
	}
	var sb protocol.Sandbox
	if err := json.NewDecoder(resp.Body).Decode(&sb); err != nil {
		t.Fatalf("decode sandbox: %v", err)
	}
	return sb
}

func (e *playbackEnv) exec(t *testing.T, name string, req protocol.ExecRequest) (int, string) {
	t.Helper()
	resp := doAuthed(t, "POST", e.ts.URL+"/v1/sandboxes/"+name+"/exec", req)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (e *playbackEnv) get(t *testing.T, path string, out any) (int, string) {
	t.Helper()
	resp := doAuthed(t, "GET", e.ts.URL+path, nil)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode, string(raw)
}

func (e *playbackEnv) playback(t *testing.T, name, query string) protocol.PlaybackResponse {
	t.Helper()
	var out protocol.PlaybackResponse
	if status, body := e.get(t, "/v1/sandboxes/"+name+"/playback"+query, &out); status != http.StatusOK {
		t.Fatalf("playback %s%s: status %d: %s", name, query, status, body)
	}
	return out
}

type fakeGit struct {
	mu           sync.Mutex
	installed    bool
	head         int
	pending      []protocol.PlaybackFile
	net          []protocol.PlaybackFile
	checkpoints  int
	internal     []string
	commands     []protocol.ExecRequest
	answered     chan struct{}
	diffReply    string
	blameReply   string
	restoreReply string
	restores     []string
	user         func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error)
	gate         func()
}

func newFakeGit() *fakeGit {
	return &fakeGit{installed: true, answered: make(chan struct{}, 64)}
}

func fakeHash(n int) string {
	return strings.Repeat(fmt.Sprintf("%02x", n), 20)
}

func fakeDiffBody(files []protocol.PlaybackFile) string {
	var b strings.Builder
	for _, f := range files {
		letter := "M"
		switch f.Status {
		case protocol.PlaybackFileAdded:
			letter = "A"
		case protocol.PlaybackFileDeleted:
			letter = "D"
		}
		b.WriteString(":100644 100644 " + fakeHash(1) + " " + fakeHash(2) + " " + letter + "\x00" + f.Path + "\x00")
	}
	for _, f := range files {
		b.WriteString(fmt.Sprintf("%d\t%d\t%s\x00", f.Added, f.Removed, f.Path))
	}
	return b.String()
}

func (f *fakeGit) change(files, net []protocol.PlaybackFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = files
	f.net = net
}

func (f *fakeGit) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.internal...)
}

func (f *fakeGit) reply(diff, blame string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diffReply = diff
	f.blameReply = blame
}

func (f *fakeGit) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkpoints, len(f.commands)
}

func (f *fakeGit) exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	if !strings.HasPrefix(req.Command, "M="+api.PlaybackMarker+"\n") {
		f.mu.Lock()
		f.commands = append(f.commands, req)
		user := f.user
		f.mu.Unlock()
		if user != nil {
			return user(ctx, req)
		}
		return &protocol.ExecResponse{Stdout: "ran " + req.Command + "\n"}, nil
	}
	f.mu.Lock()
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		gate()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.internal = append(f.internal, req.Command)
	if !f.installed {
		return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " nogit\n"}, nil
	}
	switch {
	case strings.Contains(req.Command, "g blame --porcelain"):
		return &protocol.ExecResponse{Stdout: f.blameReply}, nil
	case strings.Contains(req.Command, "g diff --no-color"):
		return &protocol.ExecResponse{Stdout: f.diffReply}, nil
	case strings.Contains(req.Command, "g read-tree --reset"):
		f.restores = append(f.restores, id)
		if f.restoreReply != "" {
			return &protocol.ExecResponse{Stdout: f.restoreReply}, nil
		}
		return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " restored " + fakeHash(9) + "\n"}, nil
	}
	f.checkpoints++
	defer func() { f.answered <- struct{}{} }()
	if f.head == 0 {
		f.head = 1
		return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " base " + fakeHash(1) + "\n"}, nil
	}
	if f.pending == nil {
		return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " same " + fakeHash(f.head) + "\n"}, nil
	}
	old := f.head
	f.head++
	out := api.PlaybackMarker + " new " + fakeHash(f.head) + " " + fakeHash(old) + "\n" + fakeDiffBody(f.pending) + "==net\x00" + fakeDiffBody(f.net)
	f.pending = nil
	return &protocol.ExecResponse{Stdout: out}, nil
}

func (f *fakeGit) drain() {
	for {
		select {
		case <-f.answered:
		default:
			return
		}
	}
}

func TestPlaybackRecordsStepsInOrderWithoutEnv(t *testing.T) {
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		switch req.Command {
		case "false":
			return &protocol.ExecResponse{ExitCode: 2, Stderr: "boom\n"}, nil
		case "broken":
			return nil, errors.New("runtime is down")
		}
		return &protocol.ExecResponse{Stdout: "ran " + req.Command + "\n"}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	sb := env.create(t, "alpha")

	const secret = "SUPER_SECRET_ENV_VALUE_91c2"
	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo one", Env: map[string]string{"API_KEY": secret}}); status != http.StatusOK {
		t.Fatalf("exec 1: %d %s", status, body)
	}
	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "false"}); status != http.StatusOK || !strings.Contains(body, `"exit_code":2`) {
		t.Fatalf("exec 2: %d %s", status, body)
	}
	if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "broken"}); status != http.StatusInternalServerError {
		t.Fatalf("exec 3: status %d, want 500", status)
	}
	if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo four"}); status != http.StatusOK {
		t.Fatalf("exec 4: status %d", status)
	}

	out := env.playback(t, "alpha", "")
	if out.SandboxID != sb.ID || out.Name != "alpha" || !out.Recording || !out.FileStates || out.FileStatesReason != "" {
		t.Fatalf("unexpected header: %+v", out)
	}
	if out.Baseline != fakeHash(1) {
		t.Fatalf("baseline = %q", out.Baseline)
	}
	if len(out.Steps) != 4 {
		t.Fatalf("got %d steps, want 4", len(out.Steps))
	}
	want := []struct {
		command string
		status  string
		exit    int
	}{
		{"echo one", protocol.PlaybackStatusOK, 0},
		{"false", protocol.PlaybackStatusFailed, 2},
		{"broken", protocol.PlaybackStatusError, -1},
		{"echo four", protocol.PlaybackStatusOK, 0},
	}
	for i, w := range want {
		got := out.Steps[i]
		if got.Seq != i+1 || got.Command != w.command || got.Status != w.status || got.ExitCode != w.exit {
			t.Fatalf("step %d = %+v, want %+v", i+1, got, w)
		}
		if got.StartedAt.IsZero() || got.DurationMS < 0 || got.Checkpoints == nil {
			t.Fatalf("step %d misses timing or checkpoints: %+v", i+1, got)
		}
	}
	if out.Steps[0].Stdout != "ran echo one\n" || out.Steps[1].Stderr != "boom\n" || out.Steps[2].Error != "runtime is down" {
		t.Fatalf("output not recorded: %+v", out.Steps)
	}
	if out.Summary.Steps != 4 || out.Summary.FailedSteps != 2 || out.Summary.Checkpoints != 0 || out.Summary.FilesChanged != 0 {
		t.Fatalf("summary = %+v", out.Summary)
	}
	if out.Summary.FirstAt == nil || out.Summary.LastAt == nil || out.Summary.LastAt.Before(*out.Summary.FirstAt) {
		t.Fatalf("summary times = %+v", out.Summary)
	}
	if strings.Join(out.Summary.NotRecorded, "|") != "interactive shell sessions (yass ssh)|browser and computer actions" {
		t.Fatalf("not_recorded = %v", out.Summary.NotRecorded)
	}

	checkpoints, commands := git.counts()
	if commands != 4 {
		t.Fatalf("backend saw %d user commands, want 4", commands)
	}
	if checkpoints != 8 {
		t.Fatalf("playback ran %d extra execs for 4 unchanged steps, want 8", checkpoints)
	}

	_, raw := env.get(t, "/v1/sandboxes/alpha/playback", nil)
	if strings.Contains(raw, secret) || strings.Contains(raw, "API_KEY") {
		t.Fatalf("env leaked into the playback response")
	}
	for _, name := range []string{"test.db", "test.db-wal"} {
		data, err := os.ReadFile(filepath.Join(env.dir, name))
		if err != nil {
			continue
		}
		if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte("API_KEY")) {
			t.Fatalf("env was stored in %s", name)
		}
	}
	for _, name := range []string{"test.db", "test.db-wal"} {
		data, _ := os.ReadFile(filepath.Join(env.dir, name))
		if bytes.Contains(data, []byte(api.PlaybackMarker)) {
			t.Fatalf("an internal playback command was stored in %s", name)
		}
	}
}

func TestPlaybackCapsOutput(t *testing.T) {
	big := strings.Repeat("a", 50*1024) + strings.Repeat("z", 50*1024)
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		if req.Command == "big" {
			return &protocol.ExecResponse{Stdout: big, Stderr: "short"}, nil
		}
		return &protocol.ExecResponse{Stdout: strings.Repeat("b", protocol.PlaybackMaxOutputBytes)}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")
	status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "big"})
	if status != http.StatusOK || len(body) < len(big) {
		t.Fatalf("the exec response itself must stay complete: %d, %d bytes", status, len(body))
	}
	env.exec(t, "alpha", protocol.ExecRequest{Command: "exact"})

	out := env.playback(t, "alpha", "")
	first := out.Steps[0]
	if !first.Truncated || len(first.Stdout) > protocol.PlaybackMaxOutputBytes || len(first.Stdout) < protocol.PlaybackMaxOutputBytes-8 {
		t.Fatalf("stdout kept %d bytes, truncated=%v", len(first.Stdout), first.Truncated)
	}
	if !strings.HasPrefix(first.Stdout, "aaaa") || !strings.HasSuffix(first.Stdout, "zzzz") || !strings.Contains(first.Stdout, "bytes cut by yass playback") {
		t.Fatalf("capped stdout must keep the start and the end")
	}
	if first.Stderr != "short" {
		t.Fatalf("stderr = %q", first.Stderr)
	}
	second := out.Steps[1]
	if second.Truncated || len(second.Stdout) != protocol.PlaybackMaxOutputBytes {
		t.Fatalf("output at the cap must be kept whole: %d bytes, truncated=%v", len(second.Stdout), second.Truncated)
	}

	kept, cut := api.PlaybackCapOutput(strings.Repeat("é", 40*1024))
	if !cut || len(kept) > protocol.PlaybackMaxOutputBytes || strings.ToValidUTF8(kept, "") != kept {
		t.Fatalf("capped output must stay valid UTF-8 within the cap, got %d bytes", len(kept))
	}
}

func TestPlaybackCutByShutdownIsNeverExitZero(t *testing.T) {
	for _, recording := range []bool{true, false} {
		t.Run(fmt.Sprintf("recording=%v", recording), func(t *testing.T) {
			shutdown, stop := context.WithCancel(context.Background())
			defer stop()
			git := newFakeGit()
			git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
				if req.Command == "sleep 330" {
					stop()
					return &protocol.ExecResponse{ExitCode: 0, Stdout: "partial\n"}, nil
				}
				return &protocol.ExecResponse{}, nil
			}
			env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
			env.srv.ConfigurePlayback(shutdown, recording)
			env.create(t, "alpha")

			status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "sleep 330"})
			if status != http.StatusInternalServerError || !strings.Contains(body, "cut off before the command finished") {
				t.Fatalf("a cut exec must not answer 200: %d %s", status, body)
			}
			if strings.Contains(body, "exit_code") {
				t.Fatalf("a cut exec must not report an exit code: %s", body)
			}

			out := env.playback(t, "alpha", "")
			if out.Recording != recording {
				t.Fatalf("recording = %v", out.Recording)
			}
			if !recording {
				if len(out.Steps) != 0 || out.FileStates || !strings.Contains(out.FileStatesReason, "--playback=false") {
					t.Fatalf("recording off must store nothing: %+v", out)
				}
				if checkpoints, _ := git.counts(); checkpoints != 0 {
					t.Fatalf("recording off still ran %d playback execs", checkpoints)
				}
				return
			}
			if len(out.Steps) != 1 {
				t.Fatalf("got %d steps", len(out.Steps))
			}
			step := out.Steps[0]
			if step.Status != protocol.PlaybackStatusCut || step.ExitCode != -1 || step.Stdout != "partial\n" || !strings.Contains(step.Error, "shutting down") {
				t.Fatalf("cut step = %+v", step)
			}
			if out.Summary.FailedSteps != 1 {
				t.Fatalf("summary = %+v", out.Summary)
			}
		})
	}
}

func TestPlaybackCutByCancelledRequest(t *testing.T) {
	started := make(chan struct{})
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		close(started)
		<-ctx.Done()
		return &protocol.ExecResponse{ExitCode: 0}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	payload, _ := json.Marshal(protocol.ExecRequest{Command: "claude -p long"})
	req, _ := http.NewRequestWithContext(ctx, "POST", env.ts.URL+"/v1/sandboxes/alpha/exec", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer tok")
	failed := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		failed <- err
	}()
	<-started
	git.drain()
	cancel()
	if err := <-failed; err == nil {
		t.Fatalf("the cancelled request must fail on the client")
	}
	<-git.answered

	out := env.playback(t, "alpha", "")
	if len(out.Steps) != 1 {
		t.Fatalf("got %d steps", len(out.Steps))
	}
	step := out.Steps[0]
	if step.Status != protocol.PlaybackStatusCut || step.ExitCode != -1 || !strings.Contains(step.Error, "cancelled") {
		t.Fatalf("cut step = %+v", step)
	}
}

func TestPlaybackUnfinishedStepAfterRestartIsCut(t *testing.T) {
	git := newFakeGit()
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	sb := env.create(t, "alpha")
	if _, err := env.st.BeginPlaybackStep(context.Background(), sb.ID, "sleep 330", time.Now()); err != nil {
		t.Fatalf("begin step: %v", err)
	}
	out := env.playback(t, "alpha", "")
	if len(out.Steps) != 1 {
		t.Fatalf("got %d steps", len(out.Steps))
	}
	step := out.Steps[0]
	if step.Status != protocol.PlaybackStatusCut || step.ExitCode != -1 || !strings.Contains(step.Error, "yassd stopped") {
		t.Fatalf("unfinished step = %+v", step)
	}
	if out.Summary.FailedSteps != 1 {
		t.Fatalf("summary = %+v", out.Summary)
	}
}

func TestPlaybackCheckpointKinds(t *testing.T) {
	ticks := make(chan time.Time)
	release := make(chan struct{})
	running := make(chan struct{})
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		switch req.Command {
		case "write a":
			git.change(
				[]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 3}},
				[]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 3}},
			)
		case "claude -p long":
			close(running)
			<-release
			git.change(
				[]protocol.PlaybackFile{{Path: "c.txt", Status: protocol.PlaybackFileAdded, Added: 1}, {Path: "gone.txt", Status: protocol.PlaybackFileDeleted, Removed: 4}},
				[]protocol.PlaybackFile{
					{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 5, Removed: 0},
					{Path: "b dir/b.txt", Status: protocol.PlaybackFileAdded, Added: 2},
					{Path: "c.txt", Status: protocol.PlaybackFileAdded, Added: 1},
					{Path: "gone.txt", Status: protocol.PlaybackFileDeleted, Removed: 4},
				},
			)
		}
		return &protocol.ExecResponse{}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return ticks, func() {} })
	env.create(t, "alpha")

	if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "write a"}); status != http.StatusOK {
		t.Fatalf("exec 1: %d %s", status, body)
	}

	git.change(
		[]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileModified, Added: 2, Removed: 1}},
		[]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 4}},
	)
	done := make(chan int, 1)
	go func() {
		status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "claude -p long"})
		done <- status
	}()
	<-running
	git.drain()
	git.change(
		[]protocol.PlaybackFile{{Path: "b dir/b.txt", Status: protocol.PlaybackFileAdded, Added: 2}},
		[]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 4}, {Path: "b dir/b.txt", Status: protocol.PlaybackFileAdded, Added: 2}},
	)
	ticks <- time.Now()
	<-git.answered
	ticks <- time.Now()
	<-git.answered

	live := env.playback(t, "alpha", "")
	if len(live.Steps) != 2 || live.Steps[1].Status != protocol.PlaybackStatusRunning {
		t.Fatalf("a step in flight must show as running: %+v", live.Steps)
	}

	close(release)
	if status := <-done; status != http.StatusOK {
		t.Fatalf("exec 2: status %d", status)
	}

	out := env.playback(t, "alpha", "")
	if len(out.Steps) != 2 {
		t.Fatalf("got %d steps", len(out.Steps))
	}
	one := out.Steps[0].Checkpoints
	if len(one) != 1 || one[0].Kind != protocol.PlaybackKindStep || one[0].Step != 1 || one[0].ID != fakeHash(2) || one[0].At.IsZero() {
		t.Fatalf("step 1 checkpoints = %+v", one)
	}
	if len(one[0].Files) != 1 || one[0].Files[0] != (protocol.PlaybackFile{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 3}) {
		t.Fatalf("step 1 files = %+v", one[0].Files)
	}
	two := out.Steps[1].Checkpoints
	if len(two) != 3 {
		t.Fatalf("step 2 has %d checkpoints, want outside, during, step: %+v", len(two), two)
	}
	kinds := []string{two[0].Kind, two[1].Kind, two[2].Kind}
	if strings.Join(kinds, ",") != "outside,during,step" {
		t.Fatalf("step 2 checkpoint kinds = %v", kinds)
	}
	for i, cp := range two {
		if cp.Step != 2 || cp.ID != fakeHash(3+i) {
			t.Fatalf("step 2 checkpoint %d = %+v", i, cp)
		}
	}
	if two[0].Files[0] != (protocol.PlaybackFile{Path: "a.txt", Status: protocol.PlaybackFileModified, Added: 2, Removed: 1}) {
		t.Fatalf("outside files = %+v", two[0].Files)
	}
	if two[1].Files[0].Path != "b dir/b.txt" || len(two[2].Files) != 2 || two[2].Files[1].Status != protocol.PlaybackFileDeleted {
		t.Fatalf("during/step files = %+v / %+v", two[1].Files, two[2].Files)
	}

	if out.Summary.Checkpoints != 4 || out.Summary.FilesChanged != 4 || out.Summary.Steps != 2 || out.Summary.FailedSteps != 0 {
		t.Fatalf("summary = %+v", out.Summary)
	}
	wantFiles := []protocol.PlaybackFile{
		{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 5, LastStep: 2, LastCheckpoint: fakeHash(3)},
		{Path: "b dir/b.txt", Status: protocol.PlaybackFileAdded, Added: 2, LastStep: 2, LastCheckpoint: fakeHash(4)},
		{Path: "c.txt", Status: protocol.PlaybackFileAdded, Added: 1, LastStep: 2, LastCheckpoint: fakeHash(5)},
		{Path: "gone.txt", Status: protocol.PlaybackFileDeleted, Removed: 4, LastStep: 2, LastCheckpoint: fakeHash(5)},
	}
	if len(out.Files) != len(wantFiles) {
		t.Fatalf("files = %+v", out.Files)
	}
	for i, w := range wantFiles {
		if out.Files[i] != w {
			t.Fatalf("file %d = %+v, want %+v", i, out.Files[i], w)
		}
	}
	if checkpoints, commands := git.counts(); commands != 2 || checkpoints != 6 {
		t.Fatalf("backend saw %d commands and %d playback execs, want 2 and 6", commands, checkpoints)
	}
}

func TestPlaybackOverlappingStepsAreLabeled(t *testing.T) {
	release := make(chan struct{})
	running := make(chan struct{})
	git := newFakeGit()
	change := func(path string) {
		files := []protocol.PlaybackFile{{Path: path, Status: protocol.PlaybackFileAdded, Added: 1}}
		git.change(files, files)
	}
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		switch req.Command {
		case "long":
			close(running)
			<-release
			change("late.txt")
		case "short":
			change("short.txt")
		}
		return &protocol.ExecResponse{}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return nil, func() {} })
	env.create(t, "alpha")

	done := make(chan int, 1)
	go func() {
		status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "long"})
		done <- status
	}()
	<-running
	change("early.txt")
	if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "short"}); status != http.StatusOK {
		t.Fatalf("short exec: status %d", status)
	}
	close(release)
	if status := <-done; status != http.StatusOK {
		t.Fatalf("long exec: status %d", status)
	}

	out := env.playback(t, "alpha", "")
	if len(out.Steps) != 2 || out.Steps[0].Command != "long" || out.Steps[1].Command != "short" {
		t.Fatalf("steps = %+v", out.Steps)
	}
	long, short := out.Steps[0].Checkpoints, out.Steps[1].Checkpoints
	if len(long) != 2 || long[0].Kind != protocol.PlaybackKindDuring || long[0].Files[0].Path != "early.txt" || long[0].ConcurrentSteps != nil {
		t.Fatalf("a change seen while step 1 was running must be labeled during step 1: %+v", long)
	}
	if long[1].Kind != protocol.PlaybackKindStep || long[1].Files[0].Path != "late.txt" || long[1].ConcurrentSteps != nil {
		t.Fatalf("step 1 final checkpoint = %+v", long[1])
	}
	if len(short) != 1 || short[0].Kind != protocol.PlaybackKindStep || short[0].Files[0].Path != "short.txt" || len(short[0].ConcurrentSteps) != 1 || short[0].ConcurrentSteps[0] != 1 {
		t.Fatalf("step 2 checkpoint must name step 1 as running too: %+v", short)
	}
}

func TestPlaybackReadDoesNotWaitForACheckpoint(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	git := newFakeGit()
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")
	if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo one"}); status != http.StatusOK {
		t.Fatalf("exec status %d", status)
	}
	var once sync.Once
	git.mu.Lock()
	git.gate = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	git.mu.Unlock()

	done := make(chan int, 1)
	go func() {
		status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo two"})
		done <- status
	}()
	<-entered
	out := env.playback(t, "alpha", "")
	if len(out.Steps) != 2 || out.Steps[1].Status != protocol.PlaybackStatusRunning || out.Steps[1].ExitCode != -1 {
		t.Fatalf("playback during a checkpoint = %+v", out.Steps)
	}
	close(release)
	if status := <-done; status != http.StatusOK {
		t.Fatalf("exec status %d", status)
	}
	if out = env.playback(t, "alpha", ""); out.Steps[1].Status != protocol.PlaybackStatusOK || out.Steps[1].ExitCode != 0 {
		t.Fatalf("finished step = %+v", out.Steps[1])
	}
}

func TestPlaybackWithoutGitStillRecordsSteps(t *testing.T) {
	git := newFakeGit()
	git.installed = false
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")
	env.create(t, "idle")
	if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: "echo one"}); status != http.StatusOK {
		t.Fatalf("exec status %d", status)
	}
	out := env.playback(t, "alpha", "")
	if out.FileStates || out.FileStatesReason != "git is not installed in the sandbox" || !out.Recording {
		t.Fatalf("file states = %v, reason = %q", out.FileStates, out.FileStatesReason)
	}
	if len(out.Steps) != 1 || out.Steps[0].Status != protocol.PlaybackStatusOK || len(out.Steps[0].Checkpoints) != 0 || out.Files == nil {
		t.Fatalf("steps = %+v", out.Steps)
	}
	if status, body := env.get(t, "/v1/sandboxes/alpha/playback/blame?path=a.txt", nil); status != http.StatusConflict || !strings.Contains(body, "no file states") {
		t.Fatalf("blame without file states: %d %s", status, body)
	}

	idle := env.playback(t, "idle", "")
	if idle.FileStates || !strings.Contains(idle.FileStatesReason, "no command has run") || len(idle.Steps) != 0 {
		t.Fatalf("idle sandbox = %+v", idle)
	}
	for _, query := range []string{"", "?from=7", "?output=false"} {
		if _, raw := env.get(t, "/v1/sandboxes/idle/playback"+query, nil); !strings.Contains(raw, `"steps":[]`) || !strings.Contains(raw, `"files":[]`) {
			t.Fatalf("playback%s of a sandbox with no steps must carry empty steps and files arrays: %s", query, raw)
		}
	}
	if _, raw := env.get(t, "/v1/sandboxes/alpha/playback?from=7", nil); !strings.Contains(raw, `"steps":[]`) {
		t.Fatalf("a page past the end must carry an empty steps array: %s", raw)
	}
	if _, raw := env.get(t, "/v1/sandboxes/alpha/playback", nil); !strings.Contains(raw, `"checkpoints":[]`) {
		t.Fatalf("a step without file states must carry an empty checkpoints array: %s", raw)
	}

	plain := newPlaybackEnv(t, &runtime.MockBackend{})
	plain.create(t, "alpha")
	if status, _ := plain.exec(t, "alpha", protocol.ExecRequest{Command: "echo one"}); status != http.StatusOK {
		t.Fatalf("exec status %d", status)
	}
	got := plain.playback(t, "alpha", "")
	if got.FileStates || !strings.Contains(got.FileStatesReason, "did not answer") || len(got.Steps) != 1 {
		t.Fatalf("unanswered file-state check = %+v", got)
	}
}

func TestPlaybackRowsRemovedOnSandboxDelete(t *testing.T) {
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		git.change([]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 1}}, []protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 1}})
		return &protocol.ExecResponse{}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	sb := env.create(t, "alpha")
	other := env.create(t, "other")
	env.exec(t, "alpha", protocol.ExecRequest{Command: "write"})
	env.exec(t, "other", protocol.ExecRequest{Command: "write"})

	ctx := context.Background()
	stats, _ := env.st.PlaybackStats(ctx, sb.ID)
	list, _ := env.st.ListPlaybackCheckpoints(ctx, sb.ID)
	state, _ := env.st.GetPlaybackState(ctx, sb.ID)
	if stats.Steps != 1 || len(list) != 2 || !state.Known {
		t.Fatalf("before delete: %d steps, %d checkpoints, state known=%v", stats.Steps, len(list), state.Known)
	}

	resp := doAuthed(t, "DELETE", env.ts.URL+"/v1/sandboxes/alpha", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status %d", resp.StatusCode)
	}
	stats, _ = env.st.PlaybackStats(ctx, sb.ID)
	list, _ = env.st.ListPlaybackCheckpoints(ctx, sb.ID)
	state, _ = env.st.GetPlaybackState(ctx, sb.ID)
	if stats.Steps != 0 || len(list) != 0 || state.Known {
		t.Fatalf("after delete: %d steps, %d checkpoints, state known=%v", stats.Steps, len(list), state.Known)
	}
	if status, _ := env.get(t, "/v1/sandboxes/alpha/playback", nil); status != http.StatusNotFound {
		t.Fatalf("playback of a deleted sandbox: status %d", status)
	}
	kept, _ := env.st.PlaybackStats(ctx, other.ID)
	if kept.Steps != 1 {
		t.Fatalf("deleting one sandbox removed another's steps")
	}
}

func TestPlaybackDiffAndBlameValidation(t *testing.T) {
	git := newFakeGit()
	git.user = func(ctx context.Context, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		git.change([]protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 2}}, []protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 2}})
		return &protocol.ExecResponse{}, nil
	}
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	env.create(t, "alpha")
	env.exec(t, "alpha", protocol.ExecRequest{Command: "write"})
	base := "/v1/sandboxes/alpha/playback"

	internalBefore := len(git.sent())
	bad := []struct {
		path string
		want int
	}{
		{"/diff", http.StatusBadRequest},
		{"/diff?checkpoint=HEAD", http.StatusBadRequest},
		{"/diff?checkpoint=abc", http.StatusBadRequest},
		{"/diff?checkpoint=" + url.QueryEscape(fakeHash(2)+"; touch /tmp/pwned"), http.StatusBadRequest},
		{"/diff?checkpoint=" + url.QueryEscape("$(id)"), http.StatusBadRequest},
		{"/diff?checkpoint=" + url.QueryEscape("--output=/etc/x"), http.StatusBadRequest},
		{"/diff?checkpoint=" + strings.ToUpper(fakeHash(2)[:38]) + "AB", http.StatusBadRequest},
		{"/diff?checkpoint=" + strings.Repeat("f", 40), http.StatusNotFound},
		{"/blame", http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("-rf"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("--contents=/etc/shadow"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("/etc/passwd"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("../../etc/passwd"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("a/../b"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("a.txt\nrm -rf /"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape("a\x00b"), http.StatusBadRequest},
		{"/blame?path=" + url.QueryEscape(strings.Repeat("a", 5000)), http.StatusBadRequest},
		{"/blame?path=a.txt&checkpoint=" + url.QueryEscape("x'y"), http.StatusBadRequest},
		{"/blame?path=a.txt&checkpoint=" + strings.Repeat("e", 40), http.StatusNotFound},
	}
	for _, tc := range bad {
		if status, body := env.get(t, base+tc.path, nil); status != tc.want {
			t.Fatalf("GET %s: status %d, want %d: %s", tc.path, status, tc.want, body)
		}
	}
	if len(git.sent()) != internalBefore {
		t.Fatalf("a rejected request still reached the sandbox")
	}
	if status, _ := env.get(t, "/v1/sandboxes/nope/playback", nil); status != http.StatusNotFound {
		t.Fatalf("unknown sandbox: status %d", status)
	}
	if status, _ := env.get(t, "/v1/sandboxes/nope/playback/diff?checkpoint="+fakeHash(2), nil); status != http.StatusNotFound {
		t.Fatalf("unknown sandbox diff: status %d", status)
	}

	git.reply(api.PlaybackMarker+" diff\ndiff --git a/a.txt b/a.txt\n+one\n+two\n", "")
	var diff protocol.PlaybackDiffResponse
	if status, body := env.get(t, base+"/diff?checkpoint="+fakeHash(2)[:12], &diff); status != http.StatusOK {
		t.Fatalf("diff: %d %s", status, body)
	}
	if diff.Checkpoint != fakeHash(2) || diff.Parent != fakeHash(1) || diff.Step != 1 || diff.Kind != protocol.PlaybackKindStep || diff.Truncated || !strings.HasPrefix(diff.Diff, "diff --git") {
		t.Fatalf("diff = %+v", diff)
	}
	git.reply(api.PlaybackMarker+" diff\n"+strings.Repeat("+line\n", 60*1024), "")
	if status, _ := env.get(t, base+"/diff?checkpoint="+fakeHash(2), &diff); status != http.StatusOK || !diff.Truncated || len(diff.Diff) != protocol.PlaybackMaxDiffBytes {
		t.Fatalf("large diff: status %d, truncated=%v, %d bytes", status, diff.Truncated, len(diff.Diff))
	}

	hostile := "it's $(touch /tmp/pwned) `id`; rm -rf ~ & \"x\".txt"
	git.reply("", api.PlaybackMarker+" blame\n"+
		fakeHash(1)+" 1 1 1\nauthor yass\nboundary\nfilename a.txt\n\told line\n"+
		fakeHash(2)+" 1 2 2\nauthor yass\nfilename a.txt\n\t"+fakeHash(9)+" 7 7 looks like a header\n"+
		fakeHash(2)+" 2 3\n\t\tindented\n"+
		fakeHash(7)+" 9 4 1\nfilename a.txt\n\tfrom an unknown commit\n")
	var blame protocol.PlaybackBlameResponse
	if status, body := env.get(t, base+"/blame?path="+url.QueryEscape(hostile), &blame); status != http.StatusOK {
		t.Fatalf("blame: %d %s", status, body)
	}
	all := git.sent()
	sent := all[len(all)-1]
	quoted := `path='it'\''s $(touch /tmp/pwned) ` + "`id`" + `; rm -rf ~ & "x".txt'` + "\n"
	if !strings.Contains(sent, quoted) {
		t.Fatalf("path was not passed as one quoted word:\n%s", sent)
	}
	if !strings.Contains(sent, `g blame --porcelain "$ckpt" -- "$path"`) || !strings.Contains(sent, "ckpt='"+fakeHash(2)+"'\n") {
		t.Fatalf("blame must pass the path after -- and a full checkpoint id:\n%s", sent)
	}
	if strings.Count(sent, "pwned") != 1 {
		t.Fatalf("hostile path appears outside its quoted assignment:\n%s", sent)
	}
	wantLines := []protocol.PlaybackBlameLine{
		{Line: 1, Text: "old line", Checkpoint: fakeHash(1), Step: 0, Kind: protocol.PlaybackKindBaseline},
		{Line: 2, Text: fakeHash(9) + " 7 7 looks like a header", Checkpoint: fakeHash(2), Step: 1, Kind: protocol.PlaybackKindStep},
		{Line: 3, Text: "\tindented", Checkpoint: fakeHash(2), Step: 1, Kind: protocol.PlaybackKindStep},
		{Line: 4, Text: "from an unknown commit", Checkpoint: fakeHash(7), Step: 0, Kind: protocol.PlaybackKindBaseline},
	}
	if blame.Path != hostile || blame.Checkpoint != fakeHash(2) || blame.Truncated || len(blame.Lines) != len(wantLines) {
		t.Fatalf("blame = %+v", blame)
	}
	for i, w := range wantLines {
		if blame.Lines[i] != w {
			t.Fatalf("blame line %d = %+v, want %+v", i, blame.Lines[i], w)
		}
	}

	var long strings.Builder
	long.WriteString(api.PlaybackMarker + " blame\n")
	for i := 1; i <= protocol.PlaybackMaxBlameLines+10; i++ {
		fmt.Fprintf(&long, "%s %d %d\n\tline\n", fakeHash(2), i, i)
	}
	git.reply("", long.String())
	if status, _ := env.get(t, base+"/blame?path=a.txt", &blame); status != http.StatusOK || !blame.Truncated || len(blame.Lines) != protocol.PlaybackMaxBlameLines {
		t.Fatalf("long blame: status %d, truncated=%v, %d lines", status, blame.Truncated, len(blame.Lines))
	}

	git.reply("", api.PlaybackMarker+" missing\n")
	if status, _ := env.get(t, base+"/blame?path=nope.txt", nil); status != http.StatusNotFound {
		t.Fatalf("blame of a missing file: status %d", status)
	}

	resp := doAuthed(t, "POST", env.ts.URL+"/v1/sandboxes/alpha/stop", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop status %d", resp.StatusCode)
	}
	for _, path := range []string{"/diff?checkpoint=" + fakeHash(2), "/blame?path=a.txt"} {
		status, body := env.get(t, base+path, nil)
		if status != http.StatusConflict || !strings.Contains(body, "not_running") || !strings.Contains(body, "must be running") {
			t.Fatalf("GET %s on a stopped sandbox: %d %s", path, status, body)
		}
	}
	stopped := env.playback(t, "alpha", "")
	if len(stopped.Steps) != 1 || len(stopped.Files) != 1 || stopped.Summary.Checkpoints != 1 {
		t.Fatalf("a stopped sandbox must still return its record: %+v", stopped)
	}
}

func TestPlaybackPathRules(t *testing.T) {
	for _, ok := range []string{"a.txt", "src/main.go", "it's.txt", "dir with space/f", ".env", "a..b", "weird;name|x"} {
		if msg := api.PlaybackPathError(ok); msg != "" {
			t.Fatalf("%q rejected: %s", ok, msg)
		}
	}
	for _, bad := range []string{"", "-x", "/abs", "..", "a/..", "./a", "a//b", "a/", ":x", "a\nb", "a\rb", "a\x00b"} {
		if msg := api.PlaybackPathError(bad); msg == "" {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestPlaybackPagingAndStepsFalse(t *testing.T) {
	git := newFakeGit()
	env := newPlaybackEnv(t, &runtime.MockBackend{ExecFunc: git.exec})
	sb := env.create(t, "alpha")
	for i := 1; i <= 5; i++ {
		if status, _ := env.exec(t, "alpha", protocol.ExecRequest{Command: fmt.Sprintf("echo %d", i)}); status != http.StatusOK {
			t.Fatalf("exec %d: status %d", i, status)
		}
	}

	page := env.playback(t, "alpha", "?from=2&limit=2")
	if len(page.Steps) != 2 || page.Steps[0].Seq != 2 || page.Steps[1].Seq != 3 || page.NextFrom != 4 || page.Summary.Steps != 5 {
		t.Fatalf("page = %+v", page)
	}
	tail := env.playback(t, "alpha", "?from=4")
	if len(tail.Steps) != 2 || tail.Steps[1].Seq != 5 || tail.NextFrom != 0 {
		t.Fatalf("tail = %+v", tail)
	}
	if past := env.playback(t, "alpha", "?from=99"); len(past.Steps) != 0 || past.Summary.Steps != 5 {
		t.Fatalf("past the end = %+v", past)
	}

	_, raw := env.get(t, "/v1/sandboxes/alpha/playback?steps=false", nil)
	var loose map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &loose); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, has := loose["steps"]; has {
		t.Fatalf("steps=false must omit the steps array: %s", raw)
	}
	if summary := env.playback(t, "alpha", "?steps=false"); summary.Summary.Steps != 5 || summary.NextFrom != 0 {
		t.Fatalf("summary only = %+v", summary)
	}

	quiet := env.playback(t, "alpha", "?output=false")
	if len(quiet.Steps) != 5 || quiet.Steps[0].Stdout != "" || quiet.Steps[0].Command != "echo 1" {
		t.Fatalf("output=false = %+v", quiet.Steps[0])
	}
	if loud := env.playback(t, "alpha", ""); loud.Steps[0].Stdout != "ran echo 1\n" {
		t.Fatalf("default must include output: %+v", loud.Steps[0])
	}

	for _, query := range []string{"?from=x", "?limit=-1", "?limit=1.5", "?steps=maybe", "?output=2"} {
		if status, _ := env.get(t, "/v1/sandboxes/alpha/playback"+query, nil); status != http.StatusBadRequest {
			t.Fatalf("GET playback%s: status %d, want 400", query, status)
		}
	}

	ctx := context.Background()
	for i := 6; i <= protocol.PlaybackMaxSteps+3; i++ {
		seq, err := env.st.BeginPlaybackStep(ctx, sb.ID, "bulk", time.Now())
		if err != nil || seq != i {
			t.Fatalf("begin step %d: seq %d, %v", i, seq, err)
		}
		if err := env.st.FinishPlaybackStep(ctx, sb.ID, protocol.PlaybackStep{Seq: seq, Status: protocol.PlaybackStatusOK}); err != nil {
			t.Fatalf("finish step %d: %v", i, err)
		}
	}
	for _, query := range []string{"", "?limit=100000", "?limit=0"} {
		capped := env.playback(t, "alpha", query)
		if len(capped.Steps) != protocol.PlaybackMaxSteps || capped.NextFrom != protocol.PlaybackMaxSteps+1 || capped.Summary.Steps != protocol.PlaybackMaxSteps+3 {
			t.Fatalf("playback%s returned %d steps, next_from %d", query, len(capped.Steps), capped.NextFrom)
		}
	}
	rest := env.playback(t, "alpha", fmt.Sprintf("?from=%d", protocol.PlaybackMaxSteps+1))
	if len(rest.Steps) != 3 || rest.NextFrom != 0 {
		t.Fatalf("last page = %d steps, next_from %d", len(rest.Steps), rest.NextFrom)
	}
}

func TestPlaybackWithRealGit(t *testing.T) {
	gitPath, gitErr := exec.LookPath("git")
	shPath, shErr := exec.LookPath("sh")
	if gitErr != nil || shErr != nil {
		t.Skip("needs git and sh on this machine")
	}
	root := t.TempDir()
	work := filepath.Join(root, "work space")
	gitDir := filepath.Join(root, "state", "playback.git")
	home := filepath.Join(root, "home")
	for _, dir := range []string{work, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign = true\n[user]\n\tname = Somebody Else\n"), 0o644); err != nil {
		t.Fatalf("gitconfig: %v", err)
	}
	var mu sync.Mutex
	mb := &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		cmd := exec.CommandContext(ctx, shPath, "-c", req.Command)
		cmd.Dir = work
		cmd.Env = []string{"PATH=" + filepath.Dir(gitPath) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				return nil, err
			}
			code = exitErr.ExitCode()
		}
		return &protocol.ExecResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}, nil
	}}
	env := newPlaybackEnv(t, mb)
	env.srv.SetPlaybackPaths(gitDir, work)
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return nil, func() {} })
	env.create(t, "alpha")

	run := func(command string) {
		t.Helper()
		if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: command}); status != http.StatusOK || !strings.Contains(body, `"exit_code":0`) {
			t.Fatalf("exec %q: %d %s", command, status, body)
		}
	}
	run(`printf 'one\n' > a.txt`)
	if err := os.WriteFile(filepath.Join(work, "typed by hand.txt"), []byte("hand\n"), 0o644); err != nil {
		t.Fatalf("outside write: %v", err)
	}
	run(`printf 'two\n' >> a.txt && printf 'q\n' > "it's \$(odd).txt" && rm seed.txt`)
	run(`true`)
	run(`git init -q nested && printf 'z\n' > nested/f.txt && printf 'y\n' > b.txt && printf 'three\n' >> a.txt && git init -q repo && printf 'r1\n' > repo/r.txt && git -C repo -c user.name=t -c user.email=t@t.invalid add -A && git -C repo -c user.name=t -c user.email=t@t.invalid -c commit.gpgsign=false commit -qm c && printf 'r2\n' >> repo/r.txt`)

	out := env.playback(t, "alpha", "")
	if !out.FileStates || out.FileStatesReason != "" || out.Baseline == "" {
		t.Fatalf("file states off with real git: %q", out.FileStatesReason)
	}
	if len(out.Steps) != 4 {
		t.Fatalf("got %d steps", len(out.Steps))
	}
	kindsOf := func(step protocol.PlaybackStep) string {
		kinds := []string{}
		for _, cp := range step.Checkpoints {
			kinds = append(kinds, cp.Kind)
		}
		return strings.Join(kinds, ",")
	}
	if got := []string{kindsOf(out.Steps[0]), kindsOf(out.Steps[1]), kindsOf(out.Steps[2]), kindsOf(out.Steps[3])}; strings.Join(got, "|") != "step|outside,step||step" {
		t.Fatalf("checkpoint kinds per step = %v", got)
	}
	first := out.Steps[0].Checkpoints[0]
	if len(first.Files) != 1 || first.Files[0] != (protocol.PlaybackFile{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 1}) {
		t.Fatalf("step 1 files = %+v", first.Files)
	}
	outside := out.Steps[1].Checkpoints[0]
	if len(outside.Files) != 1 || outside.Files[0].Path != "typed by hand.txt" || outside.Files[0].Status != protocol.PlaybackFileAdded {
		t.Fatalf("outside files = %+v", outside.Files)
	}
	second := out.Steps[1].Checkpoints[1]
	byPath := map[string]protocol.PlaybackFile{}
	for _, f := range second.Files {
		byPath[f.Path] = f
	}
	if byPath["a.txt"] != (protocol.PlaybackFile{Path: "a.txt", Status: protocol.PlaybackFileModified, Added: 1}) ||
		byPath["seed.txt"] != (protocol.PlaybackFile{Path: "seed.txt", Status: protocol.PlaybackFileDeleted, Removed: 1}) ||
		byPath["it's $(odd).txt"].Status != protocol.PlaybackFileAdded || len(second.Files) != 3 {
		t.Fatalf("step 2 files = %+v", second.Files)
	}
	last := out.Steps[3].Checkpoints[0]
	net := map[string]protocol.PlaybackFile{}
	for _, f := range out.Files {
		net[f.Path] = f
	}
	if net["a.txt"] != (protocol.PlaybackFile{Path: "a.txt", Status: protocol.PlaybackFileAdded, Added: 3, LastStep: 4, LastCheckpoint: last.ID}) {
		t.Fatalf("net a.txt = %+v", net["a.txt"])
	}
	if net["repo/r.txt"] != (protocol.PlaybackFile{Path: "repo/r.txt", Status: protocol.PlaybackFileAdded, Added: 2, LastStep: 4, LastCheckpoint: last.ID}) || net["nested/f.txt"].Status != protocol.PlaybackFileAdded {
		t.Fatalf("files inside nested repositories = %+v", out.Files)
	}
	if net["b.txt"].Status != protocol.PlaybackFileAdded || net["seed.txt"].Status != protocol.PlaybackFileDeleted || net["seed.txt"].LastStep != 2 {
		t.Fatalf("net files = %+v", out.Files)
	}
	if net["typed by hand.txt"].LastCheckpoint != outside.ID {
		t.Fatalf("net outside file = %+v", net["typed by hand.txt"])
	}
	if out.Summary.Checkpoints != 4 || out.Summary.FilesChanged != len(out.Files) {
		t.Fatalf("summary = %+v", out.Summary)
	}

	var diff protocol.PlaybackDiffResponse
	if status, body := env.get(t, "/v1/sandboxes/alpha/playback/diff?checkpoint="+second.ID, &diff); status != http.StatusOK {
		t.Fatalf("diff: %d %s", status, body)
	}
	if diff.Parent != outside.ID || diff.Step != 2 || !strings.Contains(diff.Diff, "+two") || !strings.Contains(diff.Diff, "-seed") || strings.Contains(diff.Diff, "hand") || diff.Truncated {
		t.Fatalf("diff = %+v", diff)
	}
	if status, body := env.get(t, "/v1/sandboxes/alpha/playback/diff?checkpoint="+out.Baseline, &diff); status != http.StatusOK || !strings.Contains(diff.Diff, "+seed") || diff.Kind != protocol.PlaybackKindBaseline {
		t.Fatalf("baseline diff: %d %s", status, body)
	}

	var blame protocol.PlaybackBlameResponse
	if status, body := env.get(t, "/v1/sandboxes/alpha/playback/blame?path=a.txt", &blame); status != http.StatusOK {
		t.Fatalf("blame: %d %s", status, body)
	}
	wantBlame := []protocol.PlaybackBlameLine{
		{Line: 1, Text: "one", Checkpoint: first.ID, Step: 1, Kind: protocol.PlaybackKindStep},
		{Line: 2, Text: "two", Checkpoint: second.ID, Step: 2, Kind: protocol.PlaybackKindStep},
		{Line: 3, Text: "three", Checkpoint: last.ID, Step: 4, Kind: protocol.PlaybackKindStep},
	}
	if blame.Checkpoint != last.ID || len(blame.Lines) != 3 {
		t.Fatalf("blame = %+v", blame)
	}
	for i, w := range wantBlame {
		if blame.Lines[i] != w {
			t.Fatalf("blame line %d = %+v, want %+v", i+1, blame.Lines[i], w)
		}
	}
	if status, _ := env.get(t, "/v1/sandboxes/alpha/playback/blame?path=a.txt&checkpoint="+first.ID, &blame); status != http.StatusOK || len(blame.Lines) != 1 {
		t.Fatalf("blame at step 1: status %d, %+v", status, blame.Lines)
	}
	if status, _ := env.get(t, "/v1/sandboxes/alpha/playback/blame?path="+url.QueryEscape("typed by hand.txt"), &blame); status != http.StatusOK || blame.Lines[0].Kind != protocol.PlaybackKindOutside || blame.Lines[0].Step != 2 {
		t.Fatalf("blame of an outside change: status %d, %+v", status, blame.Lines)
	}
	if status, body := env.get(t, "/v1/sandboxes/alpha/playback/blame?path="+url.QueryEscape("it's $(odd).txt"), &blame); status != http.StatusOK || len(blame.Lines) != 1 || blame.Lines[0].Text != "q" {
		t.Fatalf("blame of an oddly named file: %d %s", status, body)
	}
	if status, _ := env.get(t, "/v1/sandboxes/alpha/playback/blame?path=missing.txt", nil); status != http.StatusNotFound {
		t.Fatalf("blame of a missing file: status %d", status)
	}
	if _, err := os.Stat(filepath.Join(work, ".git")); err == nil {
		t.Fatalf("playback created a .git inside the workspace")
	}

	lock := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}
	run(`printf 'four\n' >> a.txt`)
	locked := env.playback(t, "alpha", "")
	if locked.FileStates || !strings.Contains(locked.FileStatesReason, "could not read the work dir") {
		t.Fatalf("a locked playback repository must turn file states off with a reason: %v %q", locked.FileStates, locked.FileStatesReason)
	}
	if len(locked.Steps) != 5 || len(locked.Steps[4].Checkpoints) != 0 || locked.Summary.Checkpoints != 4 {
		t.Fatalf("the step must still be recorded while file states are off: %+v", locked.Steps)
	}
	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, stale, stale); err != nil {
		t.Fatalf("age lock: %v", err)
	}
	run(`true`)
	healed := env.playback(t, "alpha", "")
	if !healed.FileStates || healed.FileStatesReason != "" || healed.Summary.Checkpoints != 5 {
		t.Fatalf("file states must come back once the stale lock is cleared: %v %q %d", healed.FileStates, healed.FileStatesReason, healed.Summary.Checkpoints)
	}
	caught := healed.Steps[5].Checkpoints
	if len(caught) != 1 || caught[0].Kind != protocol.PlaybackKindOutside || caught[0].Files[0].Path != "a.txt" {
		t.Fatalf("the change missed while locked must show up as outside the next step: %+v", caught)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 3 {
		t.Fatalf("unexpected files next to the workspace: %v", entries)
	}
}
