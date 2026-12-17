package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/playbackexport"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

const (
	exportSecret  = "hunter2-payments-key"
	exportToken   = "yass_sbx_0123456789abcdef0123456789abcdef"
	exportPayload = `</script><img src=x onerror=alert(1)>`
)

func newExportEnv(t *testing.T) (*playbackEnv, string) {
	t.Helper()
	gitPath, gitErr := exec.LookPath("git")
	shPath, shErr := exec.LookPath("sh")
	if gitErr != nil || shErr != nil {
		t.Skip("needs git and sh on this machine")
	}
	root := t.TempDir()
	work := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	for _, dir := range []string{work, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	var mu sync.Mutex
	mb := &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		cmd := exec.CommandContext(ctx, shPath, "-c", req.Command)
		cmd.Dir = work
		cmd.Env = []string{"PATH=" + filepath.Dir(gitPath) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home, "LC_ALL=C"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				return nil, err
			}
			code = exitErr.ExitCode()
		}
		return &protocol.ExecResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}, nil
	}}
	env := newPlaybackEnv(t, mb)
	env.srv.SetPlaybackPaths(filepath.Join(root, "state", "playback.git"), work)
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return nil, func() {} })
	return env, work
}

func (e *playbackEnv) export(t *testing.T, name, query string) (protocol.PlaybackExport, string) {
	t.Helper()
	var out protocol.PlaybackExport
	status, body := e.get(t, "/v1/sandboxes/"+name+"/playback/export"+query, &out)
	if status != http.StatusOK {
		t.Fatalf("export %s%s: status %d: %s", name, query, status, body)
	}
	return out, body
}

