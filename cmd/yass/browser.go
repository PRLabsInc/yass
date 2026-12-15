package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const browserToolsInstallScript = `set -e
if ! command -v npm >/dev/null 2>&1; then
  echo "browser stack not installed: npm is missing" >&2
  exit 3
fi
mkdir -p ` + protocol.BrowserToolsDir + `
npm install --no-audit --no-fund --prefix ` + protocol.BrowserToolsDir + ` ` + protocol.BrowserToolsPackage + ` >/dev/null
node -e "console.log('browser tools', require('` + protocol.BrowserToolsDir + `/node_modules/@playwright/mcp/package.json').version)"`

func browserUsage() string {
	var b strings.Builder
	b.WriteString("usage: yass browser <id|name> <tool> [arguments] [--option value] [--json '{...}']\n")
	b.WriteString("       yass browser <id|name> install\n")
	b.WriteString("       yass browser tools\n\nTools:\n")
	for _, t := range protocol.BrowserTools {
		line := "  " + t.ShortName()
		for _, p := range t.Params {
			if p.Positional {
				if p.Type == "array" {
					line += " <" + p.Name + "...>"
				} else {
					line += " <" + p.Name + ">"
				}
			}
		}
		for _, p := range t.Params {
			if p.Positional {
				continue
			}
			if p.Type == "boolean" {
				line += " [--" + p.Name + "]"
			} else {
				line += " [--" + p.Name + " <" + p.Type + ">]"
			}
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func browserArgValue(p protocol.BrowserToolParam, raw string) (any, error) {
	switch p.Type {
	case "number":
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("--%s needs a number, got %q", p.Name, raw)
		}
		return n, nil
	case "boolean":
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("--%s needs true or false, got %q", p.Name, raw)
		}
		return v, nil
	default:
		return raw, nil
	}
}

func parseBrowserToolArgs(tool protocol.BrowserTool, argv []string) (map[string]any, error) {
	out := map[string]any{}
	byName := map[string]protocol.BrowserToolParam{}
	var positional []protocol.BrowserToolParam
	for _, p := range tool.Params {
		byName[p.Name] = p
		if p.Positional {
			positional = append(positional, p)
		}
	}
	next := 0
	onlyPositional := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if !onlyPositional && arg == "--" {
			onlyPositional = true
			continue
		}
		if !onlyPositional && strings.HasPrefix(arg, "--") && len(arg) > 2 {
			name, value, hasValue := strings.Cut(arg[2:], "=")
			if name == "json" {
				if !hasValue {
					if i+1 >= len(argv) {
						return nil, fmt.Errorf("--json needs a JSON object")
					}
					i++
					value = argv[i]
				}
				var obj map[string]any
				if err := json.Unmarshal([]byte(value), &obj); err != nil {
					return nil, fmt.Errorf("--json is not a JSON object: %v", err)
				}
				for k, v := range obj {
					if _, known := byName[k]; !known {
						return nil, fmt.Errorf("%s has no argument %q", tool.ShortName(), k)
					}
					out[k] = v
				}
				continue
			}
			p, known := byName[name]
			if !known {
				return nil, fmt.Errorf("%s has no option --%s", tool.ShortName(), name)
			}
			if p.Type == "boolean" && !hasValue {
				out[name] = true
				continue
			}
			if !hasValue {
				if i+1 >= len(argv) {
					return nil, fmt.Errorf("--%s needs a value", name)
				}
				i++
				value = argv[i]
			}
			if p.Type == "array" {
				list, _ := out[name].([]any)
				out[name] = append(list, value)
				continue
			}
			v, err := browserArgValue(p, value)
			if err != nil {
				return nil, err
			}
			out[name] = v
			continue
		}
		if next >= len(positional) {
			return nil, fmt.Errorf("%s got an unexpected argument %q", tool.ShortName(), arg)
		}
		p := positional[next]
		if p.Type == "array" {
			list, _ := out[p.Name].([]any)
			out[p.Name] = append(list, arg)
			continue
		}
		v, err := browserArgValue(p, arg)
		if err != nil {
			return nil, err
		}
		out[p.Name] = v
		next++
	}
	for _, p := range tool.Params {
		if _, ok := out[p.Name]; p.Required && !ok {
			return nil, fmt.Errorf("%s needs <%s>", tool.ShortName(), p.Name)
		}
	}
	return out, nil
}

func cmdBrowser(ctx context.Context, args []string) error {
	if len(args) == 1 && (args[0] == "tools" || args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Println(browserUsage())
		return nil
	}
	if len(args) < 2 {
		return fmt.Errorf("%s", browserUsage())
	}
	name, toolName := args[0], args[1]

	if toolName == "install" {
		tc, _, err := connectActive()
		if err != nil {
			return err
		}
		defer tc.Close()
		sb, err := tc.GetSandbox(ctx, name)
		if err != nil {
			return err
		}
		fmt.Printf("→ Installing browser tools in %s...\n", sb.Name)
		res, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{Command: browserToolsInstallScript, TimeoutSeconds: 300})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			if strings.Contains(res.Stderr, "browser stack not installed") {
				return fmt.Errorf("%s has no browser stack: create a sandbox with `yass new <name> --browser`", sb.Name)
			}
			return fmt.Errorf("browser tools install failed (exit %d):\n%s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		fmt.Printf("✓ Installed: %s\n", strings.TrimSpace(res.Stdout))
		return nil
	}

	tool, ok := protocol.FindBrowserTool(toolName)
	if !ok {
		return fmt.Errorf("unknown browser tool %q\n\n%s", toolName, browserUsage())
	}
	toolArgs, err := parseBrowserToolArgs(tool, args[2:])
	if err != nil {
		return err
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	res, err := tc.BrowserTool(ctx, name, tool.Name, toolArgs)
	if err != nil {
		return err
	}
	if res.IsError {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(res.Text))
		return fmt.Errorf("%s failed", tool.Name)
	}
	fmt.Println(strings.TrimSpace(res.Text))
	return nil
}
