package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/filecopy"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/version"
)

type Client interface {
	Health(ctx context.Context) (*protocol.HealthResponse, error)
	ListSandboxes(ctx context.Context) ([]protocol.Sandbox, error)
	GetSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error)
	CreateSandbox(ctx context.Context, req protocol.CreateSandboxRequest) (*protocol.Sandbox, error)
	Exec(ctx context.Context, idOrName string, req protocol.ExecRequest) (*protocol.ExecResponse, error)
	ForkSandbox(ctx context.Context, source string, req protocol.ForkSandboxRequest) (*protocol.Sandbox, error)
	CreateSnapshot(ctx context.Context, idOrName, snapName string) (*protocol.Snapshot, error)
	DeleteSandbox(ctx context.Context, idOrName string) (string, error)
	CopyIn(ctx context.Context, idOrName string, dir string, archive io.Reader) (*protocol.CopyResult, error)
	CopyOut(ctx context.Context, idOrName string, path string) (io.ReadCloser, error)
	VerifySandbox(ctx context.Context, idOrName string, req protocol.VerifyRequest) (*protocol.VerifyResponse, error)
	ComputerScreenshot(ctx context.Context, idOrName string) (*protocol.ScreenshotResponse, error)
	ComputerClick(ctx context.Context, idOrName string, req protocol.ClickRequest) error
	ComputerType(ctx context.Context, idOrName string, text string) error
	ComputerKey(ctx context.Context, idOrName string, combo string) error
	ComputerScroll(ctx context.Context, idOrName string, req protocol.ScrollRequest) error
	ComputerCursor(ctx context.Context, idOrName string) (*protocol.CursorResponse, error)
	StartLoopbackForward(ctx context.Context, sandboxID string, sandboxPort, localPort int) (int, error)
	BrowserTool(ctx context.Context, idOrName, tool string, args map[string]any) (*protocol.BrowserToolResponse, error)
	Pool(ctx context.Context, withMemory bool) (*protocol.PoolStatus, error)
	SetPool(ctx context.Context, browser int) (*protocol.PoolStatus, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio runs a JSON-RPC 2.0 MCP server over r (stdin) and w (stdout).
func ServeStdio(ctx context.Context, c Client, r io.Reader, w io.Writer) error {
	return serve(ctx, &clientSource{cur: c, fixed: true}, r, w)
}

func ServeStdioLazy(ctx context.Context, connect func(context.Context) (Client, error), r io.Reader, w io.Writer) error {
	src := &clientSource{connect: connect}
	defer src.drop()
	return serve(ctx, src, r, w)
}

const healthProbeTimeout = 5 * time.Second

type clientSource struct {
	connect func(context.Context) (Client, error)
	cur     Client
	fixed   bool
}

func (s *clientSource) get(ctx context.Context) (Client, error) {
	if s.cur != nil {
		return s.cur, nil
	}
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("yass has no server connection")
	}
	s.cur = c
	return c, nil
}

func (s *clientSource) drop() {
	if s.fixed || s.cur == nil {
		return
	}
	if closer, ok := s.cur.(io.Closer); ok {
		_ = closer.Close()
	}
	s.cur = nil
}

func (s *clientSource) dropIfDead(ctx context.Context) {
	if s.fixed || s.cur == nil {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
	defer cancel()
	if _, err := s.cur.Health(probeCtx); err != nil {
		s.drop()
	}
}

func serve(ctx context.Context, src *clientSource, r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}

		// Notifications have no ID and expect no response.
		if req.ID == nil && req.Method == "notifications/initialized" {
			continue
		}

		resp := handleRequest(ctx, src, req)
		if req.ID != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

func handleRequest(ctx context.Context, src *clientSource, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{
					"name":    "yass",
					"version": version.Version,
				},
			},
		}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolDefinitions()},
		}

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, -32602, "invalid params")
		}
		text, isErr := callToolLazy(ctx, src, p.Name, p.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]string{{"type": "text", "text": text}},
				"isError": isErr,
			},
		}

	default:
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
}