func TestPlaybackExportHoldsTheWholeRunAndRedactsKnownSecrets(t *testing.T) {
	env, _ := newExportEnv(t)
	env.create(t, "checkout")
	resp := doAuthed(t, "POST", env.ts.URL+"/v1/secrets", protocol.AddSecretRequest{Name: "PAYMENTS_KEY", Value: exportSecret, AllowedHosts: []string{"api.payments.test"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("add secret: status %d", resp.StatusCode)
	}

	const modelKey = "sk-test-model-key-0123456789abcdef"
	account := doAuthed(t, "POST", env.ts.URL+"/v1/accounts", protocol.AddAIAccountRequest{Provider: "anthropic", Label: "test", Secret: modelKey})
	account.Body.Close()
	if account.StatusCode != http.StatusCreated && account.StatusCode != http.StatusOK {
		t.Fatalf("add account: status %d", account.StatusCode)
	}

	commands := []string{
		`printf 'total = 0\n' > cart.py`,
		`printf 'key = "` + exportSecret + `"\n# ` + exportPayload + `\n' >> cart.py && echo "using ` + exportSecret + ` and ` + exportToken + `" && echo '` + exportPayload + `'`,
		`printf '\000\001\377compiled\n' > cart.pyc; echo "AssertionError: ` + exportSecret + ` ` + modelKey + `" >&2; exit 3`,
	}
	for _, command := range commands {
		if status, body := env.exec(t, "checkout", protocol.ExecRequest{Command: command}); status != http.StatusOK {
			t.Fatalf("exec %q: %d %s", command, status, body)
		}
	}

	out, raw := env.export(t, "checkout", "")
	if out.Format != protocol.PlaybackExportFormat || out.Version != protocol.PlaybackExportVersion || out.Notice != protocol.PlaybackExportNotice || out.YassVersion == "" || out.ExportedAt.IsZero() {
		t.Fatalf("envelope = %+v", out)
	}
	if strings.Contains(raw, exportSecret) || strings.Contains(raw, exportToken) || strings.Contains(raw, modelKey) {
		t.Fatalf("a secret the server knows survived the export:\n%s", raw)
	}
	if out.Redacted != 11 {
		t.Fatalf("redacted = %d, want 11: five in commands, two in stdout, two in stderr, one each in the diff and the file\n%s", out.Redacted, raw)
	}
	if len(out.Playback.Steps) != 3 || out.Playback.NextFrom != 0 || out.Playback.Summary.FailedSteps != 1 {
		t.Fatalf("steps = %+v", out.Playback.Summary)
	}
	second, third := out.Playback.Steps[1], out.Playback.Steps[2]
	if !strings.Contains(second.Command, "[redacted: PAYMENTS_KEY]") || !strings.Contains(second.Stdout, "using [redacted: PAYMENTS_KEY] and [redacted: sandbox token]") || !strings.Contains(second.Stdout, exportPayload) {
		t.Fatalf("step 2 = %+v", second)
	}
	if third.Status != protocol.PlaybackStatusFailed || third.ExitCode != 3 || third.Stderr != "AssertionError: [redacted: PAYMENTS_KEY] [redacted: anthropic key]\n" {
		t.Fatalf("step 3 = %+v", third)
	}
	if len(out.Diffs) != 3 || out.Diffs[0].Step != 1 || out.Diffs[1].Step != 2 || out.Diffs[2].Step != 3 || strings.Contains(out.Diffs[2].Diff, "compiled") || out.Diffs[1].Checkpoint != second.Checkpoints[0].ID {
		t.Fatalf("diffs = %+v", out.Diffs)
	}
	if !strings.Contains(out.Diffs[1].Diff, `+key = "[redacted: PAYMENTS_KEY]"`) || !strings.Contains(out.Diffs[1].Diff, "+# "+exportPayload) {
		t.Fatalf("diff of step 2 = %q", out.Diffs[1].Diff)
	}
	if len(out.Blames) != 1 || out.Blames[0].Path != "cart.py" || len(out.Blames[0].Lines) != 3 {
		t.Fatalf("blames = %+v", out.Blames)
	}
	lines := out.Blames[0].Lines
	if lines[0].Step != 1 || lines[0].Text != "total = 0" || lines[1].Step != 2 || lines[1].Text != `key = "[redacted: PAYMENTS_KEY]"` {
		t.Fatalf("blame lines = %+v", lines)
	}
	if len(out.LeftOut) != 1 || out.LeftOut[0] != "contents of 1 file that is not text were left out" {
		t.Fatalf("left out = %v", out.LeftOut)
	}

	var page bytes.Buffer
	if err := playbackexport.HTML(&page, &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := page.String()
	if strings.Contains(html, "<img") || strings.Count(html, "<script") != 1 || strings.Count(html, "</script>") != 1 || strings.Contains(html, exportSecret) {
		t.Fatalf("recorded content reached the page as markup, or a secret survived")
	}
	if !strings.Contains(html, "&lt;/script&gt;&lt;img src=x onerror=alert(1)&gt;") || !strings.Contains(html, `href="#step-3">Jump to the first failure: step 3</a>`) {
		t.Fatalf("page misses the escaped payload or the jump to the failing step")
	}

	bare, rawBare := env.export(t, "checkout", "?content=false")
	if strings.Contains(rawBare, exportSecret) || bare.Playback.Steps[2].Stderr != "" || bare.Playback.Steps[1].Stdout != "" || len(bare.Diffs) != 0 || len(bare.Blames) != 0 {
		t.Fatalf("content=false must leave out output, diffs and files:\n%s", rawBare)
	}
	if len(bare.Playback.Steps) != 3 || len(bare.Playback.Steps[1].Checkpoints) != 1 || bare.Redacted != 5 || len(bare.LeftOut) != 1 || !strings.Contains(bare.LeftOut[0], "left out on request") {
		t.Fatalf("content=false export = redacted %d, left out %v", bare.Redacted, bare.LeftOut)
	}

	stop := doAuthed(t, "POST", env.ts.URL+"/v1/sandboxes/checkout/stop", nil)
	stop.Body.Close()
	if stop.StatusCode != http.StatusOK {
		t.Fatalf("stop: status %d", stop.StatusCode)
	}
	stopped, _ := env.export(t, "checkout", "")
	if len(stopped.Playback.Steps) != 3 || stopped.Playback.Steps[2].Stderr == "" || len(stopped.Diffs) != 0 || len(stopped.Blames) != 0 {
		t.Fatalf("a stopped sandbox must still export its steps and output: %+v", stopped.Playback.Summary)
	}
	if len(stopped.LeftOut) != 1 || !strings.Contains(stopped.LeftOut[0], "it was not running") {
		t.Fatalf("left out for a stopped sandbox = %v", stopped.LeftOut)
	}
}

func TestPlaybackExportValidationAndEmptyRun(t *testing.T) {
	env := newPlaybackEnv(t, &runtime.MockBackend{})
	env.create(t, "alpha")
	if status, _ := env.get(t, "/v1/sandboxes/alpha/playback/export?content=maybe", nil); status != http.StatusBadRequest {
		t.Fatalf("bad content flag: status %d", status)
	}
	if status, body := env.get(t, "/v1/sandboxes/missing/playback/export", nil); status != http.StatusNotFound || !strings.Contains(body, "sandbox not found") {
		t.Fatalf("missing sandbox: %d %s", status, body)
	}
	_, raw := env.export(t, "alpha", "")
	var shape map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &shape); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"diffs", "blames", "left_out"} {
		if !strings.HasPrefix(string(shape[key]), "[") {
			t.Fatalf("%s must always be a list, got %s", key, shape[key])
		}
	}
	if !strings.Contains(raw, `"steps":[]`) {
		t.Fatalf("an empty run must export an empty step list:\n%s", raw)
	}
}

func TestPlaybackExportStaysUnderItsSizeLimit(t *testing.T) {
	big := strings.Repeat("a", protocol.PlaybackMaxOutputBytes)
	mb := &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		if strings.HasPrefix(req.Command, "fill") {
			return &protocol.ExecResponse{Stdout: big, Stderr: big}, nil
		}
		return &protocol.ExecResponse{}, nil
	}}
	env := newPlaybackEnv(t, mb)
	env.create(t, "alpha")
	steps := protocol.PlaybackExportMaxBytes/(2*protocol.PlaybackMaxOutputBytes) + 6
	for i := 0; i < steps; i++ {
		if status, body := env.exec(t, "alpha", protocol.ExecRequest{Command: "fill"}); status != http.StatusOK {
			t.Fatalf("exec: %d %s", status, body)
		}
	}
	out, _ := env.export(t, "alpha", "")
	if len(out.Playback.Steps) != steps {
		t.Fatalf("got %d steps, want %d", len(out.Playback.Steps), steps)
	}
	total, firstCut := 0, 0
	for _, step := range out.Playback.Steps {
		total += len(step.Stdout) + len(step.Stderr)
		if step.Stdout == "" && firstCut == 0 {
			firstCut = step.Seq
			if !step.Truncated {
				t.Fatalf("step %d lost its output without being marked as cut", step.Seq)
			}
		}
		if firstCut > 0 && step.Stdout != "" {
			t.Fatalf("step %d has output after the cut at step %d", step.Seq, firstCut)
		}
	}
	if total > protocol.PlaybackExportMaxBytes || firstCut != steps-5 {
		t.Fatalf("output bytes = %d, first cut step = %d, want the cut at step %d", total, firstCut, steps-5)
	}
	if len(out.LeftOut) != 2 || out.LeftOut[0] != fmt.Sprintf("output of step %d and later was left out: an export holds at most 4 MB", firstCut) {
		t.Fatalf("left out = %v", out.LeftOut)
	}
}

