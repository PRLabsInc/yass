package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	browserToolsMissingMsg  = "browser tools not installed"
	browserToolsRefusedMsg  = "browser tools not running"
	browserToolsMaxArgBytes = 64 * 1024
	browserToolsMaxText     = 100 * 1024
)

var browserToolsCLI = protocol.BrowserToolsDir + "/node_modules/@playwright/mcp/cli.js"

var browserToolsURL = fmt.Sprintf("http://127.0.0.1:%d/mcp", protocol.BrowserToolsPort)

var browserToolsLaunch = fmt.Sprintf(`if [ -f %[1]s ] && ! curl -s -o /dev/null -m 1 http://127.0.0.1:%[2]d/ 2>/dev/null; then
  mkdir -p /tmp/yass-browser-tools
  (cd %[3]s && nohup node %[1]s --cdp-endpoint http://127.0.0.1:9222 --host 127.0.0.1 --port %[2]d --shared-browser-context --snapshot-mode none --codegen none --image-responses omit --timeout-settle 0 --output-dir /tmp/yass-browser-tools --output-max-size 20000000 >/tmp/yass-browser-tools.log 2>&1 &)
fi`, browserToolsCLI, protocol.BrowserToolsPort, protocol.BrowserToolsDir)

var BrowserToolsEnsureScript = fmt.Sprintf(`if [ ! -f %[1]s ]; then
  echo "%[2]s" >&2
  exit 3
fi
if ! curl -s -o /dev/null -m 1 http://127.0.0.1:9222/json/version 2>/dev/null; then
  echo "Chromium is not running in this sandbox" >&2
  exit 4
fi
%[3]s
for _ in $(seq 1 100); do
  if curl -s -o /dev/null -m 1 http://127.0.0.1:%[4]d/ 2>/dev/null; then
    exit 0
  fi
  sleep 0.1
done
echo "browser tools did not start; see /tmp/yass-browser-tools.log" >&2
exit 1`, browserToolsCLI, browserToolsMissingMsg, browserToolsLaunch, protocol.BrowserToolsPort)

var (
	errBrowserToolsMissing = errors.New(browserToolsMissingMsg)
	errBrowserToolsRefused = errors.New(browserToolsRefusedMsg)
	errBrowserToolsSession = errors.New("browser tools session expired")
	browserSessionIDRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

type browserToolSessions struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	ids   map[string]string
}

func (b *browserToolSessions) lock(sandboxID string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.locks == nil {
		b.locks = map[string]*sync.Mutex{}
		b.ids = map[string]string{}
	}
	l, ok := b.locks[sandboxID]
	if !ok {
		l = &sync.Mutex{}
		b.locks[sandboxID] = l
	}
	return l
}

func (b *browserToolSessions) get(sandboxID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ids[sandboxID]
}

func (b *browserToolSessions) set(sandboxID, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ids == nil {
		b.ids = map[string]string{}
	}
	if id == "" {
		delete(b.ids, sandboxID)
		return
	}
	b.ids[sandboxID] = id
}

func (b *browserToolSessions) forget(sandboxID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.ids, sandboxID)
	delete(b.locks, sandboxID)
}

func browserToolsPost(payload []byte, sessionID string, timeoutSeconds int) string {
	header := ""
	if sessionID != "" {
		header = fmt.Sprintf(" -H 'mcp-session-id: %s'", sessionID)
	}
	return fmt.Sprintf(`printf %%s '%s' | base64 -d | curl -sS -m %d -i -X POST -H 'content-type: application/json' -H 'accept: application/json, text/event-stream'%s --data-binary @- %s
rc=$?
if [ $rc -ne 0 ]; then
  if [ ! -f %s ]; then
    echo "%s" >&2
    exit 3
  fi
  if [ $rc -eq 7 ]; then
    echo "%s" >&2
  fi
  exit $rc
fi`, base64.StdEncoding.EncodeToString(payload), timeoutSeconds, header, browserToolsURL, browserToolsCLI, browserToolsMissingMsg, browserToolsRefusedMsg)
}

type browserToolsHTTP struct {
	status    int
	sessionID string
	body      string
}

func parseBrowserToolsHTTP(raw string) browserToolsHTTP {
	var out browserToolsHTTP
	rest := raw
	for strings.HasPrefix(rest, "HTTP/") {
		head, body, found := strings.Cut(rest, "\r\n\r\n")
		if !found {
			head, body, found = strings.Cut(rest, "\n\n")
		}
		lines := strings.Split(head, "\n")
		parts := strings.Fields(lines[0])
		if len(parts) >= 2 {
			fmt.Sscanf(parts[1], "%d", &out.status)
		}
		for _, line := range lines[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
			if ok && strings.EqualFold(strings.TrimSpace(k), "mcp-session-id") {
				out.sessionID = strings.TrimSpace(v)
			}
		}
		rest = body
		if !found {
			rest = ""
		}
	}
	out.body = rest
	return out
}

func browserToolsRPCBody(body string) []byte {
	last := ""
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if strings.HasPrefix(data, "{") {
				last = data
			}
		}
	}
	if last != "" {
		return []byte(last)
	}
	return []byte(strings.TrimSpace(body))
}

