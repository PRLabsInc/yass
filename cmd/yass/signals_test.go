//go:build !windows

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

const signalHelperEnv = "YASS_TEST_SIGNAL_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(signalHelperEnv) == "1" {
		ctx, stop := signalContext(context.Background(), func(sig os.Signal) {
			fmt.Println("signal " + sig.String())
		}, syscall.SIGTERM)
		defer stop()
		fmt.Println("ready")
		<-ctx.Done()
		fmt.Println("cancelled")
		select {}
	}
	os.Exit(m.Run())
}

func TestCleansUpOnSignal(t *testing.T) {
	cases := map[string]bool{
		"run":     true,
		"setup":   true,
		"bench":   true,
		"mcp":     false,
		"ssh":     false,
		"shell":   false,
		"secrets": false,
		"status":  false,
		"":        false,
	}
	for cmd, want := range cases {
		if got := cleansUpOnSignal(cmd); got != want {
			t.Errorf("cleansUpOnSignal(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestCommandContextLeavesOtherCommandsAlone(t *testing.T) {
	parent := context.Background()
	ctx, stop := commandContext(parent, "mcp", nil)
	defer stop()
	if ctx != parent {
		t.Fatalf("commandContext wrapped the context of a command with no cleanup")
	}
	ctx, stop2 := commandContext(parent, "run", nil)
	if ctx == parent {
		t.Fatalf("commandContext did not wrap the context of run")
	}
	stop2()
	<-ctx.Done()
}

func TestSignalContextCancelsOnSignal(t *testing.T) {
	got := make(chan os.Signal, 1)
	ctx, stop := signalContext(context.Background(), func(sig os.Signal) { got <- sig }, syscall.SIGUSR1)
	defer stop()
	if err := ctx.Err(); err != nil {
		t.Fatalf("context cancelled before any signal: %v", err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	if sig := <-got; sig != syscall.SIGUSR1 {
		t.Fatalf("onSignal got %v, want SIGUSR1", sig)
	}
}

func TestSignalContextStopIsSafeToRepeat(t *testing.T) {
	called := false
	ctx, stop := signalContext(context.Background(), func(os.Signal) { called = true }, syscall.SIGUSR2)
	stop()
	stop()
	<-ctx.Done()
	if called {
		t.Fatalf("onSignal ran without a signal")
	}
}

func TestSecondSignalQuitsTheProcess(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), signalHelperEnv+"=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	sc := bufio.NewScanner(out)
	expect := func(want string) {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("helper output ended before %q: %v", want, sc.Err())
		}
		if sc.Text() != want {
			t.Fatalf("helper said %q, want %q", sc.Text(), want)
		}
	}
	expect("ready")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	expect("signal terminated")
	expect("cancelled")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("helper exit = %v, want death by signal", err)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("helper exit = %v, want killed by SIGTERM", err)
	}
}

type recordingDeleter struct {
	id          string
	ctxErr      error
	hasDeadline bool
	err         error
}

func (r *recordingDeleter) DeleteSandbox(ctx context.Context, idOrName string) (string, error) {
	r.id = idOrName
	r.ctxErr = ctx.Err()
	_, r.hasDeadline = ctx.Deadline()
	return idOrName, r.err
}

func TestDeleteSandboxForCleanupRunsAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := &recordingDeleter{}
	if err := deleteSandboxForCleanup(ctx, d, "sb-1"); err != nil {
		t.Fatalf("cleanup returned %v", err)
	}
	if d.id != "sb-1" {
		t.Fatalf("deleted %q, want sb-1", d.id)
	}
	if d.ctxErr != nil {
		t.Fatalf("cleanup ran with a dead context: %v", d.ctxErr)
	}
	if !d.hasDeadline {
		t.Fatalf("cleanup context has no deadline")
	}
}

func TestDeleteSandboxForCleanupReturnsTheError(t *testing.T) {
	want := errors.New("gone")
	d := &recordingDeleter{err: want}
	if err := deleteSandboxForCleanup(context.Background(), d, "sb-2"); !errors.Is(err, want) {
		t.Fatalf("cleanup error = %v, want %v", err, want)
	}
}
