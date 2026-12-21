package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/mcp"
	"github.com/PRLabsInc/yass/internal/protocol"
)

type browserCall struct {
	sandbox string
	tool    string
	args    map[string]any
}

type fakeClient struct {
	browserCalls []browserCall
	poolSize     int
	created      []protocol.CreateSandboxRequest
	copiedTo     string
	copiedBytes  int
	copyOut      []byte
}

func (f *fakeClient) CopyIn(ctx context.Context, idOrName string, dir string, archive io.Reader) (*protocol.CopyResult, error) {
	b, err := io.ReadAll(archive)
	f.copiedTo, f.copiedBytes = idOrName+":"+dir, len(b)
	return &protocol.CopyResult{Path: dir, Bytes: int64(len(b))}, err
}

func (f *fakeClient) CopyOut(ctx context.Context, idOrName string, path string) (io.ReadCloser, error) {
	if f.copyOut == nil {
		return nil, errors.New("yassd (404): " + path + " does not exist in sandbox " + idOrName)
	}
	return io.NopCloser(bytes.NewReader(f.copyOut)), nil
}

func (f *fakeClient) Health(ctx context.Context) (*protocol.HealthResponse, error) {
	return &protocol.HealthResponse{Status: "ok", Version: "test"}, nil
}
func (f *fakeClient) ListSandboxes(ctx context.Context) ([]protocol.Sandbox, error) {
	return []protocol.Sandbox{{ID: "yx_1", Name: "alpha", Status: "running"}}, nil
}
func (f *fakeClient) CreateSandbox(ctx context.Context, req protocol.CreateSandboxRequest) (*protocol.Sandbox, error) {
	f.created = append(f.created, req)
	return &protocol.Sandbox{ID: "yx_2", Name: req.Name, Status: "running"}, nil
}
func (f *fakeClient) Exec(ctx context.Context, idOrName string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	return &protocol.ExecResponse{ExitCode: 0, Stdout: "hello from mcp\n"}, nil
}
func (f *fakeClient) ForkSandbox(ctx context.Context, source string, req protocol.ForkSandboxRequest) (*protocol.Sandbox, error) {
	return &protocol.Sandbox{ID: "yx_3", Name: req.Name, Status: "running"}, nil
}
func (f *fakeClient) CreateSnapshot(ctx context.Context, idOrName, snapName string) (*protocol.Snapshot, error) {
	return &protocol.Snapshot{ID: "ys_1", Name: snapName}, nil
}
func (f *fakeClient) DeleteSandbox(ctx context.Context, idOrName string) (string, error) {
	return idOrName, nil
}
func (f *fakeClient) GetSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	return &protocol.Sandbox{ID: "yx_1", Name: idOrName, Status: "running", Browser: true}, nil
}
func (f *fakeClient) VerifySandbox(ctx context.Context, idOrName string, req protocol.VerifyRequest) (*protocol.VerifyResponse, error) {
	return &protocol.VerifyResponse{Mode: "browser", Status: 200, ConsoleErrors: []string{}}, nil
}
func (f *fakeClient) ComputerScreenshot(ctx context.Context, idOrName string) (*protocol.ScreenshotResponse, error) {
	return &protocol.ScreenshotResponse{PNG: "iVBORw0KGgo=", Width: 1280, Height: 800}, nil
}
func (f *fakeClient) ComputerClick(ctx context.Context, idOrName string, req protocol.ClickRequest) error {
	return nil
}
func (f *fakeClient) ComputerType(ctx context.Context, idOrName string, text string) error {
	return nil
}
func (f *fakeClient) ComputerKey(ctx context.Context, idOrName string, combo string) error {
	return nil
}
func (f *fakeClient) ComputerScroll(ctx context.Context, idOrName string, req protocol.ScrollRequest) error {
	return nil
}
func (f *fakeClient) ComputerCursor(ctx context.Context, idOrName string) (*protocol.CursorResponse, error) {
	return &protocol.CursorResponse{X: 100, Y: 200}, nil
}
func (f *fakeClient) BrowserTool(ctx context.Context, idOrName, tool string, args map[string]any) (*protocol.BrowserToolResponse, error) {
	f.browserCalls = append(f.browserCalls, browserCall{sandbox: idOrName, tool: tool, args: args})
	if tool == "browser_click" && args["target"] == "e99" {
		return &protocol.BrowserToolResponse{Text: "Ref e99 not found in the current page snapshot. Try capturing new snapshot.", IsError: true}, nil
	}
	return &protocol.BrowserToolResponse{Text: "ok " + tool}, nil
}
func (f *fakeClient) Pool(ctx context.Context, withMemory bool) (*protocol.PoolStatus, error) {
	return &protocol.PoolStatus{Browser: protocol.PoolKind{Size: f.poolSize, Ready: f.poolSize, Snapshot: true}}, nil
}
func (f *fakeClient) SetPool(ctx context.Context, browser int) (*protocol.PoolStatus, error) {
	f.poolSize = browser
	return &protocol.PoolStatus{Browser: protocol.PoolKind{Size: browser, Snapshot: true}}, nil
}
func (f *fakeClient) StartLoopbackForward(ctx context.Context, sandboxID string, sandboxPort, localPort int) (int, error) {
	return sandboxPort, nil
}

