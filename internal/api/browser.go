package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

const browserStackMissingMsg = "browser stack not installed"

// BrowserStackStartScript starts the desktop and CDP services. It exits 3 when
// the browser stack is not installed in the sandbox (for example, a warm
// snapshot that came out empty) and 1 when the services do not come up.
const BrowserStackStartScript = `set -e
for bin in Xvfb x11vnc websockify python3; do
  if ! command -v "$bin" >/dev/null 2>&1; then
    echo "` + browserStackMissingMsg + `: $bin is missing" >&2
    exit 3
  fi
done
export DISPLAY=:99
export NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules
export PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
port_open() {
  python3 -c "import socket,sys; s=socket.socket(); s.settimeout(0.2); sys.exit(0 if s.connect_ex(('127.0.0.1', int(sys.argv[1])))==0 else 1)" "$1" 2>/dev/null
}
if [ ! -S /tmp/.X11-unix/X99 ]; then
  nohup Xvfb :99 -screen 0 1280x800x24 -nolisten tcp >/tmp/yass-xvfb.log 2>&1 &
  for _ in $(seq 1 20); do
    [ -S /tmp/.X11-unix/X99 ] && break
    sleep 0.1
  done
fi
if ! pgrep -x openbox >/dev/null 2>&1 && command -v openbox >/dev/null 2>&1; then
  nohup openbox >/tmp/yass-wm.log 2>&1 &
fi
if ! pgrep -x x11vnc >/dev/null 2>&1 && command -v x11vnc >/dev/null 2>&1; then
  nohup x11vnc -display :99 -localhost -rfbport 5900 -forever -shared -nopw >/tmp/yass-x11vnc.log 2>&1 &
fi
if ! port_open 6080 && command -v websockify >/dev/null 2>&1; then
  nohup websockify --web /usr/share/novnc 127.0.0.1:6080 127.0.0.1:5900 >/tmp/yass-novnc.log 2>&1 &
fi
CHROME_BIN=$(find /ms-playwright -type f -name chrome 2>/dev/null | head -n 1 || true)
if [ -n "$CHROME_BIN" ] && ! port_open 9222; then
  mkdir -p /tmp/yass-chrome
  nohup "$CHROME_BIN" \
    --remote-debugging-address=127.0.0.1 \
    --remote-debugging-port=9222 \
    --no-sandbox \
    --disable-dev-shm-usage \
    --disable-gpu \
    --no-first-run \
    --no-default-browser-check \
    --window-size=1280,800 \
    --user-data-dir=/tmp/yass-chrome \
    about:blank >/tmp/yass-chrome.log 2>&1 &
fi
for _ in $(seq 1 75); do
  if port_open 6080 && port_open 9222; then
    exit 0
  fi
  sleep 0.2
done
port_open 6080 || echo "desktop (noVNC :6080) did not start; see /tmp/yass-x11vnc.log and /tmp/yass-novnc.log" >&2
port_open 9222 || echo "CDP (:9222) did not start; see /tmp/yass-chrome.log" >&2
exit 1`

var validKeyComboRe = regexp.MustCompile(`^[a-zA-Z0-9_+.-]{1,64}$`)

const verifyBrowserScript = `NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules PLAYWRIGHT_BROWSERS_PATH=/ms-playwright node -e '
const fs = require("fs");
const { chromium } = require("playwright");
(async () => {
  const browser = await chromium.launch({ headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] });
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  const errors = [];
  page.on("console", m => { if (m.type() === "error") errors.push(m.text()); });
  page.on("pageerror", e => errors.push(e.message || String(e)));
  let status = 0;
  try {
    const resp = await page.goto(process.env.YASS_VERIFY_URL, { waitUntil: "networkidle", timeout: 15000 });
    status = resp ? resp.status() : 0;
    await page.waitForTimeout(300);
    let shot = "";
    if (process.env.YASS_VERIFY_SHOT === "1") {
      await page.screenshot({ path: "/tmp/yass-verify.png", fullPage: true });
      shot = fs.readFileSync("/tmp/yass-verify.png").toString("base64");
    }
    console.log(JSON.stringify({ mode: "browser", status, console_errors: errors, screenshot_base64: shot }));
  } catch (err) {
    console.log(JSON.stringify({ mode: "browser", status, console_errors: errors, error: err.message || String(err) }));
  } finally {
    await browser.close();
  }
})();'`