func callToolLazy(ctx context.Context, src *clientSource, name string, rawArgs json.RawMessage) (string, bool) {
	c, err := src.get(ctx)
	if err != nil {
		return err.Error(), true
	}
	text, isErr := callTool(ctx, c, name, rawArgs)
	if isErr {
		src.dropIfDead(ctx)
	}
	return text, isErr
}

func callTool(ctx context.Context, c Client, name string, rawArgs json.RawMessage) (string, bool) {
	switch name {
	case "yass_status":
		h, err := c.Health(ctx)
		if err != nil {
			return err.Error(), true
		}
		sbs, err := c.ListSandboxes(ctx)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(map[string]any{"health": h, "sandboxes": sbs}, "", "  ")
		return string(b), false

	case "pool":
		st, err := c.Pool(ctx, true)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return string(b), false

	case "pool_set":
		var args struct {
			Browser *int `json:"browser"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Browser == nil {
			return "browser is required", true
		}
		st, err := c.SetPool(ctx, *args.Browser)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return string(b), false

	case "yass_new":
		var args protocol.CreateSandboxRequest
		if len(rawArgs) > 0 {
			dec := json.NewDecoder(bytes.NewReader(rawArgs))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&args); err != nil {
				return "invalid yass_new arguments: " + err.Error(), true
			}
		}
		sb, err := c.CreateSandbox(ctx, args)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(sb, "", "  ")
		return string(b), false

	case "yass_exec":
		var args struct {
			Sandbox        string `json:"sandbox"`
			Command        string `json:"command"`
			WorkDir        string `json:"work_dir,omitempty"`
			TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" || args.Command == "" {
			return "sandbox and command are required", true
		}
		res, err := c.Exec(ctx, args.Sandbox, protocol.ExecRequest{
			Command:        args.Command,
			WorkDir:        args.WorkDir,
			TimeoutSeconds: args.TimeoutSeconds,
		})
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b), res.ExitCode != 0

	case "yass_fork":
		var args struct {
			Source string `json:"source"`
			Name   string `json:"name,omitempty"`
			AtStep *int   `json:"at_step,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Source == "" {
			return "source sandbox or snapshot is required", true
		}
		if args.AtStep != nil {
			fc, ok := c.(PlaybackForkClient)
			if !ok {
				return "this connection cannot fork at a step", true
			}
			res, err := fc.PlaybackFork(ctx, args.Source, protocol.PlaybackForkRequest{Step: *args.AtStep, Name: args.Name})
			if err != nil {
				return err.Error(), true
			}
			b, _ := json.MarshalIndent(res, "", "  ")
			return string(b), false
		}
		sb, err := c.ForkSandbox(ctx, args.Source, protocol.ForkSandboxRequest{Name: args.Name})
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(sb, "", "  ")
		return string(b), false

	case "yass_snapshot":
		var args struct {
			Sandbox string `json:"sandbox"`
			Name    string `json:"name"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" || args.Name == "" {
			return "sandbox and name are required", true
		}
		snap, err := c.CreateSnapshot(ctx, args.Sandbox, args.Name)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(snap, "", "  ")
		return string(b), false

	case "yass_cp":
		var args struct {
			Src     string   `json:"src"`
			Dst     string   `json:"dst"`
			Exclude []string `json:"exclude,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Src == "" || args.Dst == "" {
			return "src and dst are required", true
		}
		if args.Src == "-" || args.Dst == "-" {
			return "src and dst must be paths", true
		}
		sum, err := filecopy.Copy(ctx, c, args.Src, args.Dst, filecopy.Options{Excludes: args.Exclude})
		if err != nil {
			return err.Error(), true
		}
		text := fmt.Sprintf("copied %d files to %s", sum.Files, sum.Target)
		if sum.Files == 1 {
			text = fmt.Sprintf("copied 1 file to %s", sum.Target)
		}
		if sum.Skipped > 0 {
			text += fmt.Sprintf(" (%d skipped: special files and links that point outside)", sum.Skipped)
		}
		return text, false

	case "yass_rm":
		var args struct {
			Sandbox string `json:"sandbox"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		del, err := c.DeleteSandbox(ctx, args.Sandbox)
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("deleted sandbox %s", del), false

	case "verify":
		var args struct {
			Sandbox           string `json:"sandbox"`
			Port              int    `json:"port,omitempty"`
			Path              string `json:"path,omitempty"`
			RequireBrowser    bool   `json:"require_browser,omitempty"`
			IncludeScreenshot bool   `json:"include_screenshot,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		res, err := c.VerifySandbox(ctx, args.Sandbox, protocol.VerifyRequest{
			Port:              args.Port,
			Path:              args.Path,
			RequireBrowser:    args.RequireBrowser,
			IncludeScreenshot: args.IncludeScreenshot,
		})
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		return string(b), res.Error != "" || len(res.ConsoleErrors) > 0 || res.Status >= 400 || res.Status == 0

	case "desktop_url":
		var args struct {
			Sandbox string `json:"sandbox"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		sb, err := c.GetSandbox(ctx, args.Sandbox)
		if err != nil {
			return err.Error(), true
		}
		port, err := c.StartLoopbackForward(ctx, sb.ID, 6080, 0)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.Marshal(map[string]string{
			"url": fmt.Sprintf("http://127.0.0.1:%d/vnc.html?autoconnect=true&resize=scale", port),
		})
		return string(b), false

	case "cdp_url":
		var args struct {
			Sandbox string `json:"sandbox"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		sb, err := c.GetSandbox(ctx, args.Sandbox)
		if err != nil {
			return err.Error(), true
		}
		port, err := c.StartLoopbackForward(ctx, sb.ID, 9222, 0)
		if err != nil {
			return err.Error(), true
		}
		wsURL := fmt.Sprintf("http://127.0.0.1:%d", port)
		hc := &http.Client{Timeout: 3 * time.Second}
		if resp, err := hc.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port)); err == nil {
			var ver struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&ver)
			resp.Body.Close()
			if ver.WebSocketDebuggerURL != "" {
				if u, perr := url.Parse(ver.WebSocketDebuggerURL); perr == nil {
					u.Host = fmt.Sprintf("127.0.0.1:%d", port)
					wsURL = u.String()
				}
			}
		}
		b, _ := json.Marshal(map[string]string{"url": wsURL})
		return string(b), false

	case "screenshot":
		var args struct {
			Sandbox string `json:"sandbox"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		res, err := c.ComputerScreenshot(ctx, args.Sandbox)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.Marshal(res)
		return string(b), false

	case "click":
		var args struct {
			Sandbox string `json:"sandbox"`
			X       int    `json:"x"`
			Y       int    `json:"y"`
			Button  string `json:"button,omitempty"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox, x, and y are required", true
		}
		if err := c.ComputerClick(ctx, args.Sandbox, protocol.ClickRequest{X: args.X, Y: args.Y, Button: args.Button}); err != nil {
			return err.Error(), true
		}
		return `{"ok":true}`, false

	case "type":
		var args struct {
			Sandbox string `json:"sandbox"`
			Text    string `json:"text"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox and text are required", true
		}
		if err := c.ComputerType(ctx, args.Sandbox, args.Text); err != nil {
			return err.Error(), true
		}
		return `{"ok":true}`, false

	case "key":
		var args struct {
			Sandbox string `json:"sandbox"`
			Combo   string `json:"combo"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" || args.Combo == "" {
			return "sandbox and combo are required", true
		}
		if err := c.ComputerKey(ctx, args.Sandbox, args.Combo); err != nil {
			return err.Error(), true
		}
		return `{"ok":true}`, false

	case "scroll":
		var args struct {
			Sandbox string `json:"sandbox"`
			X       int    `json:"x"`
			Y       int    `json:"y"`
			DX      int    `json:"dx"`
			DY      int    `json:"dy"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		if err := c.ComputerScroll(ctx, args.Sandbox, protocol.ScrollRequest{X: args.X, Y: args.Y, DX: args.DX, DY: args.DY}); err != nil {
			return err.Error(), true
		}
		return `{"ok":true}`, false

	case "cursor":
		var args struct {
			Sandbox string `json:"sandbox"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Sandbox == "" {
			return "sandbox is required", true
		}
		res, err := c.ComputerCursor(ctx, args.Sandbox)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.Marshal(res)
		return string(b), false

	case "playback":
		return callPlaybackTool(ctx, c, rawArgs)

	default:
		if _, ok := protocol.FindBrowserTool(name); ok && strings.HasPrefix(name, "browser_") {
			return callBrowserTool(ctx, c, name, rawArgs)
		}
		return "unknown tool: " + name, true
	}
}

