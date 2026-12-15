package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	yassruntime "github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
)

type shellSandbox struct {
	dir string
	bin string
	mu  sync.Mutex
	ran []string
}

func newShellSandbox(t *testing.T, hasPlaywright bool) *shellSandbox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	check := "exit 1"
	if hasPlaywright {
		check = "exit 0"
	}
	node := "#!/bin/sh\nif [ \"$2\" = \"require('playwright')\" ]; then " + check + "; fi\n" +
		"printf '%s' \"$YASS_VERIFY_URL\" > " + dir + "/node-url\n" +
		"printf '%s' \"$YASS_VERIFY_SHOT\" > " + dir + "/node-shot\n" +
		"printf '%s' \"$2\" > " + dir + "/node-script\n" +
		"echo '{\"mode\":\"browser\",\"status\":200,\"console_errors\":[]}'\n"
	curl := "#!/bin/sh\nfor a; do last=$a; done\nprintf '%s' \"$last\" > " + dir + "/curl-url\nprintf 204\n"
	for name, body := range map[string]string{"node": node, "curl": curl} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &shellSandbox{dir: dir, bin: bin}
}

func (s *shellSandbox) exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	s.mu.Lock()
	s.ran = append(s.ran, req.Command)
	s.mu.Unlock()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", req.Command)
	cmd.Dir = s.dir
	cmd.Env = []string{"PATH=" + s.bin + ":/usr/bin:/bin"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, err
		}
		code = exitErr.ExitCode()
	}
	return &protocol.ExecResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}, nil
}

func (s *shellSandbox) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

func hostileVerifyPath(dir string) string {
	return "/a'; touch " + dir + "/canary1; echo '$(touch " + dir + "/canary2)`touch " + dir + "/canary3`\"; touch " + dir + "/canary4; \"\\"
}

func assertNoCanary(t *testing.T, dir string) {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(dir, "canary*"))
	if len(found) > 0 {
		t.Fatalf("request data ran as shell code: %v", found)
	}
}

func newVerifySandbox(t *testing.T, sh *shellSandbox) string {
	t.Helper()
	ts, _ := newBrowserTestServer(t, &yassruntime.MockBackend{ExecFunc: sh.exec})
	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "web"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	return ts.URL + "/v1/sandboxes/web/verify"
}

func TestVerifyBrowserKeepsRequestDataOutOfTheScript(t *testing.T) {
	sh := newShellSandbox(t, true)
	url := newVerifySandbox(t, sh)
	path := hostileVerifyPath(sh.dir)

	resp := doAuthed(t, http.MethodPost, url, protocol.VerifyRequest{Port: 8080, Path: path, IncludeScreenshot: true})
	var out protocol.VerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || out.Mode != "browser" || out.Status != 200 {
		t.Fatalf("verify: %d %+v", resp.StatusCode, out)
	}
	assertNoCanary(t, sh.dir)
	if got, want := sh.read(t, "node-url"), "http://127.0.0.1:8080"+path; got != want {
		t.Fatalf("the page URL must reach the script unchanged:\n got %q\nwant %q", got, want)
	}
	if got := sh.read(t, "node-shot"); got != "1" {
		t.Fatalf("screenshot flag = %q", got)
	}
	script := sh.read(t, "node-script")
	if strings.Contains(script, "canary") || strings.Contains(script, "8080") || !strings.Contains(script, "process.env.YASS_VERIFY_URL") {
		t.Fatalf("the script text must be the same for every request:\n%s", script)
	}

	resp = doAuthed(t, http.MethodPost, url, protocol.VerifyRequest{})
	resp.Body.Close()
	if got := sh.read(t, "node-url"); got != "http://127.0.0.1:3000/" {
		t.Fatalf("default URL = %q", got)
	}
	if got := sh.read(t, "node-shot"); got != "0" {
		t.Fatalf("screenshot flag = %q", got)
	}
	if again := sh.read(t, "node-script"); again != script {
		t.Fatal("the script text changed between requests")
	}
}

func TestVerifyHTTPFallbackKeepsRequestDataOutOfTheShell(t *testing.T) {
	sh := newShellSandbox(t, false)
	url := newVerifySandbox(t, sh)
	path := hostileVerifyPath(sh.dir)

	resp := doAuthed(t, http.MethodPost, url, protocol.VerifyRequest{Path: path})
	var out protocol.VerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || out.Mode != "http" || out.Status != 204 {
		t.Fatalf("verify: %d %+v", resp.StatusCode, out)
	}
	assertNoCanary(t, sh.dir)
	if got, want := sh.read(t, "curl-url"), "http://127.0.0.1:3000"+path; got != want {
		t.Fatalf("the URL must reach curl unchanged:\n got %q\nwant %q", got, want)
	}
}

