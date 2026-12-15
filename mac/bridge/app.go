//go:build darwin

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/appupdate"
	"github.com/PRLabsInc/yass/internal/bootstrap"
	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/update"
	"github.com/PRLabsInc/yass/internal/version"
)

var (
	feedURL   = ""
	publicKey = ""
	appBuild  = "0"
	appCommit = "development"
	appBuilt  = ""
)

type settings struct {
	Look       string `json:"look"`
	AutoUpdate bool   `json:"auto_update"`
	InstallCLI bool   `json:"install_cli"`
}

type updateStatus struct {
	appupdate.State
	Version    string             `json:"version"`
	Build      uint64             `json:"build"`
	Checked    *time.Time         `json:"checked,omitempty"`
	Error      string             `json:"error,omitempty"`
	Busy       bool               `json:"busy"`
	Staged     bool               `json:"staged"`
	AutoUpdate bool               `json:"auto_update"`
	Outcome    *appupdate.Outcome `json:"outcome,omitempty"`
}

type appState struct {
	mu       sync.Mutex
	data     string
	updater  *appupdate.Updater
	checked  *time.Time
	lastErr  string
	busy     bool
	staged   string
	stagedAt uint64
	progress []string
	working  string
	cli      cliState
}

func newAppState() *appState {
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	build, _ := strconv.ParseUint(appBuild, 10, 64)
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x86_64"
	}
	data := appupdate.DataDir()
	return &appState{
		data: data,
		updater: &appupdate.Updater{
			Sources: appupdate.Sources(feedURL),
			Key:     appupdate.ParseKey(publicKey),
			Held:    filepath.Join(data, "updates"),
			Build:   build,
			Arch:    arch,
			Bundle:  appupdate.BundleOf(exe),
		},
	}
}

func (a *appState) loadSettings() settings {
	s := settings{AutoUpdate: true, InstallCLI: true}
	if text, err := os.ReadFile(filepath.Join(a.data, "settings.json")); err == nil {
		_ = json.Unmarshal(text, &s)
	}
	if s.Look != "light" && s.Look != "dark" {
		s.Look = ""
	}
	return s
}

func (a *appState) saveSettings(s settings) error {
	if err := os.MkdirAll(a.data, 0o700); err != nil {
		return err
	}
	text, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.data, "settings.json"), append(text, '\n'), 0o600)
}

func (a *appState) status() updateStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := updateStatus{
		State:      a.updater.Check(),
		Version:    strings.TrimPrefix(version.Version, "v"),
		Build:      a.updater.Build,
		Checked:    a.checked,
		Error:      a.lastErr,
		Busy:       a.busy,
		AutoUpdate: a.loadSettings().AutoUpdate,
		Outcome:    appupdate.LastOutcome(a.updater.Held),
	}
	if st.Release != nil && a.staged != "" && a.stagedAt == st.Release.Build {
		if _, err := os.Stat(a.staged); err == nil {
			st.Staged = true
		}
	}
	return st
}

func (a *appState) check(ctx context.Context, fetch bool) {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.mu.Unlock()

	msg := ""
	if fetch {
		if _, err := a.updater.Fetch(ctx); err != nil && !errors.Is(err, appupdate.ErrNothing) {
			msg = err.Error()
		}
	}
	st := a.updater.Check()
	auto := a.loadSettings().AutoUpdate
	a.mu.Lock()
	if fetch && auto && st.Kind == "ready" {
		a.stageLocked(st.Release.Build)
	}
	now := time.Now()
	if fetch {
		a.checked = &now
		a.lastErr = msg
	}
	a.busy = false
	a.mu.Unlock()
}

func (a *appState) stageLocked(build uint64) error {
	if a.staged != "" && a.stagedAt == build {
		if _, err := os.Stat(a.staged); err == nil {
			return nil
		}
	}
	path, err := a.updater.Stage()
	if err != nil {
		a.staged, a.stagedAt = "", 0
		return err
	}
	a.staged, a.stagedAt = path, build
	return nil
}

func (a *appState) handOver(pid int, reopen bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.updater.Check()
	if st.Kind != "ready" {
		return errors.New("There is no new version to put in place.")
	}
	if reopen {
		if err := a.stageLocked(st.Release.Build); err != nil {
			return err
		}
	}
	if a.staged == "" {
		return errors.New("The new version is not ready yet.")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	staged := a.staged
	a.staged, a.stagedAt = "", 0
	return appupdate.HandOver(exe, staged, a.updater.Bundle, a.updater.Held, pid, reopen)
}

func (a *appState) background(ctx context.Context) {
	if a.loadSettings().InstallCLI {
		a.cli.ensure()
	}
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		if a.loadSettings().AutoUpdate {
			a.check(ctx, true)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *appState) captureStdout() {
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	os.Stdout = w
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(strings.TrimLeft(sc.Text(), "→✓! "))
			if line == "" {
				continue
			}
			a.mu.Lock()
			if a.working != "" {
				a.progress = append(a.progress, line)
				if len(a.progress) > 40 {
					a.progress = a.progress[len(a.progress)-40:]
				}
			}
			a.mu.Unlock()
		}
	}()
}