func callBrowserTool(ctx context.Context, c Client, name string, rawArgs json.RawMessage) (string, bool) {
	args := map[string]any{}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments", true
		}
	}
	sandbox, _ := args["sandbox"].(string)
	if sandbox == "" {
		return "sandbox is required", true
	}
	delete(args, "sandbox")
	res, err := c.BrowserTool(ctx, sandbox, name, args)
	if err != nil {
		return err.Error(), true
	}
	return res.Text, res.IsError
}

func browserToolDefinitions() []map[string]any {
	defs := make([]map[string]any, 0, len(protocol.BrowserTools))
	for _, t := range protocol.BrowserTools {
		props := map[string]any{
			"sandbox": map[string]any{"type": "string", "description": "Sandbox ID or name, started with --browser"},
		}
		required := []string{"sandbox"}
		for _, p := range t.Params {
			prop := map[string]any{"type": p.Type, "description": p.Description}
			if p.Type == "array" {
				if p.Name == "fields" {
					prop["items"] = map[string]any{"type": "object"}
				} else {
					prop["items"] = map[string]any{"type": "string"}
				}
			}
			props[p.Name] = prop
			if p.Required {
				required = append(required, p.Name)
			}
		}
		defs = append(defs, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": map[string]any{"type": "object", "required": required, "properties": props},
		})
	}
	return defs
}

