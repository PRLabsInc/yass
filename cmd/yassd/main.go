package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/PRLabsInc/yass/internal/aiproxy"
	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/fswatch"
	"github.com/PRLabsInc/yass/internal/hostinfo"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/runtime/container"
	"github.com/PRLabsInc/yass/internal/runtime/kvm"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run", "stage", "scanned", "ack", "invalidate", "ping", "stop":
			os.Exit(fswatch.Main(os.Args[1:]))
		}
	}
	var (
		listenAddr  = flag.String("listen", "127.0.0.1:7742", "address for yassd HTTP/SSE API")
		proxyAddr   = flag.String("proxy-listen", "auto", "address for off-box AI proxy (auto binds loopback + bridge gateways on :7743)")
		dataDir     = flag.String("data-dir", "/var/lib/yass", "directory for SQLite state and sandbox data")
		tokenFile   = flag.String("token-file", "/etc/yass/token", "path to bearer auth token file")
		keyFile     = flag.String("master-key", "/etc/yass/master.key", "path to AES-256 master key")
		playback    = flag.Bool("playback", true, "record each sandbox's commands and file states for yass playback (--playback=false turns it off)")
		showVersion = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("yassd %s\n", version.Version)
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		logger.Error("failed to create data dir", "dir", *dataDir, "err", err)
		os.Exit(1)
	}

	token, err := loadOrCreateToken(*tokenFile)
	if err != nil {
		logger.Error("failed to load or create token", "path", *tokenFile, "err", err)
		os.Exit(1)
	}

	masterKey, err := store.LoadOrCreateMasterKey(*keyFile)
	if err != nil {
		logger.Error("failed to load or create master key", "path", *keyFile, "err", err)
		os.Exit(1)
	}

	dbPath := filepath.Join(*dataDir, "yass.db")
	st, err := store.Open(dbPath)
	if err != nil {
		logger.Error("failed to open sqlite store", "path", dbPath, "err", err)
		os.Exit(1)
	}
	defer st.Close()
	if err := st.SetMasterKey(masterKey); err != nil {
		logger.Error("failed to set the store's master key", "err", err)
		os.Exit(1)
	}

	var backend runtime.Backend
	if kvm.Available() {
		if kb, kerr := kvm.New(kvm.Config{DataDir: filepath.Join(*dataDir, "kvm")}); kerr == nil {
			if nerr := kb.EnsureHostNetwork(context.Background()); nerr != nil {
				logger.Warn("kvm host network setup failed", "err", nerr)
			}
			backend = kb
		}
	}
	if backend == nil {
		cb, cerr := container.New()
		if cerr != nil {
			logger.Error("failed to initialize sandbox runtime backend", "err", cerr)
			os.Exit(1)
		}
		if serr := cb.EnsureHostSetup(context.Background(), *dataDir); serr != nil {
			logger.Warn("sandbox host setup failed: sandbox networks or the gVisor wrapper may be missing", "err", serr)
		}
		backend = cb
	}

	// Reconcile SQLite sandbox states against actual runtime state (e.g. after host reboot).
	if sbs, err := st.ListSandboxes(context.Background()); err == nil {
		reconciled := 0
		for _, sb := range sbs {
			if sb.Status == "running" && !backend.IsRunning(context.Background(), sb.ID) {
				_ = st.UpdateSandboxStatus(context.Background(), sb.ID, "stopped")
				reconciled++
			}
		}
		if reconciled > 0 {
			logger.Info("reconciled sandbox states after restart", "marked_stopped", reconciled)
		}
	}

	caps := hostinfo.Detect(*dataDir)
	logger.Info("starting yassd",
		"version", version.Version,
		"listen", *listenAddr,
		"proxy_listen", *proxyAddr,
		"arch", caps.Arch,
		"cpus", caps.CPUs,
		"ram_mb", caps.MemoryTotalMB,
		"kvm", caps.HasKVM,
		"active_backend", backend.Name(),
	)

	apiSrv := api.NewServer(st, backend, masterKey, token, *dataDir, logger)
	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	px := aiproxy.New(st, masterKey, logger)
	proxyAddrs := resolveProxyAddrs(*proxyAddr)
	proxyServers := make([]*http.Server, 0, len(proxyAddrs))
	for _, addr := range proxyAddrs {
		ps := &http.Server{
			Addr:              addr,
			Handler:           px,
			ReadHeaderTimeout: 15 * time.Second,
		}
		proxyServers = append(proxyServers, ps)
	}
	logger.Info("ai proxy binding", "addrs", proxyAddrs)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	apiSrv.EndStreamsOn(ctx)
	apiSrv.ConfigurePlayback(ctx, *playback)
	go apiSrv.StartIdleReaper(ctx, 30*time.Second)
	go apiSrv.StartPool(ctx, 30*time.Second)

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "err", err)
			stop()
		}
	}()
	for _, ps := range proxyServers {
		ps := ps
		ln, err := listenProxy(ctx, ps.Addr)
		if err != nil {
			logger.Error("ai proxy listen error", "addr", ps.Addr, "err", err)
			continue
		}
		go func() {
			if err := ps.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("ai proxy server error", "addr", ps.Addr, "err", err)
			}
		}()
	}

	<-ctx.Done()
	logger.Info("shutting down yassd")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	for _, ps := range proxyServers {
		_ = ps.Shutdown(shutdownCtx)
	}
}

func resolveProxyAddrs(flagVal string) []string {
	if flagVal != "" && flagVal != "auto" {
		return []string{flagVal}
	}
	seen := map[string]bool{"127.0.0.1:7743": true}
	addrs := []string{"127.0.0.1:7743"}
	for _, gw := range container.ProxyGateways() {
		hp := net.JoinHostPort(gw, "7743")
		seen[hp] = true
		addrs = append(addrs, hp)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return addrs
	}
	for _, iface := range ifaces {
		if !isBridgeInterface(iface.Name) {
			continue
		}
		ifAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range ifAddrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || (!v4.IsPrivate() && !v4.IsLoopback()) {
				continue
			}
			hp := net.JoinHostPort(v4.String(), "7743")
			if !seen[hp] {
				seen[hp] = true
				addrs = append(addrs, hp)
			}
		}
	}
	return addrs
}

func listenProxy(ctx context.Context, addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: freebind}
	return lc.Listen(ctx, "tcp", addr)
}

func isBridgeInterface(name string) bool {
	return name == "docker0" ||
		name == "nerdctl0" ||
		name == "cni0" ||
		name == "yassbr0" ||
		name == "yassbr-deny" ||
		name == "yassbr-net" ||
		name == "yassbr-iso" ||
		strings.HasPrefix(name, "br-")
}

func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if tok != "" {
			return tok, nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := "yass_" + hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}
