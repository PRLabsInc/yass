package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func newTestDaemon() *guestDaemon {
	return newGuestDaemon(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func postExec(t *testing.T, g *guestDaemon, req protocol.ExecRequest) protocol.ExecResponse {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	g.handleExec(rec, httptest.NewRequest(http.MethodPost, "/exec", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d, body %s", rec.Code, rec.Body.String())
	}
	var res protocol.ExecResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode exec response: %v", err)
	}
	return res
}

func postInterrupt(g *guestDaemon) {
	g.handleInterrupt(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/interrupt", nil))
}

func makeFIFO(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ready")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	return path
}

func waitReady(t *testing.T, fifo string) {
	t.Helper()
	b, err := os.ReadFile(fifo)
	if err != nil {
		t.Fatalf("read fifo: %v", err)
	}
	if strings.TrimSpace(string(b)) != "ready" {
		t.Fatalf("fifo said %q, want ready", b)
	}
}

func TestExecReturnsOutputAndExitCode(t *testing.T) {
	g := newTestDaemon()
	res := postExec(t, g, protocol.ExecRequest{
		Command:        `printf out; printf err >&2; exit 3`,
		WorkDir:        t.TempDir(),
		Env:            map[string]string{"YASS_T": "1"},
		TimeoutSeconds: 30,
	})
	if res.ExitCode != 3 || res.Stdout != "out" || res.Stderr != "err" {
		t.Fatalf("got exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	if n := g.activeCount(); n != 0 {
		t.Fatalf("active after exec = %d, want 0", n)
	}
}

func TestExecAndInterruptDoNotRace(t *testing.T) {
	g := newTestDaemon()
	dir := t.TempDir()
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					postInterrupt(g)
				}
			}
		}()
	}
	for i := 0; i < 20; i++ {
		postExec(t, g, protocol.ExecRequest{Command: "true", WorkDir: dir, TimeoutSeconds: 30})
	}
	close(done)
	wg.Wait()
	if n := g.activeCount(); n != 0 {
		t.Fatalf("active after execs = %d, want 0", n)
	}
}

func TestInterruptSignalsWholeProcessGroup(t *testing.T) {
	g := newTestDaemon()
	g.waitDelay = 5 * time.Minute
	fifo := makeFIFO(t)
	resCh := make(chan protocol.ExecResponse, 1)
	go func() {
		resCh <- postExec(t, g, protocol.ExecRequest{
			Command:        `sh -c 'echo ready > "$FIFO"; exec sleep 120'; echo survived`,
			WorkDir:        t.TempDir(),
			Env:            map[string]string{"FIFO": fifo},
			TimeoutSeconds: 120,
		})
	}()
	waitReady(t, fifo)
	postInterrupt(g)
	res := <-resCh
	if res.ExitCode == 0 {
		t.Fatalf("exit code = 0 after interrupt, stdout %q", res.Stdout)
	}
	if strings.Contains(res.Stdout, "survived") {
		t.Fatalf("shell carried on after interrupt: %q", res.Stdout)
	}
	if res.DurationMS >= 100_000 {
		t.Fatalf("interrupt did not reach the child: ran %d ms", res.DurationMS)
	}
}

func TestInterruptReachesEveryRunningExec(t *testing.T) {
	g := newTestDaemon()
	g.waitDelay = 5 * time.Minute
	const n = 3
	resCh := make(chan protocol.ExecResponse, n)
	fifos := make([]string, n)
	for i := range fifos {
		fifos[i] = makeFIFO(t)
		go func(fifo string) {
			resCh <- postExec(t, g, protocol.ExecRequest{
				Command:        `sh -c 'echo ready > "$FIFO"; exec sleep 120'; echo survived`,
				WorkDir:        t.TempDir(),
				Env:            map[string]string{"FIFO": fifo},
				TimeoutSeconds: 120,
			})
		}(fifos[i])
	}
	for _, f := range fifos {
		waitReady(t, f)
	}
	if got := g.activeCount(); got != n {
		t.Fatalf("active = %d, want %d", got, n)
	}
	postInterrupt(g)
	for i := 0; i < n; i++ {
		res := <-resCh
		if res.ExitCode == 0 || strings.Contains(res.Stdout, "survived") {
			t.Fatalf("exec %d survived interrupt: exit=%d stdout=%q", i, res.ExitCode, res.Stdout)
		}
		if res.DurationMS >= 100_000 {
			t.Fatalf("interrupt did not reach the child of exec %d: ran %d ms", i, res.DurationMS)
		}
	}
	if got := g.activeCount(); got != 0 {
		t.Fatalf("active after interrupt = %d, want 0", got)
	}
}

