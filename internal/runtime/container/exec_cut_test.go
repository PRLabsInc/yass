package container_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime/container"
)

func fakeRuntimeCLI(t *testing.T) *container.Backend {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	path := filepath.Join(t.TempDir(), "fake-cli")
	script := "#!/bin/sh\ncase \"$*\" in\n*slow*) exec sleep 30 ;;\n*signaled*) kill -KILL $$ ;;\n*fails*) echo out; echo err >&2; exit 7 ;;\nesac\necho done\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}
	return container.NewWithOptions(path, false)
}

func TestExecReportsTimeoutAs124(t *testing.T) {
	b := fakeRuntimeCLI(t)
	res, err := b.Exec(context.Background(), "yx_1", protocol.ExecRequest{Command: "slow", TimeoutSeconds: 1})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if res.ExitCode != 124 || !strings.Contains(res.Stderr, "command timed out") {
		t.Fatalf("timed out command must report exit 124, got %d %q", res.ExitCode, res.Stderr)
	}
}

func TestExecCutByCallerIsAnErrorNotAnExitCode(t *testing.T) {
	b := fakeRuntimeCLI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	res, err := b.Exec(ctx, "yx_1", protocol.ExecRequest{Command: "slow", TimeoutSeconds: 30})
	if err == nil || res != nil {
		t.Fatalf("a cut exec must return an error and no result, got %+v, %v", res, err)
	}
	if !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("error must say the exec was cut off, got %v", err)
	}
}

func TestExecWithSignaledClientIsAnError(t *testing.T) {
	b := fakeRuntimeCLI(t)
	res, err := b.Exec(context.Background(), "yx_1", protocol.ExecRequest{Command: "signaled", TimeoutSeconds: 30})
	if err == nil || res != nil {
		t.Fatalf("a signaled runtime client must return an error and no result, got %+v, %v", res, err)
	}
}

func TestExecKeepsRealExitCodes(t *testing.T) {
	b := fakeRuntimeCLI(t)
	res, err := b.Exec(context.Background(), "yx_1", protocol.ExecRequest{Command: "fails", TimeoutSeconds: 30})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if res.ExitCode != 7 || res.Stdout != "out\n" || res.Stderr != "err\n" {
		t.Fatalf("unexpected result %+v", res)
	}
	res, err = b.Exec(context.Background(), "yx_1", protocol.ExecRequest{Command: "fine", TimeoutSeconds: 30})
	if err != nil || res.ExitCode != 0 || res.Stdout != "done\n" {
		t.Fatalf("unexpected result %+v, %v", res, err)
	}
}