const scanPassword = "x7Kq2Lm9" + "Zp4Vt8Wn" + "3Rb6Yc1D"

func scanKeyLines() []string {
	return []string{
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW",
		"QyNTUxOQAAACD7Kq2Lm9Zp4Vt8Wn3Rb6Yc1Df5Hj0Gs2AeUix7Kq2Lm9ZpAAAAJh4Vt8Wn",
		"3Rb6Yc1Df5Hj0Gs2AeUix7Kq2Lm9Zp4Vt8Wn3Rb6",
		"Yc1Df5Hj0G",
	}
}

func scanRun(t *testing.T, env *playbackEnv) {
	t.Helper()
	env.create(t, "leaky")
	key := "-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" + strings.Join(scanKeyLines(), "\n") + "\n-----END OPENSSH " + "PRIVATE KEY-----"
	for _, command := range []string{
		"printf 'DB_PASSWORD=" + scanPassword + "\\n' > .env",
		"echo connecting with " + scanPassword,
		"cat > id_key <<'KEY'\n" + key + "\nKEY",
		"cat id_key; cat .env >&2",
	} {
		if status, body := env.exec(t, "leaky", protocol.ExecRequest{Command: command}); status != http.StatusOK {
			t.Fatalf("exec %q: %d %s", command, status, body)
		}
	}
}