const verifyHTTPScript = `if command -v curl >/dev/null 2>&1; then curl -s -o /dev/null -w "%{http_code}" --max-time 10 "$YASS_VERIFY_URL"; elif command -v wget >/dev/null 2>&1; then wget -S -O /dev/null -T 10 "$YASS_VERIFY_URL" 2>&1 | awk '/HTTP\// {code=$2} END {print code+0}'; else echo 0; fi`

func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func (s *Server) startBrowserServices(ctx context.Context, sandboxID string) bool {
	res, err := s.backend.Exec(ctx, sandboxID, protocol.ExecRequest{
		Command:        BrowserStackStartScript,
		TimeoutSeconds: 30,
	})
	return err == nil && res != nil && res.ExitCode == 0
}

func (s *Server) requireActiveSandbox(w http.ResponseWriter, r *http.Request) (*protocol.Sandbox, bool) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return nil, false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return nil, false
	}
	if sb.Status == "paused" {
		if err := s.wakeSandbox(r.Context(), sb); err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return nil, false
		}
	} else if sb.Status != "running" {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("sandbox %s is %s (must be running)", sb.Name, sb.Status),
			Code:  "not_running",
		})
		return nil, false
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	return sb, true
}

func (s *Server) handleStartBrowser(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        BrowserStackStartScript,
		TimeoutSeconds: 30,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	// Match the script's message rather than exit code 3 alone: nerdctl exec
	// reports a failed command as its own exit status 1.
	missing := res.ExitCode == 3 || strings.Contains(res.Stderr, browserStackMissingMsg)
	writeJSON(w, http.StatusOK, map[string]any{"ok": res.ExitCode == 0, "missing": missing, "stderr": res.Stderr})
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.VerifyRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.Port <= 0 {
		req.Port = 3000
	}
	if req.Path == "" {
		req.Path = "/"
	}
	if !strings.HasPrefix(req.Path, "/") {
		req.Path = "/" + req.Path
	}
	targetURL := fmt.Sprintf("http://127.0.0.1:%d%s", req.Port, req.Path)

	pwCheck, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        `NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules PLAYWRIGHT_BROWSERS_PATH=/ms-playwright node -e "require('playwright')" >/dev/null 2>&1`,
		TimeoutSeconds: 15,
	})
	hasBrowser := err == nil && pwCheck.ExitCode == 0

	if hasBrowser {
		takeShot := "0"
		if req.IncludeScreenshot {
			takeShot = "1"
		}
		script := "YASS_VERIFY_URL=" + shellQuote(targetURL) + " YASS_VERIFY_SHOT=" + takeShot + " " + verifyBrowserScript
		res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
			Command:        script,
			TimeoutSeconds: 45,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return
		}
		var out protocol.VerifyResponse
		lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
		lastLine := ""
		if len(lines) > 0 {
			lastLine = strings.TrimSpace(lines[len(lines)-1])
		}
		if err := json.Unmarshal([]byte(lastLine), &out); err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{
				Error: fmt.Sprintf("verify browser parse error: %v (stdout=%q stderr=%q)", err, res.Stdout, res.Stderr),
			})
			return
		}
		if out.ConsoleErrors == nil {
			out.ConsoleErrors = []string{}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	if req.RequireBrowser {
		writeJSON(w, http.StatusUnprocessableEntity, protocol.VerifyResponse{
			Mode:          "http",
			ConsoleErrors: []string{},
			Error:         "browser/playwright not installed in this sandbox (start with --browser or run yass setup --browser)",
		})
		return
	}

	httpCmd := "YASS_VERIFY_URL=" + shellQuote(targetURL) + "; " + verifyHTTPScript
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        httpCmd,
		TimeoutSeconds: 15,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	code, _ := strconv.Atoi(strings.TrimSpace(res.Stdout))
	out := protocol.VerifyResponse{
		Mode:          "http",
		Status:        code,
		ConsoleErrors: []string{},
	}
	if code == 0 {
		out.Error = fmt.Sprintf("failed to connect to %s", targetURL)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleComputerScreenshot(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	cmd := `DISPLAY=:99 scrot -o /tmp/yass-shot.png && base64 -w 0 /tmp/yass-shot.png`
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        cmd,
		TimeoutSeconds: 15,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("screenshot failed (was sandbox started with --browser?): %s", strings.TrimSpace(res.Stderr)),
		})
		return
	}
	writeJSON(w, http.StatusOK, protocol.ScreenshotResponse{
		PNG:    strings.TrimSpace(res.Stdout),
		Width:  1280,
		Height: 800,
	})
}

