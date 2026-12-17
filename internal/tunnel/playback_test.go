package tunnel_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/tunnel"
)

func TestPlaybackClientRequests(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/playback/diff"):
			_ = json.NewEncoder(w).Encode(protocol.PlaybackDiffResponse{Checkpoint: q.Get("checkpoint"), Diff: "+x\n"})
		case strings.HasSuffix(r.URL.Path, "/old/playback/export"):
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/playback/export"):
			_ = json.NewEncoder(w).Encode(protocol.PlaybackExport{Format: protocol.PlaybackExportFormat, Version: 1, Playback: protocol.PlaybackResponse{Name: "alpha"}, Redacted: 2})
		case strings.HasSuffix(r.URL.Path, "/playback/blame"):
			if q.Get("path") == "gone.txt" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Error: "path is not a file in that checkpoint"})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.PlaybackBlameResponse{Path: q.Get("path"), Checkpoint: q.Get("checkpoint")})
		default:
			_ = json.NewEncoder(w).Encode(protocol.PlaybackResponse{Name: "alpha", Summary: protocol.PlaybackSummary{Steps: 3}})
		}
	}))
	defer ts.Close()

	c, err := tunnel.Connect(config.ServerConfig{Name: "local", Host: "127.0.0.1", DaemonPort: ts.Listener.Addr().(*net.TCPAddr).Port, Token: "tok", Provider: "local"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.Close()
	ctx := context.Background()

	res, err := c.Playback(ctx, "alpha", protocol.PlaybackOptions{})
	if err != nil || res.Name != "alpha" || res.Summary.Steps != 3 {
		t.Fatalf("playback: %+v, %v", res, err)
	}
	if _, err := c.Playback(ctx, "alpha", protocol.PlaybackOptions{From: 4, Limit: 2, NoSteps: true, NoOutput: true}); err != nil {
		t.Fatalf("playback with options: %v", err)
	}
	diff, err := c.PlaybackDiff(ctx, "alpha", "abc1234")
	if err != nil || diff.Checkpoint != "abc1234" || diff.Diff != "+x\n" {
		t.Fatalf("diff: %+v, %v", diff, err)
	}
	blame, err := c.PlaybackBlame(ctx, "alpha", "dir/it's a&b=c.txt", "")
	if err != nil || blame.Path != "dir/it's a&b=c.txt" || blame.Checkpoint != "" {
		t.Fatalf("blame: %+v, %v", blame, err)
	}
	if blame, err = c.PlaybackBlame(ctx, "alpha", "a.txt", "abc1234"); err != nil || blame.Checkpoint != "abc1234" {
		t.Fatalf("blame at a checkpoint: %+v, %v", blame, err)
	}
	if _, err := c.PlaybackBlame(ctx, "alpha", "gone.txt", ""); err == nil || !strings.Contains(err.Error(), "path is not a file in that checkpoint") {
		t.Fatalf("blame error = %v", err)
	}

	export, err := c.PlaybackExport(ctx, "alpha", true)
	if err != nil || export.Format != protocol.PlaybackExportFormat || export.Playback.Name != "alpha" || export.Redacted != 2 {
		t.Fatalf("export: %+v, %v", export, err)
	}
	if _, err := c.PlaybackExport(ctx, "alpha", false); err != nil {
		t.Fatalf("export without content: %v", err)
	}
	if _, err := c.PlaybackExport(ctx, "old", true); err == nil || err.Error() != "this server is too old to export a Playback: update the server and try again" {
		t.Fatalf("export from a server without the route: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /v1/sandboxes/alpha/playback?",
		"GET /v1/sandboxes/alpha/playback?from=4&limit=2&output=false&steps=false",
		"GET /v1/sandboxes/alpha/playback/diff?checkpoint=abc1234",
		"GET /v1/sandboxes/alpha/playback/blame?path=dir%2Fit%27s+a%26b%3Dc.txt",
		"GET /v1/sandboxes/alpha/playback/blame?checkpoint=abc1234&path=a.txt",
		"GET /v1/sandboxes/alpha/playback/blame?path=gone.txt",
		"GET /v1/sandboxes/alpha/playback/export?",
		"GET /v1/sandboxes/alpha/playback/export?content=false",
		"GET /v1/sandboxes/old/playback/export?",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}
