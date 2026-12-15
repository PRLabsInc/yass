package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

var (
	toolsPayloadRe = regexp.MustCompile(`printf %s '([A-Za-z0-9+/=]+)' \| base64 -d`)
	toolsSessionRe = regexp.MustCompile(`-H 'mcp-session-id: ([^']+)'`)
)

type fakeBrowserTools struct {
	mu        sync.Mutex
	installed bool
	running   bool
	sessions  map[string]bool
	nextID    int
	opened    int
	ensured   int
	calls     []map[string]any
	reply     func(name string, args map[string]any) (string, bool)
}

func (f *fakeBrowserTools) exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Command == api.BrowserToolsEnsureScript {
		f.ensured++
		if !f.installed {
			return &protocol.ExecResponse{ExitCode: 3, Stderr: "browser tools not installed\n"}, nil
		}
		f.running = true
		return &protocol.ExecResponse{}, nil
	}
	m := toolsPayloadRe.FindStringSubmatch(req.Command)
	if m == nil {
		return &protocol.ExecResponse{}, nil
	}
	if !f.installed {
		return &protocol.ExecResponse{ExitCode: 3, Stderr: "curl: (7) Failed to connect\nbrowser tools not installed\n"}, nil
	}
	if !f.running {
		return &protocol.ExecResponse{ExitCode: 7, Stderr: "curl: (7) Failed to connect\nbrowser tools not running\n"}, nil
	}
	raw, _ := base64.StdEncoding.DecodeString(m[1])
	var rpc struct {
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &rpc)
	session := ""
	if sm := toolsSessionRe.FindStringSubmatch(req.Command); sm != nil {
		session = sm[1]
	}
	switch rpc.Method {
	case "initialize":
		f.nextID++
		f.opened++
		sid := fmt.Sprintf("sess-%d", f.nextID)
		f.sessions[sid] = true
		return &protocol.ExecResponse{Stdout: "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\nmcp-session-id: " + sid + "\r\n\r\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n"}, nil
	case "notifications/initialized":
		return &protocol.ExecResponse{Stdout: "HTTP/1.1 202 Accepted\r\n\r\n"}, nil
	case "tools/call":
		if !f.sessions[session] {
			return &protocol.ExecResponse{Stdout: "HTTP/1.1 404 Not Found\r\n\r\nSession not found"}, nil
		}
		f.calls = append(f.calls, map[string]any{"name": rpc.Params.Name, "arguments": rpc.Params.Arguments, "session": session})
		text, isErr := "ok", false
		if f.reply != nil {
			text, isErr = f.reply(rpc.Params.Name, rpc.Params.Arguments)
		}
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}},
			"isError": isErr,
		}})
		return &protocol.ExecResponse{Stdout: "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\n\r\nevent: message\ndata: " + string(body) + "\n\n"}, nil
	}
	return &protocol.ExecResponse{Stdout: "HTTP/1.1 400 Bad Request\r\n\r\n"}, nil
}

func newBrowserToolsServer(t *testing.T, f *fakeBrowserTools, browser bool) string {
	t.Helper()
	f.sessions = map[string]bool{}
	ts, _ := newBrowserTestServer(t, &runtime.MockBackend{ExecFunc: f.exec})
	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", map[string]any{"name": "web", "browser": browser})
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("create status %d", resp.StatusCode)
	}
	return ts.URL + "/v1/sandboxes/web/browser/tools/"
}

func callBrowserTool(t *testing.T, url string, body any) (int, protocol.BrowserToolResponse, protocol.ErrorResponse) {
	t.Helper()
	resp := doAuthed(t, http.MethodPost, url, body)
	defer resp.Body.Close()
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var ok protocol.BrowserToolResponse
	var bad protocol.ErrorResponse
	_ = json.Unmarshal(raw, &ok)
	_ = json.Unmarshal(raw, &bad)
	return resp.StatusCode, ok, bad
}

func TestBrowserToolReusesOneSession(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: true}
	f.reply = func(name string, args map[string]any) (string, bool) {
		return "- textbox \"Name\" [ref=e4]", false
	}
	base := newBrowserToolsServer(t, f, true)

	status, out, _ := callBrowserTool(t, base+"browser_snapshot", nil)
	if status != http.StatusOK || out.IsError || !strings.Contains(out.Text, "[ref=e4]") {
		t.Fatalf("snapshot = %d %+v", status, out)
	}
	status, _, _ = callBrowserTool(t, base+"type", map[string]any{"target": "e4", "text": "it's \"Ada\" $(id) `x`", "filename": "/etc/passwd"})
	if status != http.StatusOK {
		t.Fatalf("type status = %d", status)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opened != 1 {
		t.Fatalf("opened %d sessions, want 1", f.opened)
	}
	if len(f.calls) != 2 || f.calls[0]["session"] != f.calls[1]["session"] {
		t.Fatalf("both calls must use the same session: %v", f.calls)
	}
	if f.calls[1]["name"] != "browser_type" {
		t.Fatalf("short tool name was not resolved: %v", f.calls[1]["name"])
	}
	args := f.calls[1]["arguments"].(map[string]any)
	if args["text"] != "it's \"Ada\" $(id) `x`" {
		t.Fatalf("text did not arrive intact: %q", args["text"])
	}
	if _, leaked := args["filename"]; leaked {
		t.Fatalf("an argument outside the tool's list reached the browser")
	}
}