func errResp(id any, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

func toolDefinitions() []map[string]any {
	return append(append(coreToolDefinitions(), playbackToolDefinition()), browserToolDefinitions()...)
}

func coreToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "yass_status",
			"description": "Show remote yass server health, CPU count, free memory and disk, and active sandboxes.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "pool",
			"description": "Show the ready pool: how many pre-started browser sandboxes the server keeps so yass_new with browser returns at once, how many are ready, and the memory each one holds.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "pool_set",
			"description": "Set how many pre-started browser sandboxes the server keeps ready (0 turns the pool off). Each ready sandbox holds about 250 MB of memory.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"browser": map[string]any{"type": "integer", "minimum": 0, "maximum": protocol.PoolMaxSize, "description": "Number of browser sandboxes to keep ready"},
				},
				"required": []string{"browser"},
			},
		},
		{
			"name":        "yass_new",
			"description": "Create a new isolated Linux sandbox on the remote yass server.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":           map[string]string{"type": "string", "description": "Optional friendly sandbox name"},
					"from":           map[string]string{"type": "string", "description": "Optional saved snapshot name (e.g. claude-ready or yass-browser)"},
					"image":          map[string]string{"type": "string", "description": "Base image (default: the claude-ready snapshot from yass setup when it exists, else ubuntu:24.04)"},
					"browser":        map[string]string{"type": "boolean", "description": "Start with Playwright Chromium, CDP :9222, Xvfb + noVNC :6080, and computer-use tools"},
					"network_policy": map[string]any{"type": "string", "enum": []string{"allow", "deny"}, "description": "allow gives the sandbox internet access; deny cuts it off from the internet while it still reaches its model through the yass proxy. Default: allow, or what the from snapshot had"},
				},
			},
		},
		{
			"name":        "yass_exec",
			"description": "Execute a shell command inside an isolated yass sandbox and return stdout, stderr, and exit_code.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "command"},
				"properties": map[string]any{
					"sandbox":         map[string]string{"type": "string", "description": "Sandbox ID or name"},
					"command":         map[string]string{"type": "string", "description": "Shell command to execute"},
					"work_dir":        map[string]string{"type": "string", "description": "Working directory (default /workspace)"},
					"timeout_seconds": map[string]string{"type": "integer", "description": "Timeout in seconds (default 60)"},
				},
			},
		},
		{
			"name":        "yass_fork",
			"description": "Fork an existing sandbox or saved snapshot into a new isolated sandbox in under 1 second.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"source"},
				"properties": map[string]any{
					"source":  map[string]string{"type": "string", "description": "Source sandbox ID/name or saved snapshot name"},
					"name":    map[string]string{"type": "string", "description": "Optional name for the forked sandbox"},
					"at_step": map[string]string{"type": "integer", "description": "Optional playback step number of a source sandbox: the fork gets the work-folder files as saved at or before that step. Installed packages, processes and ignored files stay as they are now"},
				},
			},
		},
		{
			"name":        "yass_snapshot",
			"description": "Save a copy-on-write checkpoint snapshot of a sandbox (for rollback or parallel forking).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "name"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string", "description": "Sandbox ID or name"},
					"name":    map[string]string{"type": "string", "description": "Unique snapshot name"},
				},
			},
		},
		{
			"name":        "yass_cp",
			"description": "Copy a file or folder between this machine and a sandbox, in either direction. One of src and dst is a path on this machine; the other is <sandbox>:/absolute/path. A folder is copied to exactly the dst path. Bytes go straight to the server, not through the conversation. Use this instead of pasting file contents through yass_exec.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"src", "dst"},
				"properties": map[string]any{
					"src":     map[string]string{"type": "string", "description": "Local path, or <sandbox>:/absolute/path"},
					"dst":     map[string]string{"type": "string", "description": "Local path, or <sandbox>:/absolute/path"},
					"exclude": map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "Glob patterns to leave out when copying a local folder in, matched against each name and relative path, for example .git, node_modules, .env"},
				},
			},
		},
		{
			"name":        "yass_rm",
			"description": "Delete a sandbox on the remote yass server.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string", "description": "Sandbox ID or name"},
				},
			},
		},
		{
			"name":        "verify",
			"description": "Verify a web app inside a sandbox using Playwright Chromium (or HTTP fallback unless require_browser=true).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox":            map[string]string{"type": "string"},
					"port":               map[string]string{"type": "integer"},
					"path":               map[string]string{"type": "string"},
					"require_browser":    map[string]string{"type": "boolean"},
					"include_screenshot": map[string]string{"type": "boolean"},
				},
			},
		},
		{
			"name":        "desktop_url",
			"description": "Forward noVNC (:6080) over SSH and return the localhost desktop URL.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "cdp_url",
			"description": "Forward Chromium CDP (:9222) over SSH and return the ws:// debugger endpoint.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "screenshot",
			"description": "Capture a PNG screenshot of the sandbox X display (:99).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "click",
			"description": "Click at pixel (x, y) on the sandbox X display. For web pages prefer browser_click, which clicks an element by ref.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "x", "y"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
					"x":       map[string]string{"type": "integer"},
					"y":       map[string]string{"type": "integer"},
					"button":  map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "type",
			"description": "Type text into the focused window on the sandbox X display. For web pages prefer browser_type, which fills an element by ref.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "text"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
					"text":    map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "key",
			"description": "Send a key combo (e.g. Return, ctrl+l) to the sandbox X display.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "combo"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
					"combo":   map[string]string{"type": "string"},
				},
			},
		},
		{
			"name":        "scroll",
			"description": "Scroll at (x, y) by (dx, dy) on the sandbox X display.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox", "x", "y"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
					"x":       map[string]string{"type": "integer"},
					"y":       map[string]string{"type": "integer"},
					"dx":      map[string]string{"type": "integer"},
					"dy":      map[string]string{"type": "integer"},
				},
			},
		},
		{
			"name":        "cursor",
			"description": "Return the current mouse cursor (x, y) on the sandbox X display.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"sandbox"},
				"properties": map[string]any{
					"sandbox": map[string]string{"type": "string"},
				},
			},
		},
	}
}