func TestTimeoutKillsChildrenHoldingThePipes(t *testing.T) {
	g := newTestDaemon()
	g.waitDelay = 5 * time.Minute
	res := postExec(t, g, protocol.ExecRequest{
		Command:        `sleep 120 & sleep 120`,
		WorkDir:        t.TempDir(),
		TimeoutSeconds: 1,
	})
	if res.ExitCode == 0 {
		t.Fatalf("exit code = 0 after timeout")
	}
	if res.DurationMS >= 60_000 {
		t.Fatalf("timeout did not kill the process group: ran %d ms", res.DurationMS)
	}
}

func TestExecCapsOutputAndKeepsHead(t *testing.T) {
	g := newTestDaemon()
	g.maxOutput = 1024
	res := postExec(t, g, protocol.ExecRequest{
		Command:        `printf HEAD; head -c 100000 /dev/zero | tr '\0' x; printf HEAD >&2; head -c 100000 /dev/zero | tr '\0' y >&2`,
		WorkDir:        t.TempDir(),
		TimeoutSeconds: 30,
	})
	if res.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0 (a full buffer must not break the command)", res.ExitCode)
	}
	for name, s := range map[string]string{"stdout": res.Stdout, "stderr": res.Stderr} {
		if !strings.HasPrefix(s, "HEAD") {
			t.Errorf("%s lost its head: %q", name, s[:8])
		}
		if !strings.HasSuffix(s, truncationNotice(1024)) {
			t.Errorf("%s has no truncation notice", name)
		}
		if want := 1024 + len(truncationNotice(1024)); len(s) != want {
			t.Errorf("%s length = %d, want %d", name, len(s), want)
		}
	}
}

func TestHeadBuffer(t *testing.T) {
	cases := []struct {
		name      string
		limit     int
		writes    []string
		want      string
		truncated bool
	}{
		{"under limit", 10, []string{"abc", "def"}, "abcdef", false},
		{"exactly limit", 6, []string{"abc", "def"}, "abcdef", false},
		{"split write", 4, []string{"abc", "def"}, "abcd", true},
		{"after full", 3, []string{"abc", "def", "ghi"}, "abc", true},
		{"zero limit", 0, []string{"abc"}, "", true},
		{"empty write", 3, []string{""}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &headBuffer{limit: tc.limit}
			for _, w := range tc.writes {
				n, err := b.Write([]byte(w))
				if n != len(w) || err != nil {
					t.Fatalf("Write(%q) = %d, %v; want %d, nil", w, n, err, len(w))
				}
			}
			want := tc.want
			if tc.truncated {
				want += truncationNotice(tc.limit)
			}
			if got := b.String(); got != want {
				t.Fatalf("String() = %q, want %q", got, want)
			}
		})
	}
}

func TestDefaultOutputCapIs16MiB(t *testing.T) {
	if got := newTestDaemon().maxOutput; got != 16<<20 {
		t.Fatalf("default cap = %d, want %d", got, 16<<20)
	}
}

func TestExecReturnsWhenABackgroundChildKeepsThePipesOpen(t *testing.T) {
	g := newTestDaemon()
	g.waitDelay = 50 * time.Millisecond
	res := postExec(t, g, protocol.ExecRequest{
		Command:        `sleep 60 & echo $!; exit 4`,
		WorkDir:        t.TempDir(),
		TimeoutSeconds: 60,
	})
	pid, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		t.Fatalf("stdout = %q, want the background pid", res.Stdout)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if res.ExitCode != 4 {
		t.Fatalf("exit code = %d, want the shell's own 4", res.ExitCode)
	}
	if res.DurationMS >= 30_000 {
		t.Fatalf("exec waited for the background child: %d ms", res.DurationMS)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("background child was killed: %v", err)
	}
}