func TestBrowserToolStartsToolsWhenTheyAreDown(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: false}
	base := newBrowserToolsServer(t, f, true)

	status, out, _ := callBrowserTool(t, base+"browser_navigate", map[string]any{"url": "http://localhost:3000"})
	if status != http.StatusOK || out.Text != "ok" {
		t.Fatalf("navigate = %d %+v", status, out)
	}
	f.mu.Lock()
	if f.ensured != 1 {
		t.Fatalf("start ran %d times, want 1", f.ensured)
	}
	f.running = false
	f.sessions = map[string]bool{}
	f.mu.Unlock()

	status, out, _ = callBrowserTool(t, base+"browser_snapshot", nil)
	if status != http.StatusOK || out.Text != "ok" {
		t.Fatalf("snapshot after the tools went away = %d %+v", status, out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensured != 2 || f.opened != 2 {
		t.Fatalf("after a restart: start ran %d times and %d sessions opened, want 2 and 2", f.ensured, f.opened)
	}
}

func TestBrowserToolOpensANewSessionWhenTheOldOneIsGone(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: true}
	base := newBrowserToolsServer(t, f, true)

	if status, _, _ := callBrowserTool(t, base+"browser_snapshot", nil); status != http.StatusOK {
		t.Fatalf("first call status = %d", status)
	}
	f.mu.Lock()
	f.sessions = map[string]bool{}
	f.mu.Unlock()

	status, out, _ := callBrowserTool(t, base+"browser_snapshot", nil)
	if status != http.StatusOK || out.Text != "ok" {
		t.Fatalf("call after the session expired = %d %+v", status, out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opened != 2 || f.ensured != 0 {
		t.Fatalf("opened %d sessions and ran start %d times, want 2 and 0", f.opened, f.ensured)
	}
}

func TestBrowserToolSaysWhenToolsAreMissing(t *testing.T) {
	for _, tc := range []struct {
		browser bool
		want    string
	}{
		{true, "yass browser web install"},
		{false, "was not started with --browser"},
	} {
		f := &fakeBrowserTools{installed: false}
		base := newBrowserToolsServer(t, f, tc.browser)
		status, _, bad := callBrowserTool(t, base+"browser_snapshot", nil)
		if status != http.StatusConflict || bad.Code != "browser_tools_missing" || !strings.Contains(bad.Error, tc.want) {
			t.Fatalf("browser=%v: got %d %+v, want 409 mentioning %q", tc.browser, status, bad, tc.want)
		}
	}
}

func TestBrowserToolPassesPageErrorsThrough(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: true}
	f.reply = func(name string, args map[string]any) (string, bool) {
		return "Error: Ref e99 not found in the current page snapshot. Try capturing new snapshot.", true
	}
	base := newBrowserToolsServer(t, f, true)
	status, out, _ := callBrowserTool(t, base+"browser_click", map[string]any{"target": "e99"})
	if status != http.StatusOK || !out.IsError || !strings.Contains(out.Text, "new snapshot") {
		t.Fatalf("stale ref = %d %+v", status, out)
	}
}

func TestBrowserToolRejectsBadRequests(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: true}
	base := newBrowserToolsServer(t, f, true)

	status, _, bad := callBrowserTool(t, base+"browser_run_code_unsafe", map[string]any{"code": "1"})
	if status != http.StatusNotFound || bad.Code != "unknown_tool" {
		t.Fatalf("unlisted tool = %d %+v", status, bad)
	}
	status, _, bad = callBrowserTool(t, base+"browser_click", map[string]any{})
	if status != http.StatusBadRequest || bad.Code != "missing_argument" || !strings.Contains(bad.Error, "target") {
		t.Fatalf("missing target = %d %+v", status, bad)
	}
	status, _, bad = callBrowserTool(t, base+"browser_type", map[string]any{"target": "e4", "text": strings.Repeat("x", 70*1024)})
	if status != http.StatusRequestEntityTooLarge || bad.Code != "arguments_too_large" {
		t.Fatalf("oversized arguments = %d %+v", status, bad)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 0 {
		t.Fatalf("a rejected request reached the browser: %v", f.calls)
	}
}

func TestBrowserToolCutsVeryLargeOutput(t *testing.T) {
	f := &fakeBrowserTools{installed: true, running: true}
	f.reply = func(name string, args map[string]any) (string, bool) {
		return strings.Repeat("x", 300*1024), false
	}
	base := newBrowserToolsServer(t, f, true)
	status, out, _ := callBrowserTool(t, base+"browser_snapshot", nil)
	if status != http.StatusOK || !out.Truncated || !strings.Contains(out.Text, "output cut at 100 KB") {
		t.Fatalf("large output: status %d truncated %v", status, out.Truncated)
	}
	if len(out.Text) > 101*1024 {
		t.Fatalf("large output was not cut: %d bytes", len(out.Text))
	}
}

func TestBrowserToolsStartOnFirstUseAndOnLoopback(t *testing.T) {
	for _, want := range []string{"--host 127.0.0.1", fmt.Sprintf("--port %d", protocol.BrowserToolsPort), "--cdp-endpoint http://127.0.0.1:9222", protocol.BrowserToolsDir} {
		if !strings.Contains(api.BrowserToolsEnsureScript, want) {
			t.Fatalf("browser tools start script is missing %q", want)
		}
	}
	if strings.Contains(api.BrowserToolsEnsureScript, "0.0.0.0") {
		t.Fatalf("browser tools must not bind to every interface")
	}
	if strings.Contains(api.BrowserStackStartScript, protocol.BrowserToolsDir) {
		t.Fatalf("browser tools must not start with every --browser sandbox")
	}
}
