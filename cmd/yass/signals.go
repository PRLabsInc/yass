package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const cleanupTimeout = 30 * time.Second

func cleansUpOnSignal(command string) bool {
	switch command {
	case "run", "setup", "bench", "server":
		return true
	}
	return false
}

func signalContext(parent context.Context, onSignal func(os.Signal), sigs ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			signal.Stop(ch)
			if onSignal != nil {
				onSignal(sig)
			}
			cancel()
		case <-done:
			signal.Stop(ch)
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() { close(done) })
		cancel()
	}
}

func commandContext(parent context.Context, command string, onSignal func(os.Signal)) (context.Context, context.CancelFunc) {
	if !cleansUpOnSignal(command) {
		return parent, func() {}
	}
	return signalContext(parent, onSignal, os.Interrupt, syscall.SIGTERM)
}

func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

type sandboxDeleter interface {
	DeleteSandbox(ctx context.Context, idOrName string) (string, error)
}

func deleteSandboxForCleanup(ctx context.Context, d sandboxDeleter, id string) error {
	cctx, cancel := cleanupContext(ctx)
	defer cancel()
	_, err := d.DeleteSandbox(cctx, id)
	return err
}