func TestComputerHandlersKeepRequestDataOutOfTheShell(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	ts, _ := newBrowserTestServer(t, &yassruntime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		mu.Lock()
		ran = append(ran, req.Command)
		mu.Unlock()
		return &protocol.ExecResponse{}, nil
	}})
	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "desk"})
	resp.Body.Close()
	base := ts.URL + "/v1/sandboxes/desk/computer/"
	hostile := "'; touch /tmp/x; $(id) `id`"

	resp = doAuthed(t, http.MethodPost, base+"type", protocol.TypeRequest{Text: hostile})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("type: %d", resp.StatusCode)
	}
	resp = doAuthed(t, http.MethodPost, base+"key", protocol.KeyRequest{Combo: "ctrl+c; id"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a key combo with shell characters must be refused, got %d", resp.StatusCode)
	}
	resp = doAuthed(t, http.MethodPost, base+"click", protocol.ClickRequest{X: 1, Y: 2, Button: "left; id"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unknown button must be refused, got %d", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, cmd := range ran {
		if strings.Contains(cmd, "touch") || strings.Contains(cmd, "$(id)") || strings.Contains(cmd, "; id") {
			t.Fatalf("request text reached a shell command: %s", cmd)
		}
	}
}

type unsizedReader struct{ io.Reader }

func postRaw(t *testing.T, url string, body io.Reader) (int, protocol.ErrorResponse) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, body)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", url, err)
	}
	defer resp.Body.Close()
	var e protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&e)
	return resp.StatusCode, e
}

func TestRequestBodiesAreCappedForEveryRoute(t *testing.T) {
	const limit = 1 << 20
	var mu sync.Mutex
	execs := 0
	ts, st := newBrowserTestServer(t, &yassruntime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		mu.Lock()
		execs++
		mu.Unlock()
		return &protocol.ExecResponse{}, nil
	}})
	padded := func(doc string, size int) []byte {
		return append([]byte(doc), bytes.Repeat([]byte(" "), size-len(doc))...)
	}

	status, _ := postRaw(t, ts.URL+"/v1/sandboxes", bytes.NewReader(padded(`{"name":"fits"}`, limit)))
	if status != http.StatusCreated {
		t.Fatalf("a body at the limit must be accepted, got %d", status)
	}

	for name, body := range map[string]io.Reader{
		"declared length": bytes.NewReader(padded(`{"name":"big"}`, limit+1)),
		"chunked":         unsizedReader{bytes.NewReader(padded(`{"name":"big"}`, limit+1))},
	} {
		status, e := postRaw(t, ts.URL+"/v1/sandboxes", body)
		if status != http.StatusRequestEntityTooLarge || e.Code != "body_too_large" {
			t.Fatalf("%s: an oversized body must be refused with 413, got %d %+v", name, status, e)
		}
	}
	for _, route := range []string{"/v1/sandboxes/fits/fork", "/v1/sandboxes/fits/verify", "/v1/sandboxes/fits/exec", "/v1/secrets", "/v1/webhooks", "/v1/accounts"} {
		status, _ := postRaw(t, ts.URL+route, unsizedReader{bytes.NewReader(padded(`{"name":"big2","command":"true"}`, limit+1))})
		if status != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s: expected 413, got %d", route, status)
		}
	}
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/v1/pool", unsizedReader{bytes.NewReader(padded(`{}`, limit+1))})
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("pool: expected 413, got %d", resp.StatusCode)
	}

	list, err := st.ListSandboxes(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("refused requests must not create anything: %d sandboxes, %v", len(list), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if execs != 0 {
		t.Fatalf("refused requests must not run commands, ran %d", execs)
	}

	unauth, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes", bytes.NewReader(padded(`{}`, limit+1)))
	resp, err = http.DefaultClient.Do(unauth)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth is checked before the body, got %d", resp.StatusCode)
	}
}

func TestEventStreamEndsWhenTheServerShutsDown(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	srv := api.NewServer(st, &yassruntime.MockBackend{}, masterKey, "tok", dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	shutdown, stop := context.WithCancel(context.Background())
	defer stop()
	srv.EndStreamsOn(shutdown)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := bufio.NewReader(resp.Body)
	line, err := body.ReadString('\n')
	if err != nil || line != "event: ready\n" {
		t.Fatalf("stream did not open: %q %v", line, err)
	}

	stop()
	wait, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ts.Config.Shutdown(wait); err != nil {
		t.Fatalf("an open event stream must not hold up shutdown: %v", err)
	}
	if _, err := io.ReadAll(body); err != nil {
		t.Fatalf("the stream must end cleanly: %v", err)
	}
}

func TestEventStreamStaysOpenWithoutAShutdownSignal(t *testing.T) {
	ts, _ := newBrowserTestServer(t, &yassruntime.MockBackend{})
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "event: ready\n" {
		t.Fatalf("stream did not open: %q %v", line, err)
	}
	cancel()
}
