//go:build darwin

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/appupdate"
	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/tunnel"
)

type serverInfo struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	User     string `json:"user"`
	Port     int    `json:"port"`
	Provider string `json:"provider,omitempty"`
	Active   bool   `json:"active"`
}

type run struct {
	ID         string    `json:"id"`
	Server     string    `json:"server"`
	Agent      string    `json:"agent"`
	Prompt     string    `json:"prompt"`
	Sandbox    string    `json:"sandbox,omitempty"`
	SandboxID  string    `json:"sandbox_id,omitempty"`
	Status     string    `json:"status"`
	ExitCode   int       `json:"exit_code"`
	Stdout     string    `json:"stdout,omitempty"`
	Stderr     string    `json:"stderr,omitempty"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	ElapsedSec float64   `json:"elapsed_sec"`
}

type bridge struct {
	cfgPath string
	token   string

	mu       sync.Mutex
	clients  map[string]*tunnel.Client
	forwards map[int]context.CancelFunc
	runs     []*run
	subs     map[chan struct{}]string
	app      *appState
}

func (b *bridge) loadConfig() (*config.Config, error) {
	if b.cfgPath == "" {
		return config.Load()
	}
	raw, err := os.ReadFile(b.cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		return &config.Config{Servers: map[string]config.ServerConfig{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg config.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", b.cfgPath, err)
	}
	if cfg.Servers == nil {
		cfg.Servers = map[string]config.ServerConfig{}
	}
	return &cfg, nil
}

func (b *bridge) client(name string) (*tunnel.Client, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.clients[name]; ok {
		return c, nil
	}
	cfg, err := b.loadConfig()
	if err != nil {
		return nil, err
	}
	srv, ok := cfg.Servers[name]
	if !ok {
		return nil, fmt.Errorf("server %q is not in the yass config", name)
	}
	c, err := tunnel.Connect(srv)
	if err != nil {
		return nil, err
	}
	b.clients[name] = c
	return c, nil
}

func (b *bridge) drop(name string, c *tunnel.Client) {
	b.mu.Lock()
	if b.clients[name] == c {
		delete(b.clients, name)
	}
	b.mu.Unlock()
	_ = c.Close()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, protocol.ErrorResponse{Error: err.Error()})
}

func (b *bridge) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(b.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthorized", Code: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (b *bridge) handleServers(w http.ResponseWriter, r *http.Request) {
	cfg, err := b.loadConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]serverInfo, 0, len(cfg.Servers))
	for name, s := range cfg.Servers {
		out = append(out, serverInfo{Name: name, Host: s.Host, User: s.User, Port: s.Port, Provider: s.Provider, Active: name == cfg.ActiveServer})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

func (b *bridge) handleProxy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	c, err := b.client(name)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Path = "/v1/" + r.PathValue("rest")
			pr.Out.URL.RawPath = ""
			pr.Out.Header.Del("Authorization")
		},
		Transport:     c,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			b.drop(name, c)
			writeErr(w, http.StatusBadGateway, err)
		},
	}
	rp.ServeHTTP(w, r)
}

func (b *bridge) getJSON(ctx context.Context, c *tunnel.Client, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://yassd.local"+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var apiErr protocol.ErrorResponse
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return errors.New(apiErr.Error)
		}
		return fmt.Errorf("yassd (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func sse(w http.ResponseWriter, f http.Flusher, event string, v any) {
	raw, _ := json.Marshal(v)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	f.Flush()
}

func (b *bridge) handleStream(w http.ResponseWriter, r *http.Request) {
	f, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, errors.New("streaming is not supported"))
		return
	}
	name := r.PathValue("server")
	interval := 2 * time.Second
	if ms, err := strconv.Atoi(r.URL.Query().Get("stats_ms")); err == nil && ms >= 500 {
		interval = time.Duration(ms) * time.Millisecond
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	ctx := r.Context()

	var wmu sync.Mutex
	emit := func(event string, v any) {
		wmu.Lock()
		defer wmu.Unlock()
		sse(w, f, event, v)
	}

	changed := make(chan struct{}, 1)
	b.mu.Lock()
	b.subs[changed] = name
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.subs, changed)
		b.mu.Unlock()
	}()
	emit("runs", b.runsFor(name))

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				emit("runs", b.runsFor(name))
			}
		}
	}()

	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			if c, err := b.client(name); err == nil {
				var st protocol.StatsResponse
				sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				if err := b.getJSON(sctx, c, http.MethodGet, "/v1/stats", nil, &st); err == nil {
					emit("stats", st)
				}
				cancel()
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	for ctx.Err() == nil {
		c, err := b.client(name)
		if err != nil {
			emit("state", map[string]any{"connected": false, "error": err.Error()})
		} else {
			emit("state", map[string]any{"connected": true})
			err = c.StreamEventsWithOptions(ctx, "", 0, func(eventType, data string) {
				if eventType == "ready" {
					return
				}
				wmu.Lock()
				_, _ = fmt.Fprintf(w, "event: yass\ndata: %s\n\n", data)
				f.Flush()
				wmu.Unlock()
			})
			if ctx.Err() != nil {
				return
			}
			b.drop(name, c)
			msg := "connection to the server was lost"
			if err != nil {
				msg = err.Error()
			}
			emit("state", map[string]any{"connected": false, "error": msg})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (b *bridge) handleForward(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sandbox string `json:"sandbox"`
		Port    int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Sandbox == "" || req.Port <= 0 || req.Port > 65535 {
		writeErr(w, http.StatusBadRequest, errors.New("sandbox and port are required"))
		return
	}
	c, err := b.client(r.PathValue("server"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	sb, err := c.GetSandbox(r.Context(), req.Sandbox)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	local, err := c.StartLoopbackForward(ctx, sb.ID, req.Port, 0)
	if err != nil {
		cancel()
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	b.mu.Lock()
	b.forwards[local] = cancel
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]int{"local_port": local})
}

func (b *bridge) handleUnforward(w http.ResponseWriter, r *http.Request) {
	port, _ := strconv.Atoi(r.PathValue("port"))
	b.mu.Lock()
	cancel, ok := b.forwards[port]
	delete(b.forwards, port)
	b.mu.Unlock()
	if ok {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"closed": ok})
}

func (b *bridge) runsFor(server string) []run {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]run, 0, len(b.runs))
	for i := len(b.runs) - 1; i >= 0; i-- {
		if b.runs[i].Server == server {
			rc := *b.runs[i]
			if rc.Status == "running" {
				rc.ElapsedSec = time.Since(rc.StartedAt).Seconds()
			}
			out = append(out, rc)
		}
	}
	return out
}

func (b *bridge) notify(server string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch, s := range b.subs {
		if s == server {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

func (b *bridge) update(server string, fn func()) {
	b.mu.Lock()
	fn()
	b.mu.Unlock()
	b.notify(server)
}

func (b *bridge) handleRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prompt  string `json:"prompt"`
		Agent   string `json:"agent"`
		Browser bool   `json:"browser"`
		Timeout int    `json:"timeout"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("prompt is required"))
		return
	}
	if req.Agent == "" {
		req.Agent = "claude"
	}
	if req.Timeout <= 0 {
		req.Timeout = 600
	}
	server := r.PathValue("server")
	c, err := b.client(server)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	rn := &run{ID: hex.EncodeToString(id), Server: server, Agent: req.Agent, Prompt: req.Prompt, Status: "starting", StartedAt: time.Now().UTC()}
	b.update(server, func() { b.runs = append(b.runs, rn) })
	writeJSON(w, http.StatusAccepted, rn)

	go func() {
		ctx := context.Background()
		fail := func(err error) {
			b.update(server, func() {
				rn.Status = "failed"
				rn.Error = err.Error()
				rn.ElapsedSec = time.Since(rn.StartedAt).Seconds()
			})
		}
		from := ""
		if req.Agent != "shell" {
			if snaps, err := c.ListSnapshots(ctx); err == nil {
				for _, s := range snaps {
					if s.Name == "claude-ready" {
						from = "claude-ready"
					}
				}
			}
		}
		name := fmt.Sprintf("agent-%s", rn.ID)
		var sb *protocol.Sandbox
		var err error
		if from != "" && !req.Browser {
			sb, err = c.ForkSandbox(ctx, from, protocol.ForkSandboxRequest{Name: name})
		} else {
			sb, err = c.CreateSandbox(ctx, protocol.CreateSandboxRequest{Name: name, From: from, Browser: req.Browser})
		}
		if err != nil {
			fail(err)
			return
		}
		b.update(server, func() {
			rn.Sandbox = sb.Name
			rn.SandboxID = sb.ID
			rn.Status = "running"
		})
		var res protocol.ExecResponse
		ectx, cancel := context.WithTimeout(ctx, time.Duration(req.Timeout+30)*time.Second)
		defer cancel()
		err = b.getJSON(ectx, c, http.MethodPost, "/v1/sandboxes/"+sb.ID+"/exec", protocol.ExecRequest{Command: agentCommand(req.Agent, req.Prompt), TimeoutSeconds: req.Timeout}, &res)
		if err != nil {
			fail(err)
			return
		}
		b.update(server, func() {
			rn.ExitCode = res.ExitCode
			rn.Stdout = res.Stdout
			rn.Stderr = res.Stderr
			rn.ElapsedSec = time.Since(rn.StartedAt).Seconds()
			rn.Status = "done"
			if res.ExitCode != 0 {
				rn.Status = "failed"
			}
		})
	}()
}

