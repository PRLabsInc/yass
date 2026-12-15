package api_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

type watchBackend struct {
	*runtime.MockBackend
	mu      sync.Mutex
	replies []string
	scripts []string
	puts    []string
	put     chan struct{}
}

func (b *watchBackend) PutFile(ctx context.Context, id string, path string, mode uint32, content io.Reader) error {
	b.mu.Lock()
	b.puts = append(b.puts, path)
	b.mu.Unlock()
	b.put <- struct{}{}
	return nil
}

func (b *watchBackend) exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	if !strings.HasPrefix(req.Command, "M="+api.PlaybackMarker+"\n") {
		return &protocol.ExecResponse{Stdout: "ok\n"}, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scripts = append(b.scripts, req.Command)
	if len(b.replies) == 0 {
		return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " error no reply scripted\n"}, nil
	}
	reply := b.replies[0]
	b.replies = b.replies[1:]
	return &protocol.ExecResponse{Stdout: api.PlaybackMarker + " " + reply}, nil
}

func (b *watchBackend) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.scripts...)
}

func newWatchEnv(t *testing.T, replies ...string) (*playbackEnv, *watchBackend) {
	t.Helper()
	wb := &watchBackend{MockBackend: &runtime.MockBackend{}, replies: replies, put: make(chan struct{}, 8)}
	wb.MockBackend.ExecFunc = wb.exec
	env := newPlaybackEnvWith(t, wb)
	env.srv.ConfigurePlayback(context.Background(), true)
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return nil, func() {} })
	return env, wb
}

func TestPlaybackInstallsTheWatcherOnceWhenItIsMissing(t *testing.T) {
	env, wb := newWatchEnv(t,
		"base "+fakeHash(1)+" watch:nobin\n",
		"same "+fakeHash(1)+" watch:nobin\n",
		"same "+fakeHash(1)+" watch:nobin\n",
		"same "+fakeHash(1)+" watch:nobin\n",
	)
	env.create(t, "box")
	env.exec(t, "box", protocol.ExecRequest{Command: "true"})
	select {
	case <-wb.put:
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher was not installed")
	}
	env.exec(t, "box", protocol.ExecRequest{Command: "true"})
	wb.mu.Lock()
	puts := append([]string(nil), wb.puts...)
	wb.mu.Unlock()
	if len(puts) != 1 || !strings.HasPrefix(puts[0], api.PlaybackWatchBin+"-") {
		t.Fatalf("installs = %v", puts)
	}
	scripts := wb.seen()
	if len(scripts) != 4 {
		t.Fatalf("file-state checks = %d", len(scripts))
	}
	if !strings.Contains(scripts[0], "\nforce=1\n") || !strings.Contains(scripts[0], "\nW='"+api.PlaybackWatchBin+"-") {
		t.Fatalf("the first check must force a full scan and name the watcher")
	}
	if !strings.Contains(scripts[1], "\nforce=0\n") || !strings.Contains(scripts[1], "\nknown='"+fakeHash(1)+"'\n") {
		t.Fatalf("later checks must trust the known head")
	}
}

func TestPlaybackHugeChangeListIsRefreshedOnRead(t *testing.T) {
	one := []protocol.PlaybackFile{{Path: "a.txt", Status: protocol.PlaybackFileModified, Added: 1}}
	env, wb := newWatchEnv(t,
		"base "+fakeHash(1)+" watch:scan\n",
		"new "+fakeHash(2)+" "+fakeHash(1)+" watch:staged\n"+fakeDiffBody(one)+"==net\x00total 700\x00"+fakeDiffBody(one),
		"same "+fakeHash(2)+" watch:clean\n",
		"new "+fakeHash(3)+" "+fakeHash(2)+" watch:staged\n"+fakeDiffBody(one)+"==net\x00lazy\x00",
		"net "+fakeHash(9)+"\ntotal 900\x00"+fakeDiffBody(one),
		"net "+fakeHash(3)+"\ntotal 701\x00"+fakeDiffBody(one),
	)
	env.create(t, "box")
	env.exec(t, "box", protocol.ExecRequest{Command: "one"})
	env.exec(t, "box", protocol.ExecRequest{Command: "two"})
	scripts := wb.seen()
	if len(scripts) != 4 {
		t.Fatalf("file-state checks = %d", len(scripts))
	}
	if strings.Contains(scripts[1], "\nlazy=1\n") || !strings.Contains(scripts[3], "\nlazy=1\n") {
		t.Fatalf("only checks after a huge list may skip it")
	}
	if got := env.playback(t, "box", "").Summary.FilesChanged; got != 700 {
		t.Fatalf("a refresh for the wrong head must change nothing: %d", got)
	}
	if got := env.playback(t, "box", "").Summary.FilesChanged; got != 701 {
		t.Fatalf("files changed after the refresh = %d", got)
	}
	before := len(wb.seen())
	if got := env.playback(t, "box", "").Summary.FilesChanged; got != 701 || len(wb.seen()) != before {
		t.Fatalf("a fresh list must not be fetched again: %d, %d checks", got, len(wb.seen())-before)
	}
	last := wb.seen()[before-1]
	if !strings.Contains(last, "\nnetonly=1\n") {
		t.Fatalf("the refresh must only list changes")
	}
}

func TestNewSandboxStartsFromTheReadySnapshot(t *testing.T) {
	var mu sync.Mutex
	var images []string
	mb := &runtime.MockBackend{CreateFunc: func(ctx context.Context, sb *protocol.Sandbox) error {
		mu.Lock()
		images = append(images, sb.Image)
		mu.Unlock()
		return nil
	}}
	env := newPlaybackEnv(t, mb)
	create := func(body map[string]any) {
		t.Helper()
		resp := doAuthed(t, "POST", env.ts.URL+"/v1/sandboxes", body)
		resp.Body.Close()
		if resp.StatusCode != 201 {
			t.Fatalf("create %v: status %d", body, resp.StatusCode)
		}
	}
	create(map[string]any{"name": "bare"})
	if err := env.st.CreateSnapshot(context.Background(), &protocol.Snapshot{ID: "ys_r", SandboxID: "yx_r", Name: "claude-ready", StorageRef: "yass-snap/claude-ready:latest", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	create(map[string]any{"name": "ready"})
	create(map[string]any{"name": "explicit", "image": "ubuntu:24.04"})
	mu.Lock()
	defer mu.Unlock()
	want := []string{"ubuntu:24.04", "yass-snap/claude-ready:latest", "ubuntu:24.04"}
	if strings.Join(images, ",") != strings.Join(want, ",") {
		t.Fatalf("images = %v, want %v", images, want)
	}
}