func (a *appState) begin(what string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.working != "" {
		return fmt.Errorf("yass is still busy: %s", a.working)
	}
	a.working = what
	a.progress = nil
	return nil
}

func (a *appState) end() {
	a.mu.Lock()
	a.working = ""
	a.mu.Unlock()
}

func readBody(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		return errors.New("The request could not be read.")
	}
	return nil
}

func (b *bridge) defaultConfig() error {
	if b.cfgPath == "" {
		return nil
	}
	def, err := config.DefaultPath()
	if err != nil {
		return err
	}
	a, _ := filepath.Abs(b.cfgPath)
	if a != def {
		return errors.New("Servers can only be changed in the standard yass config.")
	}
	return nil
}

func (b *bridge) forget(name string) {
	b.mu.Lock()
	c := b.clients[name]
	delete(b.clients, name)
	b.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (b *bridge) handleAbout(w http.ResponseWriter, r *http.Request) {
	mac, _ := exec.Command("/usr/bin/sw_vers", "-productVersion").Output()
	chip := "Intel"
	if runtime.GOARCH == "arm64" {
		chip = "Apple silicon"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": strings.TrimPrefix(version.Version, "v"),
		"build":   b.app.updater.Build,
		"commit":  appCommit,
		"built":   appBuilt,
		"macos":   strings.TrimSpace(string(mac)),
		"chip":    chip,
		"data":    b.app.data,
	})
}

func (b *bridge) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, b.app.loadSettings())
}

func (b *bridge) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	s := b.app.loadSettings()
	if err := readBody(r, &s); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if s.Look != "light" && s.Look != "dark" {
		s.Look = ""
	}
	if err := b.app.saveSettings(s); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (b *bridge) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, b.app.status())
}

func (b *bridge) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	b.app.check(context.WithoutCancel(r.Context()), true)
	writeJSON(w, http.StatusOK, b.app.status())
}

func (b *bridge) handleUpdateSeen(w http.ResponseWriter, r *http.Request) {
	appupdate.ForgetOutcome(b.app.updater.Held)
	writeJSON(w, http.StatusOK, b.app.status())
}

func (b *bridge) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PID    int  `json:"pid"`
		Reopen bool `json:"reopen"`
	}
	if err := readBody(r, &req); err != nil || req.PID <= 1 {
		writeErr(w, http.StatusBadRequest, errors.New("The request could not be read."))
		return
	}
	if !req.Reopen && !b.app.loadSettings().AutoUpdate {
		writeJSON(w, http.StatusOK, map[string]bool{"handed_over": false})
		return
	}
	if err := b.app.handOver(req.PID, req.Reopen); err != nil {
		if !req.Reopen {
			writeJSON(w, http.StatusOK, map[string]bool{"handed_over": false})
			return
		}
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"handed_over": true})
}

func (b *bridge) handleProgress(w http.ResponseWriter, r *http.Request) {
	b.app.mu.Lock()
	out := map[string]any{"working": b.app.working, "lines": append([]string{}, b.app.progress...)}
	b.app.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (b *bridge) handleAddServer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target   string `json:"target"`
		Name     string `json:"name"`
		Port     int    `json:"port"`
		Identity string `json:"identity"`
	}
	if err := readBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := b.defaultConfig(); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	target := strings.TrimSpace(req.Target)
	user, host := "root", target
	if u, h, ok := strings.Cut(target, "@"); ok {
		user, host = u, h
	}
	name := strings.TrimSpace(req.Name)
	if host == "" || strings.ContainsAny(host, " /") || strings.ContainsAny(user, " /@") || user == "" {
		writeErr(w, http.StatusBadRequest, errors.New("Enter the server as user@host, for example ubuntu@203.0.113.10."))
		return
	}
	if name == "" {
		name = host
	}
	if strings.ContainsAny(name, " /\\") {
		writeErr(w, http.StatusBadRequest, errors.New("The name cannot contain spaces or slashes."))
		return
	}
	cfg, err := b.loadConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if _, taken := cfg.Servers[name]; taken {
		writeErr(w, http.StatusConflict, fmt.Errorf("A server named %q is already here. Pick another name.", name))
		return
	}
	identity := strings.TrimSpace(req.Identity)
	if identity != "" {
		if _, err := os.Stat(identity); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("The key file is not there."))
			return
		}
	}
	if err := b.app.begin("setting up " + name); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	defer b.app.end()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	srv, err := bootstrap.Run(ctx, bootstrap.Options{Name: name, Host: host, Port: req.Port, User: user, Identity: identity})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, serverInfo{Name: srv.Name, Host: srv.Host, User: srv.User, Port: srv.Port, Provider: srv.Provider, Active: true})
}