func (s *Server) handleComputerClick(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.ClickRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	clickExpr := "click 1"
	switch strings.ToLower(strings.TrimSpace(req.Button)) {
	case "", "left":
		clickExpr = "click 1"
	case "middle":
		clickExpr = "click 2"
	case "right":
		clickExpr = "click 3"
	case "double":
		clickExpr = "click --repeat 2 --delay 80 1"
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "button must be left, middle, right, or double"})
		return
	}
	cmd := fmt.Sprintf("DISPLAY=:99 xdotool mousemove --sync %d %d %s", req.X, req.Y, clickExpr)
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{Command: cmd, TimeoutSeconds: 10})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.TrimSpace(res.Stderr)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "x": req.X, "y": req.Y, "button": req.Button})
}

func (s *Server) handleComputerType(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.TypeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(req.Text))
	cmd := fmt.Sprintf("printf '%%s' %q | base64 -d | DISPLAY=:99 xdotool type --clearmodifiers --delay 12 --file -", encoded)
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{Command: cmd, TimeoutSeconds: 20})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.TrimSpace(res.Stderr)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleComputerKey(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.KeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	combo := strings.TrimSpace(req.Combo)
	if !validKeyComboRe.MatchString(combo) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid key combo"})
		return
	}
	cmd := fmt.Sprintf("DISPLAY=:99 xdotool key --clearmodifiers %s", combo)
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{Command: cmd, TimeoutSeconds: 10})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.TrimSpace(res.Stderr)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "combo": combo})
}

func (s *Server) handleComputerScroll(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.ScrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("DISPLAY=:99 xdotool mousemove --sync %d %d", req.X, req.Y))
	if req.DY != 0 {
		btn, count := 5, req.DY
		if req.DY < 0 {
			btn, count = 4, -req.DY
		}
		if count > 50 {
			count = 50
		}
		parts = append(parts, fmt.Sprintf("DISPLAY=:99 xdotool click --repeat %d %d", count, btn))
	}
	if req.DX != 0 {
		btn, count := 7, req.DX
		if req.DX < 0 {
			btn, count = 6, -req.DX
		}
		if count > 50 {
			count = 50
		}
		parts = append(parts, fmt.Sprintf("DISPLAY=:99 xdotool click --repeat %d %d", count, btn))
	}
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        strings.Join(parts, " && "),
		TimeoutSeconds: 10,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.TrimSpace(res.Stderr)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleComputerCursor(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.requireActiveSandbox(w, r)
	if !ok {
		return
	}
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
		Command:        "DISPLAY=:99 xdotool getmouselocation --shell",
		TimeoutSeconds: 10,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if res.ExitCode != 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.TrimSpace(res.Stderr)})
		return
	}
	var cur protocol.CursorResponse
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.HasPrefix(line, "X=") {
			cur.X, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "X=")))
		} else if strings.HasPrefix(line, "Y=") {
			cur.Y, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Y=")))
		}
	}
	writeJSON(w, http.StatusOK, cur)
}