func TestPlaybackExportRedactsSecretsTheServerNeverStored(t *testing.T) {
	env, _ := newExportEnv(t)
	scanRun(t, env)

	out, raw := env.export(t, "leaky", "")
	if strings.Contains(raw, scanPassword) {
		t.Fatalf("the password survived somewhere in the export:\n%s", raw)
	}
	for _, line := range scanKeyLines() {
		if strings.Contains(raw, line) {
			t.Fatalf("a line of the private key survived in the export:\n%s", raw)
		}
	}
	steps := out.Playback.Steps
	if steps[0].Command != "printf 'DB_PASSWORD=[redacted: generic-api-key]\\n' > .env" {
		t.Fatalf("step 1 command = %q", steps[0].Command)
	}
	if steps[1].Command != "echo connecting with [redacted: generic-api-key]" || steps[1].Stdout != "connecting with [redacted: generic-api-key]\n" {
		t.Fatalf("a value found in one place must be replaced where it appears bare: %q / %q", steps[1].Command, steps[1].Stdout)
	}
	if !strings.Contains(steps[2].Command, "[redacted: private-key]") || steps[3].Stdout != "[redacted: private-key]\n" || steps[3].Stderr != "DB_PASSWORD=[redacted: generic-api-key]\n" {
		t.Fatalf("steps 3 and 4 = %q / %q / %q", steps[2].Command, steps[3].Stdout, steps[3].Stderr)
	}
	if len(out.Diffs) != 2 || !strings.Contains(out.Diffs[0].Diff, "+DB_PASSWORD=[redacted: generic-api-key]") || !strings.Contains(out.Diffs[1].Diff, "[redacted: private-key]") {
		t.Fatalf("diffs = %+v", out.Diffs)
	}
	if len(out.Blames) != 2 || out.Blames[0].Path != ".env" || out.Blames[0].Lines[0].Text != "DB_PASSWORD=[redacted: generic-api-key]" || out.Blames[1].Path != "id_key" || len(out.Blames[1].Lines) != 6 {
		t.Fatalf("files = %+v", out.Blames)
	}
	for i, line := range out.Blames[1].Lines {
		if line.Text != "[redacted: private-key]" {
			t.Fatalf("key line %d in the file view = %q", i+1, line.Text)
		}
	}
	if out.Redacted != 15 || len(out.LeftOut) != 0 {
		t.Fatalf("redacted = %d, left out = %v", out.Redacted, out.LeftOut)
	}

	bare, rawBare := env.export(t, "leaky", "?content=false")
	if strings.Contains(rawBare, scanPassword) || strings.Contains(rawBare, scanKeyLines()[0]) || bare.Redacted != 3 {
		t.Fatalf("commands must be scanned when content is left out: redacted %d\n%s", bare.Redacted, rawBare)
	}
}

func TestPlaybackExportLeavesOutWhatItCouldNotScan(t *testing.T) {
	env, _ := newExportEnv(t)
	scanRun(t, env)
	env.srv.SetPlaybackScanTime(-1)

	out, raw := env.export(t, "leaky", "")
	if strings.Contains(raw, scanPassword) || strings.Contains(raw, scanKeyLines()[0]) {
		t.Fatalf("unscanned content reached the export:\n%s", raw)
	}
	for i, step := range out.Playback.Steps {
		hadOutput := i == 1 || i == 3
		if step.Command != "[left out: could not be checked for secrets in time]" || step.Stdout != "" || step.Stderr != "" || step.Truncated != hadOutput {
			t.Fatalf("step %d = %+v", step.Seq, step)
		}
	}
	if len(out.Blames) != 0 || len(out.Diffs) != 2 || out.Diffs[0].Diff != "" || !out.Diffs[0].Truncated {
		t.Fatalf("diffs and files = %+v / %+v", out.Diffs, out.Blames)
	}
	if len(out.LeftOut) != 1 || out.LeftOut[0] != "11 pieces of the record were left out because they could not be checked for secrets in time" {
		t.Fatalf("left out = %v", out.LeftOut)
	}
}