func (s *Server) browserToolsExec(ctx context.Context, sandboxID string, payload []byte, sessionID string, timeoutSeconds int) (browserToolsHTTP, error) {
	res, err := s.backend.Exec(ctx, sandboxID, protocol.ExecRequest{
		Command:        browserToolsPost(payload, sessionID, timeoutSeconds),
		TimeoutSeconds: timeoutSeconds + 10,
	})
	if err != nil {
		return browserToolsHTTP{}, err
	}
	if res.ExitCode != 0 {
		switch {
		case strings.Contains(res.Stderr, browserToolsMissingMsg):
			return browserToolsHTTP{}, errBrowserToolsMissing
		case strings.Contains(res.Stderr, browserToolsRefusedMsg):
			return browserToolsHTTP{}, errBrowserToolsRefused
		}
		return browserToolsHTTP{}, fmt.Errorf("browser tools request failed: %s", strings.TrimSpace(res.Stderr))
	}
	return parseBrowserToolsHTTP(res.Stdout), nil
}

func (s *Server) browserToolsOpenSession(ctx context.Context, sandboxID string) (string, error) {
	initBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]string{"name": "yassd", "version": "1"},
		},
	})
	resp, err := s.browserToolsExec(ctx, sandboxID, initBody, "", 30)
	if err != nil {
		return "", err
	}
	if resp.status >= 300 || !browserSessionIDRe.MatchString(resp.sessionID) {
		return "", fmt.Errorf("browser tools did not open a session (HTTP %d)", resp.status)
	}
	readyBody, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if _, err := s.browserToolsExec(ctx, sandboxID, readyBody, resp.sessionID, 30); err != nil {
		return "", err
	}
	return resp.sessionID, nil
}

func (s *Server) browserToolsCallOnce(ctx context.Context, sandboxID, sessionID, tool string, args map[string]any) (*protocol.BrowserToolResponse, error) {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": args},
	})
	resp, err := s.browserToolsExec(ctx, sandboxID, body, sessionID, 90)
	if err != nil {
		return nil, err
	}
	if resp.status == http.StatusNotFound || resp.status == http.StatusBadRequest {
		return nil, errBrowserToolsSession
	}
	var rpc struct {
		Result *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(browserToolsRPCBody(resp.body), &rpc); err != nil {
		return nil, fmt.Errorf("browser tools returned an unreadable answer (HTTP %d)", resp.status)
	}
	if rpc.Error != nil {
		return &protocol.BrowserToolResponse{Text: rpc.Error.Message, IsError: true}, nil
	}
	if rpc.Result == nil {
		return nil, fmt.Errorf("browser tools returned no result (HTTP %d)", resp.status)
	}
	var parts []string
	for _, c := range rpc.Result.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	out := &protocol.BrowserToolResponse{Text: strings.Join(parts, "\n"), IsError: rpc.Result.IsError}
	if len(out.Text) > browserToolsMaxText {
		out.Text = strings.ToValidUTF8(out.Text[:browserToolsMaxText], "") + "\n[output cut at 100 KB; narrow it with target, depth, level or filter]"
		out.Truncated = true
	}
	return out, nil
}

func (s *Server) browserToolsCall(ctx context.Context, sandboxID, tool string, args map[string]any) (*protocol.BrowserToolResponse, error) {
	lock := s.browserTools.lock(sandboxID)
	lock.Lock()
	defer lock.Unlock()

	started := false
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		sessionID := s.browserTools.get(sandboxID)
		if sessionID == "" {
			id, err := s.browserToolsOpenSession(ctx, sandboxID)
			if errors.Is(err, errBrowserToolsRefused) && !started {
				started = true
				if err := s.browserToolsEnsure(ctx, sandboxID); err != nil {
					return nil, err
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			sessionID = id
			s.browserTools.set(sandboxID, id)
		}
		out, err := s.browserToolsCallOnce(ctx, sandboxID, sessionID, tool, args)
		if errors.Is(err, errBrowserToolsSession) || errors.Is(err, errBrowserToolsRefused) {
			s.browserTools.set(sandboxID, "")
			lastErr = err
			continue
		}
		return out, err
	}
	return nil, lastErr
}

func (s *Server) browserToolsEnsure(ctx context.Context, sandboxID string) error {
	res, err := s.backend.Exec(ctx, sandboxID, protocol.ExecRequest{
		Command:        BrowserToolsEnsureScript,
		TimeoutSeconds: 30,
	})
	if err != nil {
		return err
	}
	if res.ExitCode == 0 {
		return nil
	}
	if strings.Contains(res.Stderr, browserToolsMissingMsg) {
		return errBrowserToolsMissing
	}
	return fmt.Errorf("%s", strings.TrimSpace(res.Stderr))
}

func (s *Server) handleBrowserTool(w http.ResponseWriter, r *http.Request) {
	tool, ok := protocol.FindBrowserTool(r.PathValue("tool"))
	if !ok {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: fmt.Sprintf("unknown browser tool %q", r.PathValue("tool")), Code: "unknown_tool"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, browserToolsMaxArgBytes+1))
	if err != nil || len(raw) > browserToolsMaxArgBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, protocol.ErrorResponse{Error: "arguments are larger than 64 KB", Code: "arguments_too_large"})
		return
	}
	args := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
			return
		}
	}
	filtered, missing := tool.FilterArguments(args)
	if missing != "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: fmt.Sprintf("%s needs %q", tool.Name, missing), Code: "missing_argument"})
		return
	}
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	out, err := s.browserToolsCall(r.Context(), sb.ID, tool.Name, filtered)
	if errors.Is(err, errBrowserToolsMissing) {
		msg := fmt.Sprintf("browser tools are not installed in %s: run `yass browser %s install`, or run `yass setup --browser` once so new --browser sandboxes include them", sb.Name, sb.Name)
		if !sb.Browser {
			msg = fmt.Sprintf("%s was not started with --browser: create one with `yass new <name> --browser`", sb.Name)
		}
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: msg, Code: "browser_tools_missing"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error(), Code: "browser_tools_failed"})
		return
	}
	writeJSON(w, http.StatusOK, out)
}