func TestMCPStdioLifecycle(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"yass_exec","arguments":{"sandbox":"alpha","command":"echo hi"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), &fakeClient{}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	var listResp map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	res := listResp["result"].(map[string]any)
	tools := res["tools"].([]any)
	if len(tools) != 19+len(protocol.BrowserTools) {
		t.Fatalf("expected %d MCP tools, got %d", 19+len(protocol.BrowserTools), len(tools))
	}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		if tool["name"] != "yass_new" {
			continue
		}
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		np, ok := props["network_policy"].(map[string]any)
		if !ok || len(np["enum"].([]any)) != 2 {
			t.Fatalf("yass_new must offer network_policy allow|deny, got %v", props["network_policy"])
		}
	}
	if !strings.Contains(lines[2], "hello from mcp") {
		t.Fatalf("expected exec stdout in tool response, got: %s", lines[2])
	}
}

func TestMCPBrowserTools(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_type","arguments":{"sandbox":"web","target":"e4","text":"Ada","submit":true}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_click","arguments":{"sandbox":"web","target":"e99"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_snapshot","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"snapshot","arguments":{"sandbox":"web"}}}`,
	}, "\n") + "\n"

	fc := &fakeClient{}
	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), fc, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d:\n%s", len(lines), out.String())
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Required   []string                  `json:"required"`
					Properties map[string]map[string]any `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	listed := map[string]bool{}
	for _, tool := range listResp.Result.Tools {
		listed[tool.Name] = true
		if !strings.HasPrefix(tool.Name, "browser_") {
			continue
		}
		if len(tool.InputSchema.Required) == 0 || tool.InputSchema.Required[0] != "sandbox" {
			t.Fatalf("%s must require sandbox, got %v", tool.Name, tool.InputSchema.Required)
		}
		for name, prop := range tool.InputSchema.Properties {
			if prop["type"] == "array" && prop["items"] == nil {
				t.Fatalf("%s.%s is an array without items", tool.Name, name)
			}
		}
	}
	for _, spec := range protocol.BrowserTools {
		if !listed[spec.Name] {
			t.Fatalf("tools/list is missing %s", spec.Name)
		}
	}

	type callResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	decode := func(line string) callResp {
		t.Helper()
		var r callResp
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return r
	}

	typed := decode(lines[1])
	if typed.Result.IsError || typed.Result.Content[0].Text != "ok browser_type" {
		t.Fatalf("browser_type = %+v", typed.Result)
	}
	stale := decode(lines[2])
	if !stale.Result.IsError || !strings.Contains(stale.Result.Content[0].Text, "new snapshot") {
		t.Fatalf("a stale ref must come back as an error that says to take a new snapshot, got %+v", stale.Result)
	}
	noSandbox := decode(lines[3])
	if !noSandbox.Result.IsError || noSandbox.Result.Content[0].Text != "sandbox is required" {
		t.Fatalf("missing sandbox = %+v", noSandbox.Result)
	}
	short := decode(lines[4])
	if !short.Result.IsError || !strings.Contains(short.Result.Content[0].Text, "unknown tool") {
		t.Fatalf("a name without the browser_ prefix must not be an MCP tool, got %+v", short.Result)
	}

	if len(fc.browserCalls) != 2 {
		t.Fatalf("expected 2 calls to reach the client, got %d", len(fc.browserCalls))
	}
	first := fc.browserCalls[0]
	if first.sandbox != "web" || first.tool != "browser_type" {
		t.Fatalf("first call = %+v", first)
	}
	if _, leaked := first.args["sandbox"]; leaked {
		t.Fatalf("sandbox must not be passed on as a tool argument")
	}
	if first.args["target"] != "e4" || first.args["text"] != "Ada" || first.args["submit"] != true {
		t.Fatalf("arguments were not passed through: %v", first.args)
	}
}