func (b *bridge) handleUseServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := b.defaultConfig(); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if _, ok := cfg.Servers[name]; !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("No server named %q.", name))
		return
	}
	cfg.ActiveServer = name
	if err := config.Save(cfg); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"active": name})
}

func (b *bridge) handleRemoveServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := b.defaultConfig(); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if _, ok := cfg.Servers[name]; !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("No server named %q.", name))
		return
	}
	delete(cfg.Servers, name)
	if cfg.ActiveServer == name {
		cfg.ActiveServer = ""
		names := make([]string, 0, len(cfg.Servers))
		for k := range cfg.Servers {
			names = append(names, k)
		}
		if len(names) > 0 {
			sort.Strings(names)
			cfg.ActiveServer = names[0]
		}
	}
	if err := config.Save(cfg); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	b.forget(name)
	writeJSON(w, http.StatusOK, map[string]string{"active": cfg.ActiveServer})
}

func (b *bridge) handleServerVersion(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	out := map[string]any{"app": version.Version, "server": "", "same": false, "can_update": false, "older": false}
	c, err := b.client(name)
	if err != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	h, err := c.Health(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["server"] = h.Version
	out["same"] = update.Same(version.Version, h.Version)
	out["older"] = update.IsRelease(h.Version) && update.IsRelease(version.Version) && update.Newer(version.Version, h.Version)
	out["can_update"] = !update.Same(version.Version, h.Version) && (!update.IsRelease(h.Version) || !update.IsRelease(version.Version) || update.Newer(version.Version, h.Version))
	writeJSON(w, http.StatusOK, out)
}

func (b *bridge) handleUpdateServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	cfg, err := b.loadConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	srv, ok := cfg.Servers[name]
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("No server named %q.", name))
		return
	}
	if srv.Provider == "local" {
		writeErr(w, http.StatusConflict, errors.New("This server runs on the machine itself. Update it there with the yass command line."))
		return
	}
	if err := b.app.begin("updating " + name); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	defer b.app.end()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	got, err := bootstrap.UpdateRemote(ctx, srv, "")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	b.forget(name)
	writeJSON(w, http.StatusOK, map[string]any{"server": got, "same": update.Same(got, version.Version)})
}

func (b *bridge) handleRecentEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	events := []json.RawMessage{}
	c, err := b.client(name)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": events})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	_ = c.StreamEventsWithOptions(ctx, "", 200, func(eventType, data string) {
		if eventType == "ready" || !json.Valid([]byte(data)) {
			return
		}
		mu.Lock()
		events = append(events, json.RawMessage(data))
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (b *bridge) appRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /bridge/about", b.handleAbout)
	mux.HandleFunc("GET /bridge/settings", b.handleGetSettings)
	mux.HandleFunc("PUT /bridge/settings", b.handlePutSettings)
	mux.HandleFunc("GET /bridge/update", b.handleUpdateStatus)
	mux.HandleFunc("POST /bridge/update/check", b.handleUpdateCheck)
	mux.HandleFunc("POST /bridge/update/seen", b.handleUpdateSeen)
	mux.HandleFunc("POST /bridge/update/apply", b.handleUpdateApply)
	mux.HandleFunc("GET /bridge/progress", b.handleProgress)
	mux.HandleFunc("POST /bridge/highlight", b.handleHighlight)
	mux.HandleFunc("GET /bridge/cli", b.handleCLI)
	mux.HandleFunc("POST /bridge/cli", b.handleCLIInstall)
	mux.HandleFunc("DELETE /bridge/cli", b.handleCLIRemove)
	mux.HandleFunc("POST /bridge/servers", b.handleAddServer)
	mux.HandleFunc("POST /bridge/servers/{name}/use", b.handleUseServer)
	mux.HandleFunc("DELETE /bridge/servers/{name}", b.handleRemoveServer)
	mux.HandleFunc("GET /s/{server}/bridge/version", b.handleServerVersion)
	mux.HandleFunc("POST /s/{server}/bridge/update-server", b.handleUpdateServer)
	mux.HandleFunc("GET /s/{server}/bridge/events", b.handleRecentEvents)
}