func TestPlaybackExportsCanRunAtTheSameTime(t *testing.T) {
	env, _ := newExportEnv(t)
	scanRun(t, env)
	var wg sync.WaitGroup
	counts := make([]int, 4)
	for i := range counts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := doAuthed(t, "GET", env.ts.URL+"/v1/sandboxes/leaky/playback/export", nil)
			defer resp.Body.Close()
			var out protocol.PlaybackExport
			if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&out) == nil {
				counts[i] = out.Redacted
			}
		}()
	}
	wg.Wait()
	for i, n := range counts {
		if n != 15 {
			t.Fatalf("export %d redacted %d values, want 15", i, n)
		}
	}
}

func TestPlaybackDiffIsScannedFileByFile(t *testing.T) {
	env, work := newExportEnv(t)
	env.create(t, "sums")
	sum := "example.test/mod v1.0.0 h1:" + "Xl7Ap9dKaEs5kLoOQeQmPWevfnk/DM5qcLcYlA8ys6Y=\n"
	if err := os.WriteFile(filepath.Join(work, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if status, body := env.exec(t, "sums", protocol.ExecRequest{Command: "printf '" + sum + "' > go.sum && printf 'API_TOKEN=" + scanPassword + "\\n' > config.env"}); status != http.StatusOK {
		t.Fatalf("exec: %d %s", status, body)
	}
	out, raw := env.export(t, "sums", "?")
	if strings.Contains(raw, scanPassword) {
		t.Fatalf("the token survived:\n%s", raw)
	}
	if len(out.Diffs) != 1 || !strings.Contains(out.Diffs[0].Diff, "+"+strings.TrimSpace(sum)) || !strings.Contains(out.Diffs[0].Diff, "+API_TOKEN=[redacted: generic-api-key]") {
		t.Fatalf("a checksum in go.sum must stay readable while the token next to it is redacted:\n%s", out.Diffs[0].Diff)
	}
}

func TestPlaybackExportScanLimitDoesNotCountSandboxReads(t *testing.T) {
	gitPath, gitErr := exec.LookPath("git")
	shPath, shErr := exec.LookPath("sh")
	if gitErr != nil || shErr != nil {
		t.Skip("needs git and sh on this machine")
	}
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	var mu sync.Mutex
	var slow atomic.Bool
	var reads atomic.Int32
	mb := &runtime.MockBackend{ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		if slow.Load() {
			reads.Add(1)
			time.Sleep(300 * time.Millisecond)
		}
		cmd := exec.CommandContext(ctx, shPath, "-c", req.Command)
		cmd.Dir = work
		cmd.Env = []string{"PATH=" + filepath.Dir(gitPath) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + root, "LC_ALL=C"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				return nil, err
			}
			code = exitErr.ExitCode()
		}
		return &protocol.ExecResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}, nil
	}}
	env := newPlaybackEnv(t, mb)
	env.srv.SetPlaybackPaths(filepath.Join(root, "state", "playback.git"), work)
	env.srv.SetPlaybackTicker(func() (<-chan time.Time, func()) { return nil, func() {} })
	scanRun(t, env)
	env.srv.SetPlaybackScanTime(time.Second)
	slow.Store(true)

	out, raw := env.export(t, "leaky", "")
	if n := reads.Load(); n < 4 {
		t.Fatalf("the export made %d sandbox reads, so the reads did not outlast the scan limit", n)
	}
	if len(out.LeftOut) != 0 || len(out.Diffs) != 2 || len(out.Blames) != 2 || out.Redacted != 15 || strings.Contains(raw, scanPassword) {
		t.Fatalf("slow sandbox reads must not use up the scan limit: left out %v, %d diffs, %d files, redacted %d", out.LeftOut, len(out.Diffs), len(out.Blames), out.Redacted)
	}
}
