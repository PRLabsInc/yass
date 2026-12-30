package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	hookUsage      = "usage: yass hook claude | yass hook install claude [--settings <file>]"
	hookMatcher    = "mcp__.*__yass_exec"
	hookTimeout    = 4 * time.Second
	hookMaxInput   = 1 << 20
	hookExecSuffix = "__yass_exec"
)

var hookClaudeEvents = []string{"PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionDenied"}

type hookInput struct {
	Event     string `json:"hook_event_name"`
	SessionID string `json:"session_id"`
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
	Reason    string `json:"reason"`
	ToolInput struct {
		Sandbox string `json:"sandbox"`
		Command string `json:"command"`
	} `json:"tool_input"`
}

func cmdHook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", hookUsage)
	}
	switch args[0] {
	case "claude":
		hookReport(ctx, os.Stdin)
		return nil
	case "install":
		fs := flag.NewFlagSet("hook install", flag.ExitOnError)
		settings := fs.String("settings", "", "the Claude Code settings file to add the hooks to (default ~/.claude/settings.json)")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
			return err
		}
		if fs.NArg() != 1 || fs.Arg(0) != "claude" {
			return fmt.Errorf("%s", hookUsage)
		}
		path := *settings
		if path == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			path = filepath.Join(home, ".claude", "settings.json")
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		added, err := hookInstallClaude(path, self)
		if err != nil {
			return err
		}
		if added == 0 {
			fmt.Printf("Claude Code already reports proposed sandbox commands to yass (%s).\n", path)
			return nil
		}
		fmt.Printf("Added %d hooks to %s. New Claude Code sessions report each sandbox command they propose, so Playback can show the ones that did not run.\n", added, path)
		return nil
	default:
		return fmt.Errorf("%s", hookUsage)
	}
}

func hookRequest(in hookInput) (string, protocol.PlaybackProposalRequest, bool) {
	if !strings.HasSuffix(in.ToolName, hookExecSuffix) || in.ToolInput.Sandbox == "" || in.ToolInput.Command == "" {
		return "", protocol.PlaybackProposalRequest{}, false
	}
	id := in.ToolUseID
	if id == "" {
		sum := sha256.Sum256([]byte(in.SessionID + "\x00" + in.ToolName + "\x00" + in.ToolInput.Sandbox + "\x00" + in.ToolInput.Command))
		id = "h_" + hex.EncodeToString(sum[:12])
	}
	req := protocol.PlaybackProposalRequest{ID: id, Tool: in.ToolName, Source: "claude"}
	switch in.Event {
	case "PreToolUse":
		req.Event = protocol.PlaybackEventProposed
		req.Command = in.ToolInput.Command
	case "PostToolUse", "PostToolUseFailure":
		req.Event = protocol.PlaybackEventRan
	case "PermissionDenied":
		req.Event = protocol.PlaybackEventBlocked
		req.Reason = in.Reason
	default:
		return "", protocol.PlaybackProposalRequest{}, false
	}
	return in.ToolInput.Sandbox, req, true
}

func hookReport(ctx context.Context, stdin io.Reader) {
	raw, err := io.ReadAll(io.LimitReader(stdin, hookMaxInput))
	if err != nil {
		return
	}
	var in hookInput
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	sandbox, req, ok := hookRequest(in)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		cfg, err := config.Load()
		if err != nil {
			return
		}
		srv, err := cfg.Active()
		if err != nil {
			return
		}
		tc, err := connectServer(srv)
		if err != nil {
			return
		}
		defer tc.Close()
		_ = tc.PlaybackPropose(ctx, sandbox, req)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func hookInstallClaude(path, self string) (int, error) {
	settings := map[string]any{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &settings); err != nil {
				return 0, fmt.Errorf("%s is not valid JSON, so it was left alone: %w", path, err)
			}
		}
	case !os.IsNotExist(err):
		return 0, err
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	command := playbackHookCommand(self)
	added := 0
	for _, event := range hookClaudeEvents {
		groups, _ := hooks[event].([]any)
		if hookPresent(groups) {
			continue
		}
		hooks[event] = append(groups, map[string]any{
			"matcher": hookMatcher,
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 5}},
		})
		added++
	}
	if added == 0 {
		return 0, nil
	}
	settings["hooks"] = hooks
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp := path + ".yass-tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), mode); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	return added, nil
}

func playbackHookCommand(self string) string {
	return "'" + strings.ReplaceAll(self, "'", `'\''`) + "' hook claude"
}

func hookPresent(groups []any) bool {
	for _, g := range groups {
		group, _ := g.(map[string]any)
		handlers, _ := group["hooks"].([]any)
		for _, h := range handlers {
			handler, _ := h.(map[string]any)
			if c, _ := handler["command"].(string); strings.HasSuffix(c, " hook claude") {
				return true
			}
		}
	}
	return false
}
