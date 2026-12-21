package tunnel_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/tunnel"
)

func TestConnectLocalDirectWithoutSSH(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer yass_local_tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/health" {
			_ = json.NewEncoder(w).Encode(protocol.HealthResponse{
				Status:  "ok",
				Version: "test-local",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	port := ts.Listener.Addr().(*net.TCPAddr).Port
	c, err := tunnel.Connect(config.ServerConfig{
		Name:       "local",
		Host:       "127.0.0.1",
		DaemonPort: port,
		Token:      "yass_local_tok",
		Provider:   "local",
	})
	if err != nil {
		t.Fatalf("Connect local: %v", err)
	}
	defer c.Close()

	h, err := c.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if h.Status != "ok" || h.Version != "test-local" {
		t.Fatalf("unexpected health: %+v", h)
	}
}

func TestClientEscapesPathSegments(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.EscapedPath()
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	c, err := tunnel.Connect(config.ServerConfig{
		Name:       "local",
		Host:       "127.0.0.1",
		DaemonPort: ts.Listener.Addr().(*net.TCPAddr).Port,
		Provider:   "local",
	})
	if err != nil {
		t.Fatalf("Connect local: %v", err)
	}
	defer c.Close()

	ctx := context.Background()
	const id = "a/b?c#d e%f"
	const esc = "a%2Fb%3Fc%23d%20e%25f"
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"DeleteSandbox", func() error { _, err := c.DeleteSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc},
		{"Exec", func() error { _, err := c.Exec(ctx, id, protocol.ExecRequest{}); return err }, "/v1/sandboxes/" + esc + "/exec"},
		{"StopSandbox", func() error { _, err := c.StopSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc + "/stop"},
		{"PauseSandbox", func() error { _, err := c.PauseSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc + "/pause"},
		{"ResumeSandbox", func() error { _, err := c.ResumeSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc + "/resume"},
		{"CreateSnapshot", func() error { _, err := c.CreateSnapshot(ctx, id, "s"); return err }, "/v1/sandboxes/" + esc + "/snapshots"},
		{"DeleteSnapshot", func() error { _, err := c.DeleteSnapshot(ctx, id); return err }, "/v1/snapshots/" + esc},
		{"ForkSandbox", func() error { _, err := c.ForkSandbox(ctx, id, protocol.ForkSandboxRequest{}); return err }, "/v1/sandboxes/" + esc + "/fork"},
		{"DeleteAIAccount", func() error { _, err := c.DeleteAIAccount(ctx, id); return err }, "/v1/accounts/" + esc},
		{"DeleteSecret", func() error { _, err := c.DeleteSecret(ctx, id); return err }, "/v1/secrets/" + esc},
		{"StartBrowser", func() error { return c.StartBrowser(ctx, id) }, "/v1/sandboxes/" + esc + "/browser/start"},
		{"VerifySandbox", func() error { _, err := c.VerifySandbox(ctx, id, protocol.VerifyRequest{}); return err }, "/v1/sandboxes/" + esc + "/verify"},
		{"ComputerScreenshot", func() error { _, err := c.ComputerScreenshot(ctx, id); return err }, "/v1/sandboxes/" + esc + "/computer/screenshot"},
		{"ComputerClick", func() error { return c.ComputerClick(ctx, id, protocol.ClickRequest{}) }, "/v1/sandboxes/" + esc + "/computer/click"},
		{"ComputerType", func() error { return c.ComputerType(ctx, id, "x") }, "/v1/sandboxes/" + esc + "/computer/type"},
		{"ComputerKey", func() error { return c.ComputerKey(ctx, id, "x") }, "/v1/sandboxes/" + esc + "/computer/key"},
		{"ComputerScroll", func() error { return c.ComputerScroll(ctx, id, protocol.ScrollRequest{}) }, "/v1/sandboxes/" + esc + "/computer/scroll"},
		{"ComputerCursor", func() error { _, err := c.ComputerCursor(ctx, id); return err }, "/v1/sandboxes/" + esc + "/computer/cursor"},
		{"GetSandbox", func() error { _, err := c.GetSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc},
		{"InspectSandbox", func() error { _, err := c.InspectSandbox(ctx, id); return err }, "/v1/sandboxes/" + esc + "/inspect"},
		{"SandboxLogs", func() error { _, err := c.SandboxLogs(ctx, id, "", 0); return err }, "/v1/sandboxes/" + esc + "/logs"},
		{"SandboxNetwork", func() error { _, err := c.SandboxNetwork(ctx, id); return err }, "/v1/sandboxes/" + esc + "/network"},
		{"SandboxIP", func() error { _, _, err := c.SandboxIP(ctx, id); return err }, "/v1/sandboxes/" + esc + "/network"},
		{"Playback", func() error { _, err := c.Playback(ctx, id, protocol.PlaybackOptions{}); return err }, "/v1/sandboxes/" + esc + "/playback"},
		{"PlaybackDiff", func() error { _, err := c.PlaybackDiff(ctx, id, "cp"); return err }, "/v1/sandboxes/" + esc + "/playback/diff"},
		{"PlaybackBlame", func() error { _, err := c.PlaybackBlame(ctx, id, "p", ""); return err }, "/v1/sandboxes/" + esc + "/playback/blame"},
		{"PlaybackExport", func() error { _, err := c.PlaybackExport(ctx, id, true); return err }, "/v1/sandboxes/" + esc + "/playback/export"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			mu.Lock()
			got := gotPath
			mu.Unlock()
			if got != tc.want {
				t.Fatalf("%s requested %q, want %q", tc.name, got, tc.want)
			}
		})
	}

	tools := protocol.BrowserTools
	if len(tools) == 0 {
		t.Fatalf("no browser tools registered")
	}
	if _, err := c.BrowserTool(ctx, id, tools[0].Name, nil); err != nil {
		t.Fatalf("BrowserTool: %v", err)
	}
	mu.Lock()
	got := gotPath
	mu.Unlock()
	if want := "/v1/sandboxes/" + esc + "/browser/tools/" + tools[0].Name; got != want {
		t.Fatalf("BrowserTool requested %q, want %q", got, want)
	}
}

func TestClientRefusesUnknownNetworkSetting(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()
	c, err := tunnel.Connect(config.ServerConfig{Name: "local", Host: "127.0.0.1", DaemonPort: ts.Listener.Addr().(*net.TCPAddr).Port, Provider: "local"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	before := calls.Load()
	if _, err := c.CreateSandbox(t.Context(), protocol.CreateSandboxRequest{Name: "a", NetworkPolicy: "denied"}); !errors.Is(err, protocol.ErrNetworkPolicy) {
		t.Fatalf("create: %v", err)
	}
	if _, err := c.ForkSandbox(t.Context(), "a", protocol.ForkSandboxRequest{NetworkPolicy: "denied"}); !errors.Is(err, protocol.ErrNetworkPolicy) {
		t.Fatalf("fork: %v", err)
	}
	if n := calls.Load() - before; n != 0 {
		t.Fatalf("%d requests reached the server", n)
	}
}