func agentCommand(agent, prompt string) string {
	quoted := "'" + strings.ReplaceAll(prompt, "'", `'\''`) + "'"
	wrap := func(inner string) string {
		innerQuoted := "'" + strings.ReplaceAll(inner, "'", `'\''`) + "'"
		return fmt.Sprintf("chown -R agent:agent /workspace 2>/dev/null || true; su -m -s /bin/bash agent -c %s", innerQuoted)
	}
	switch strings.ToLower(agent) {
	case "claude":
		return wrap(fmt.Sprintf("export HOME=/home/agent; cd /workspace && claude -p %s --dangerously-skip-permissions", quoted))
	case "codex":
		return wrap(fmt.Sprintf("export HOME=/home/agent; cd /workspace && codex exec --full-auto %s", quoted))
	case "shell", "sh":
		return prompt
	default:
		return fmt.Sprintf("%s %s", agent, quoted)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--finish-update" {
		os.Exit(appupdate.Finish(os.Args[2:], 30*time.Second))
	}
	if len(os.Args) > 1 && os.Args[1] == "--publish" {
		os.Exit(publish(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "--make-key" {
		os.Exit(makeKey(os.Args[2:]))
	}
	cfgPath := flag.String("config", "", "path to the yass client config (default ~/.config/yass/config.json)")
	flag.Parse()

	tok := make([]byte, 24)
	if _, err := rand.Read(tok); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	b := &bridge{
		cfgPath:  *cfgPath,
		token:    hex.EncodeToString(tok),
		clients:  map[string]*tunnel.Client{},
		forwards: map[int]context.CancelFunc{},
		subs:     map[chan struct{}]string{},
		app:      newAppState(),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /bridge/servers", b.handleServers)
	mux.HandleFunc("GET /s/{server}/bridge/stream", b.handleStream)
	mux.HandleFunc("POST /s/{server}/bridge/forward", b.handleForward)
	mux.HandleFunc("DELETE /bridge/forward/{port}", b.handleUnforward)
	mux.HandleFunc("POST /s/{server}/bridge/run", b.handleRun)
	mux.HandleFunc("/s/{server}/v1/{rest...}", b.handleProxy)
	b.appRoutes(mux)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	hello, _ := json.Marshal(map[string]any{"port": ln.Addr().(*net.TCPAddr).Port, "token": b.token})
	fmt.Println(string(hello))
	b.app.captureStdout()
	go b.app.background(context.Background())

	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
		}
		os.Exit(0)
	}()

	srv := &http.Server{Handler: b.auth(mux), ReadHeaderTimeout: 10 * time.Second}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func publish(args []string) int {
	app, feed, key, notes := flagValue(args, "--app"), flagValue(args, "--feed"), flagValue(args, "--key"), flagValue(args, "--notes")
	if app == "" || feed == "" || key == "" || notes == "" {
		fmt.Fprintln(os.Stderr, "yass-bridge --publish --app <yass.app> --feed <folder> --key <file> --notes <text>")
		return 2
	}
	r, err := appupdate.Publish(app, feed, key, notes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("published yass %s (build %d) as %s\n", r.Version, r.Build, r.Archive)
	return 0
}

func makeKey(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "yass-bridge --make-key <file>")
		return 2
	}
	public, err := appupdate.NewKey(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(public)
	return 0
}