func TestMCPPoolTools(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pool_set","arguments":{"browser":3}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pool_set","arguments":{}}}`,
	}, "\n") + "\n"

	fc := &fakeClient{}
	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), fc, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d:\n%s", len(lines), out.String())
	}
	if fc.poolSize != 3 {
		t.Fatalf("pool_set did not reach the server: size %d", fc.poolSize)
	}
	type callResult struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	var status, missing callResult
	if err := json.Unmarshal([]byte(lines[1]), &status); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	if status.Result.IsError || !strings.Contains(status.Result.Content[0].Text, `"ready": 3`) {
		t.Fatalf("pool = %+v", status.Result)
	}
	if err := json.Unmarshal([]byte(lines[2]), &missing); err != nil {
		t.Fatalf("decode pool_set: %v", err)
	}
	if !missing.Result.IsError {
		t.Fatalf("pool_set without browser must be an error: %+v", missing.Result)
	}
}

func TestMCPCopyTool(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	call := func(id int, args map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": "yass_cp", "arguments": args}})
		return string(raw)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		call(2, map[string]any{"src": src, "dst": "box:/workspace/app", "exclude": []string{".env"}}),
		call(3, map[string]any{"src": "box:/workspace/missing", "dst": dst}),
		call(4, map[string]any{"src": src}),
	}, "\n") + "\n"

	fc := &fakeClient{}
	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), fc, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"yass_cp"`) {
		t.Fatal("yass_cp is not listed")
	}
	type callResult struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	var in, missing, bad callResult
	for i, v := range []*callResult{&in, &missing, &bad} {
		if err := json.Unmarshal([]byte(lines[i+1]), v); err != nil {
			t.Fatal(err)
		}
	}
	if in.Result.IsError || in.Result.Content[0].Text != "copied 1 file to box:/workspace/app" || fc.copiedTo != "box:/workspace/app" || fc.copiedBytes == 0 {
		t.Fatalf("copy in: %+v, sent to %q (%d bytes)", in.Result, fc.copiedTo, fc.copiedBytes)
	}
	if !missing.Result.IsError || !strings.Contains(missing.Result.Content[0].Text, "does not exist") {
		t.Fatalf("missing path: %+v", missing.Result)
	}
	if !bad.Result.IsError {
		t.Fatalf("a call without dst was accepted: %+v", bad.Result)
	}
}

func TestMCPNewRefusesUnknownArguments(t *testing.T) {
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"yass_new","arguments":{"name":"a","network":"deny"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"yass_new","arguments":{"name":"b","network_policy":"deny"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"yass_new"}}`,
	}, "\n") + "\n"
	fc := &fakeClient{}
	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), fc, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if len(fc.created) != 2 || fc.created[0].Name != "b" || fc.created[0].NetworkPolicy != "deny" {
		t.Fatalf("created %+v", fc.created)
	}
	if !strings.Contains(out.String(), "invalid yass_new arguments") {
		t.Fatalf("no plain message for the wrong name: %s", out.String())
	}
}
