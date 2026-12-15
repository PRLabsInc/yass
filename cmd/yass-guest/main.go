package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/version"
)

// guestDaemon runs inside every KVM/container sandbox to execute commands,
// manage long-running agent processes, and handle live interrupt/steer signals.
type guestDaemon struct {
	mu        sync.Mutex
	active    map[uint64]int
	nextID    uint64
	maxOutput int
	waitDelay time.Duration
	logger    *slog.Logger
}

const (
	defaultMaxOutputBytes = 16 << 20
	defaultWaitDelay      = 5 * time.Second
)

func newGuestDaemon(logger *slog.Logger) *guestDaemon {
	return &guestDaemon{
		active:    make(map[uint64]int),
		maxOutput: defaultMaxOutputBytes,
		waitDelay: defaultWaitDelay,
		logger:    logger,
	}
}

type headBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func (b *headBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - b.buf.Len()
	if room < 0 {
		room = 0
	}
	if len(p) > room {
		b.truncated = true
		b.buf.Write(p[:room])
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *headBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + truncationNotice(b.limit)
	}
	return b.buf.String()
}

func truncationNotice(limit int) string {
	return fmt.Sprintf("\n[yass: output cut off after the first %d bytes]\n", limit)
}

func signalGroup(pgid int, sig syscall.Signal) error {
	err := syscall.Kill(-pgid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (g *guestDaemon) activeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.active)
}

func main() {
	var (
		sockPath    = flag.String("socket", "/run/yass-guest.sock", "unix socket path for host <-> guest control")
		listenAddr  = flag.String("listen", "", "optional TCP listen address (e.g. 127.0.0.1:7744)")
		showVersion = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("yass-guest %s\n", version.Version)
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	g := newGuestDaemon(logger)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": version.Version})
	})
	mux.HandleFunc("POST /exec", g.handleExec)
	mux.HandleFunc("POST /interrupt", g.handleInterrupt)
	mux.HandleFunc("GET /ports", g.handlePorts)

	var ln net.Listener
	var err error
	if *listenAddr != "" {
		ln, err = net.Listen("tcp", *listenAddr)
	} else {
		_ = os.Remove(*sockPath)
		ln, err = net.Listen("unix", *sockPath)
	}
	if err != nil {
		logger.Error("listen failed", "err", err)
		os.Exit(1)
	}
	defer ln.Close()

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("serve error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func (g *guestDaemon) handleExec(w http.ResponseWriter, r *http.Request) {
	var req protocol.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", req.Command)
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	} else {
		cmd.Dir = "/workspace"
	}
	cmd.Env = os.Environ()
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	stdout := &headBuffer{limit: g.maxOutput}
	stderr := &headBuffer{limit: g.maxOutput}
	outR, outW, perr := os.Pipe()
	if perr != nil {
		http.Error(w, perr.Error(), http.StatusInternalServerError)
		return
	}
	errR, errW, perr := os.Pipe()
	if perr != nil {
		outR.Close()
		outW.Close()
		http.Error(w, perr.Error(), http.StatusInternalServerError)
		return
	}
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, syscall.SIGKILL) }
	drained := make(chan struct{}, 2)
	drain := func(r *os.File, into *headBuffer) {
		_, _ = io.Copy(into, r)
		r.Close()
		drained <- struct{}{}
	}
	go drain(outR, stdout)
	go drain(errR, stderr)

	start := time.Now()
	g.mu.Lock()
	err := cmd.Start()
	var id uint64
	if err == nil {
		g.nextID++
		id = g.nextID
		g.active[id] = cmd.Process.Pid
	}
	g.mu.Unlock()

	outW.Close()
	errW.Close()
	if err == nil {
		err = cmd.Wait()
		g.mu.Lock()
		delete(g.active, id)
		g.mu.Unlock()
	}
	grace := time.NewTimer(g.waitDelay)
	for left := 2; left > 0; {
		select {
		case <-drained:
			left--
		case <-grace.C:
			left = 0
		}
	}
	grace.Stop()

	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(err, &exitErr):
			exitCode = exitErr.ExitCode()
		default:
			exitCode = 1
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.ExecResponse{
		ExitCode:   exitCode,
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		DurationMS: time.Since(start).Milliseconds(),
	})
}

func (g *guestDaemon) handleInterrupt(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	for _, pgid := range g.active {
		_ = signalGroup(pgid, syscall.SIGINT)
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "interrupted"})
}

func (g *guestDaemon) handlePorts(w http.ResponseWriter, r *http.Request) {
	seen := make(map[int]struct{})
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			_, hexPort, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			port, err := strconv.ParseInt(hexPort, 16, 32)
			if err == nil && port > 0 && port <= 65535 {
				seen[int(port)] = struct{}{}
			}
		}
	}
	ports := make([]int, 0, len(seen))
	for p := range seen {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string][]int{"ports": ports})
}
