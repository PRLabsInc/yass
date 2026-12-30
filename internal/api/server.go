package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/hostinfo"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
	"github.com/PRLabsInc/yass/internal/webhooks"
	"github.com/google/uuid"
)

// Server serves the yassd HTTP/JSON + SSE control plane API.
type Server struct {
	store     *store.Store
	backend   runtime.Backend
	webhooks  *webhooks.Dispatcher
	masterKey []byte
	token     string
	dataDir   string
	startedAt time.Time
	logger    *slog.Logger

	mu           sync.RWMutex
	subs         map[chan protocol.Event]struct{}
	recentEvents []protocol.Event

	browserTools browserToolSessions
	poolMu       sync.Mutex
	poolKick     chan struct{}
	playback     playbackRecorder

	streamMu  sync.RWMutex
	streamEnd context.Context
}

const (
	maxRecentEvents     = 200
	maxRequestBodyBytes = 1 << 20
)

const readySnapshotName = "claude-ready"

func NewServer(st *store.Store, backend runtime.Backend, masterKey []byte, token, dataDir string, logger *slog.Logger) *Server {
	disp := webhooks.NewDispatcher(func(ctx context.Context) ([]webhooks.Target, error) {
		list, secrets, err := st.ListWebhooks(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]webhooks.Target, 0, len(list))
		for i, w := range list {
			if secrets[i] == store.UnreadableWebhookSecret {
				logger.Error("webhook skipped: its signing secret cannot be read with this server's key; remove it and add it again", "webhook", w.ID)
				continue
			}
			out = append(out, webhooks.Target{ID: w.ID, URL: w.URL, Secret: secrets[i], Events: w.Events})
		}
		return out, nil
	}, logger)

	return &Server{
		store:     st,
		backend:   backend,
		webhooks:  disp,
		masterKey: masterKey,
		token:     token,
		dataDir:   dataDir,
		startedAt: time.Now(),
		logger:    logger,
		subs:      make(map[chan protocol.Event]struct{}),
		poolKick:  make(chan struct{}, 1),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/stats", s.handleStats)
	mux.HandleFunc("GET /v1/doctor", s.handleDoctor)
	mux.HandleFunc("GET /v1/daemon/logs", s.endOnShutdown(s.handleDaemonLogs))
	mux.HandleFunc("GET /v1/sandboxes", s.handleListSandboxes)
	mux.HandleFunc("POST /v1/sandboxes", s.handleCreateSandbox)
	mux.HandleFunc("GET /v1/sandboxes/{id}", s.handleGetSandbox)
	mux.HandleFunc("GET /v1/sandboxes/{id}/inspect", s.handleInspectSandbox)
	mux.HandleFunc("GET /v1/sandboxes/{id}/logs", s.endOnShutdown(s.handleSandboxLogs))
	mux.HandleFunc("DELETE /v1/sandboxes/{id}", s.handleDeleteSandbox)
	mux.HandleFunc("POST /v1/sandboxes/{id}/exec", s.handleExec)
	mux.HandleFunc("PUT /v1/sandboxes/{id}/files", s.endOnShutdown(s.handlePutFiles))
	mux.HandleFunc("GET /v1/sandboxes/{id}/files", s.endOnShutdown(s.handleGetFiles))
	mux.HandleFunc("GET /v1/sandboxes/{id}/playback", s.handlePlayback)
	mux.HandleFunc("POST /v1/sandboxes/{id}/playback/proposals", s.handlePlaybackProposal)
	mux.HandleFunc("POST /v1/sandboxes/{id}/playback/fork", s.handlePlaybackFork)
	mux.HandleFunc("GET /v1/sandboxes/{id}/playback/diff", s.handlePlaybackDiff)
	mux.HandleFunc("GET /v1/sandboxes/{id}/playback/blame", s.handlePlaybackBlame)
	mux.HandleFunc("GET /v1/sandboxes/{id}/playback/export", s.handlePlaybackExport)
	mux.HandleFunc("POST /v1/sandboxes/{id}/stop", s.handleStop)
	mux.HandleFunc("POST /v1/sandboxes/{id}/pause", s.handlePause)
	mux.HandleFunc("POST /v1/sandboxes/{id}/resume", s.handleResume)
	mux.HandleFunc("POST /v1/sandboxes/{id}/snapshots", s.handleCreateSnapshot)
	mux.HandleFunc("POST /v1/sandboxes/{id}/fork", s.handleFork)
	mux.HandleFunc("GET /v1/sandboxes/{id}/network", s.handleSandboxNetwork)
	mux.HandleFunc("POST /v1/sandboxes/{id}/verify", s.handleVerify)
	mux.HandleFunc("POST /v1/sandboxes/{id}/browser/start", s.handleStartBrowser)
	mux.HandleFunc("POST /v1/sandboxes/{id}/browser/tools/{tool}", s.handleBrowserTool)
	mux.HandleFunc("GET /v1/sandboxes/{id}/computer/screenshot", s.handleComputerScreenshot)
	mux.HandleFunc("POST /v1/sandboxes/{id}/computer/click", s.handleComputerClick)
	mux.HandleFunc("POST /v1/sandboxes/{id}/computer/type", s.handleComputerType)
	mux.HandleFunc("POST /v1/sandboxes/{id}/computer/key", s.handleComputerKey)
	mux.HandleFunc("POST /v1/sandboxes/{id}/computer/scroll", s.handleComputerScroll)
	mux.HandleFunc("GET /v1/sandboxes/{id}/computer/cursor", s.handleComputerCursor)
	mux.HandleFunc("GET /v1/snapshots", s.handleListSnapshots)
	mux.HandleFunc("DELETE /v1/snapshots/{id}", s.handleDeleteSnapshot)
	mux.HandleFunc("GET /v1/accounts", s.handleListAccounts)
	mux.HandleFunc("POST /v1/accounts", s.handleAddAccount)
	mux.HandleFunc("DELETE /v1/accounts/{id}", s.handleDeleteAccount)
	mux.HandleFunc("GET /v1/pool", s.handleGetPool)
	mux.HandleFunc("PUT /v1/pool", s.handleSetPool)
	mux.HandleFunc("GET /v1/secrets", s.handleListSecrets)
	mux.HandleFunc("POST /v1/secrets", s.handleAddSecret)
	mux.HandleFunc("DELETE /v1/secrets/{id}", s.handleDeleteSecret)
	mux.HandleFunc("GET /v1/webhooks", s.handleListWebhooks)
	mux.HandleFunc("POST /v1/webhooks", s.handleAddWebhook)
	mux.HandleFunc("DELETE /v1/webhooks/{id}", s.handleDeleteWebhook)
	mux.HandleFunc("GET /v1/events", s.endOnShutdown(s.handleEvents))

	return s.authMiddleware(limitRequestBody(mux))
}

func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody || isFileCopyUpload(r) {
			next.ServeHTTP(w, r)
			return
		}
		tooLarge := r.ContentLength > maxRequestBodyBytes
		var body []byte
		if !tooLarge {
			var err error
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				tooLarge = true
			} else if err != nil {
				writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "could not read request body"})
				return
			}
		}
		if tooLarge {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusRequestEntityTooLarge, protocol.ErrorResponse{
				Error: fmt.Sprintf("request body is larger than %d bytes", maxRequestBodyBytes),
				Code:  "body_too_large",
			})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) EndStreamsOn(ctx context.Context) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	s.streamEnd = ctx
}

func (s *Server) endOnShutdown(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.streamMu.RLock()
		end := s.streamEnd
		s.streamMu.RUnlock()
		if end == nil {
			next(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(end, cancel)
		defer stop()
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			auth := r.Header.Get("Authorization")
			got := strings.TrimPrefix(auth, "Bearer ")
			if auth == got || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{
					Error: "unauthorized",
					Code:  "unauthorized",
				})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	active, total, err := s.store.SandboxCounts(r.Context())
	if err != nil {
		s.logger.Error("failed to query sandbox counts", "err", err)
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal error"})
		return
	}

	writeJSON(w, http.StatusOK, protocol.HealthResponse{
		Status:          "ok",
		Version:         version.Version,
		UptimeSeconds:   int64(time.Since(s.startedAt).Seconds()),
		Host:            hostinfo.Detect(s.dataDir),
		Runtime:         s.backend.Name(),
		ActiveSandboxes: active,
		TotalSandboxes:  total,
	})
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListSandboxes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandboxes": list})
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateSandboxRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}

	netPolicy, err := protocol.ParseNetworkPolicy(req.NetworkPolicy)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	image := req.Image
	if req.From != "" {
		snap, err := s.store.GetSnapshot(r.Context(), req.From)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "snapshot not found", Code: "not_found"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return
		}
		image = snap.StorageRef
		if netPolicy == "" {
			netPolicy = protocol.InheritNetworkPolicy(snap.NetworkPolicy)
		}
	}
	warmBrowser := false
	if req.Browser && req.From == "" && (image == "" || image == "ubuntu:24.04") {
		if snap, err := s.store.GetSnapshot(r.Context(), "yass-browser"); err == nil {
			image = snap.StorageRef
			warmBrowser = true
		}
	}
	if image == "" {
		if snap, err := s.store.GetSnapshot(r.Context(), readySnapshotName); err == nil {
			image = snap.StorageRef
		}
	}
	if image == "" {
		image = "ubuntu:24.04"
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "sbx-" + uuid.NewString()[:8]
	}
	vcpus := req.VCPUs
	if vcpus <= 0 {
		vcpus = 2
	}
	memMB := req.MemoryMB
	if memMB <= 0 {
		memMB = 2048
	}

	if netPolicy == "" {
		netPolicy = protocol.NetworkAllow
	}

	if warmBrowser && vcpus == poolVCPUs && memMB == poolMemoryMB && netPolicy == "allow" {
		ready, err := s.claimPooled(r.Context(), name, req)
		if err != nil && strings.Contains(err.Error(), "UNIQUE") {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
				Error: fmt.Sprintf("sandbox %q already exists", name),
				Code:  "already_exists",
			})
			return
		}
		if err != nil {
			s.logger.Warn("browser pool handover failed", "err", err)
		}
		if ready != nil {
			ready.BrowserReady = true
			s.kickPool()
			s.publish(protocol.Event{
				ID:        uuid.NewString(),
				Type:      "sandbox.created",
				SandboxID: ready.ID,
				Message:   fmt.Sprintf("created sandbox %s (%s)", ready.Name, ready.Runtime),
				Timestamp: time.Now().UTC(),
			})
			writeJSON(w, http.StatusCreated, ready)
			return
		}
	}

	now := time.Now().UTC()
	sb := &protocol.Sandbox{
		ID:             "yx_" + uuid.NewString()[:8],
		Name:           name,
		Runtime:        s.backend.Name(),
		Image:          image,
		Status:         "creating",
		VCPUs:          vcpus,
		MemoryMB:       memMB,
		WorkDir:        "/workspace",
		NetworkPolicy:  netPolicy,
		Browser:        req.Browser,
		IdleTimeoutSec: req.IdleTimeoutSec,
		LastActivityAt: now,
		ProxyToken:     newSandboxToken(),
		SecretEnv:      s.loadSecretEnv(r.Context()),
		Metadata:       req.Metadata,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	if err := s.store.CreateSandbox(r.Context(), sb); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
				Error: fmt.Sprintf("sandbox %q already exists", name),
				Code:  "already_exists",
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	if err := s.backend.Create(r.Context(), sb); err != nil {
		_, _ = s.store.DeleteSandbox(r.Context(), sb.ID)
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	sb.Status = "running"
	_ = s.store.UpdateSandboxStatus(r.Context(), sb.ID, sb.Status)
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	if sb.Browser && warmBrowser {
		sb.BrowserReady = s.startBrowserServices(r.Context(), sb.ID)
	}

	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.created",
		SandboxID: sb.ID,
		Message:   fmt.Sprintf("created sandbox %s (%s)", sb.Name, sb.Runtime),
		Timestamp: time.Now().UTC(),
	})

	writeJSON(w, http.StatusCreated, sb)
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) handleDeleteSandbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	if err := s.backend.Delete(r.Context(), sb.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	deletedID, err := s.store.DeleteSandbox(r.Context(), sb.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.browserTools.forget(sb.ID)
	s.playback.forget(sb.ID)

	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.deleted",
		SandboxID: deletedID,
		Timestamp: time.Now().UTC(),
	})

	writeJSON(w, http.StatusOK, map[string]string{"deleted": deletedID})
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if sb.Status == "paused" {
		if err := s.wakeSandbox(r.Context(), sb); err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return
		}
	} else if sb.Status != "running" {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("sandbox %s is %s (must be running)", sb.Name, sb.Status),
			Code:  "not_running",
		})
		return
	}

	var req protocol.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "command is required"})
		return
	}

	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	res, err := s.playbackExec(r.Context(), sb, req)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) wakeSandbox(ctx context.Context, sb *protocol.Sandbox) error {
	if err := s.backend.Start(ctx, sb.ID); err != nil {
		return err
	}
	sb.Status = "running"
	_ = s.store.UpdateSandboxStatus(ctx, sb.ID, sb.Status)
	_ = s.store.TouchSandboxActivity(ctx, sb.ID)
	if sb.Browser {
		s.startBrowserServices(ctx, sb.ID)
	}
	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.resumed",
		SandboxID: sb.ID,
		Message:   fmt.Sprintf("auto-resumed sandbox %s", sb.Name),
		Timestamp: time.Now().UTC(),
	})
	return nil
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if err := s.backend.Stop(r.Context(), sb.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	sb.Status = "paused"
	_ = s.store.UpdateSandboxStatus(r.Context(), sb.ID, sb.Status)
	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.paused",
		SandboxID: sb.ID,
		Timestamp: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) ReapIdle(ctx context.Context, now time.Time) int {
	idle, err := s.store.ListIdleSandboxes(ctx, now)
	if err != nil {
		return 0
	}
	paused := 0
	for _, sb := range idle {
		if err := s.backend.Stop(ctx, sb.ID); err != nil {
			s.logger.Warn("idle pause failed", "sandbox", sb.ID, "err", err)
			continue
		}
		_ = s.store.UpdateSandboxStatus(ctx, sb.ID, "paused")
		s.publish(protocol.Event{
			ID:        uuid.NewString(),
			Type:      "sandbox.paused",
			SandboxID: sb.ID,
			Message:   fmt.Sprintf("auto-paused idle sandbox %s", sb.Name),
			Timestamp: time.Now().UTC(),
		})
		paused++
	}
	return paused
}

func (s *Server) StartIdleReaper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.ReapIdle(ctx, now.UTC())
		}
	}
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	if err := s.backend.Stop(r.Context(), sb.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	sb.Status = "stopped"
	_ = s.store.UpdateSandboxStatus(r.Context(), sb.ID, sb.Status)

	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.stopped",
		SandboxID: sb.ID,
		Timestamp: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	if err := s.backend.Start(r.Context(), sb.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	sb.Status = "running"
	_ = s.store.UpdateSandboxStatus(r.Context(), sb.ID, sb.Status)
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	if sb.Browser {
		s.startBrowserServices(r.Context(), sb.ID)
	}

	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.resumed",
		SandboxID: sb.ID,
		Timestamp: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	var req protocol.CreateSnapshotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	snapName := strings.TrimSpace(req.Name)
	if snapName == "" {
		snapName = sb.Name + "-" + uuid.NewString()[:6]
	}

	snapID := "ys_" + uuid.NewString()[:8]
	imageRef := fmt.Sprintf("yass-snap/%s:latest", sanitizeTag(snapName))

	if err := s.backend.Snapshot(r.Context(), sb.ID, imageRef); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	snap := &protocol.Snapshot{
		ID:            snapID,
		SandboxID:     sb.ID,
		Name:          snapName,
		StorageRef:    imageRef,
		NetworkPolicy: protocol.InheritNetworkPolicy(sb.NetworkPolicy),
		CreatedAt:     time.Now().UTC(),
	}
	if err := s.store.CreateSnapshot(r.Context(), snap); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
				Error: fmt.Sprintf("snapshot %q already exists", snapName),
				Code:  "already_exists",
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.kickPool()

	writeJSON(w, http.StatusCreated, snap)
}

func (s *Server) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := s.store.DeleteSnapshot(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "snapshot not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if snap.Name == poolBrowserSnapshot {
		_ = s.poolSync(r.Context(), false, false)
	}
	// Best effort: the image may still back running sandboxes, and a later
	// snapshot with the same name commits over the same tag anyway.
	if rm, ok := s.backend.(interface {
		RemoveImage(ctx context.Context, imageRef string) error
	}); ok {
		_ = rm.RemoveImage(r.Context(), snap.StorageRef)
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": snap.ID})
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	snaps, err := s.store.ListSnapshots(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
}

func (s *Server) handleFork(w http.ResponseWriter, r *http.Request) {
	var req protocol.ForkSandboxRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	forked, status, bad := s.forkSandbox(r.Context(), r.PathValue("id"), req)
	if forked == nil {
		writeJSON(w, status, bad)
		return
	}
	writeJSON(w, status, forked)
}

func (s *Server) forkSandbox(ctx context.Context, sourceIDOrName string, req protocol.ForkSandboxRequest) (*protocol.Sandbox, int, protocol.ErrorResponse) {
	asked, err := protocol.ParseNetworkPolicy(req.NetworkPolicy)
	if err != nil {
		return nil, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()}
	}

	var imageRef string
	var netPolicy string
	var browser bool
	vcpus, memMB := req.VCPUs, req.MemoryMB

	// Allow forking from either a live/stopped sandbox OR a saved snapshot!
	if snap, err := s.store.GetSnapshot(ctx, sourceIDOrName); err == nil {
		imageRef = snap.StorageRef
		netPolicy = snap.NetworkPolicy
		if src, err := s.store.GetSandbox(ctx, snap.SandboxID); err == nil {
			browser = src.Browser
		}
	} else {
		sb, err := s.store.GetSandbox(ctx, sourceIDOrName)
		if errors.Is(err, store.ErrNotFound) {
			return nil, http.StatusNotFound, protocol.ErrorResponse{Error: "source sandbox or snapshot not found", Code: "not_found"}
		}
		if err != nil {
			return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
		}
		netPolicy, browser = sb.NetworkPolicy, sb.Browser
		if vcpus <= 0 {
			vcpus = sb.VCPUs
		}
		if memMB <= 0 {
			memMB = sb.MemoryMB
		}
		imageRef = fmt.Sprintf("yass-fork/%s:latest", uuid.NewString()[:8])
		if err := s.backend.Snapshot(ctx, sb.ID, imageRef); err != nil {
			return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
		}
	}

	if vcpus <= 0 {
		vcpus = 2
	}
	if memMB <= 0 {
		memMB = 2048
	}
	netPolicy = protocol.InheritNetworkPolicy(netPolicy)
	if asked != "" {
		netPolicy = asked
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "fork-" + uuid.NewString()[:8]
	}

	now := time.Now().UTC()
	forked := &protocol.Sandbox{
		ID:         "yx_" + uuid.NewString()[:8],
		Name:       name,
		Runtime:    s.backend.Name(),
		Image:      imageRef,
		Status:     "creating",
		VCPUs:      vcpus,
		MemoryMB:   memMB,
		WorkDir:    "/workspace",
		ProxyToken: newSandboxToken(),
		SecretEnv:  s.loadSecretEnv(ctx),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	forked.NetworkPolicy = netPolicy
	forked.Browser = browser

	if err := s.store.CreateSandbox(ctx, forked); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, http.StatusConflict, protocol.ErrorResponse{
				Error: fmt.Sprintf("sandbox %q already exists", name),
				Code:  "already_exists",
			}
		}
		return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
	}

	if err := s.backend.Create(ctx, forked); err != nil {
		_, _ = s.store.DeleteSandbox(ctx, forked.ID)
		return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
	}

	forked.Status = "running"
	_ = s.store.UpdateSandboxStatus(ctx, forked.ID, forked.Status)

	if forked.Browser {
		s.startBrowserServices(ctx, forked.ID)
	}

	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.forked",
		SandboxID: forked.ID,
		Message:   fmt.Sprintf("forked %s -> %s", sourceIDOrName, forked.Name),
		Timestamp: time.Now().UTC(),
	})

	return forked, http.StatusCreated, protocol.ErrorResponse{}
}

func (s *Server) handleSandboxNetwork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.store.GetSandbox(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if sb.Status == "paused" {
		if err := s.wakeSandbox(r.Context(), sb); err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return
		}
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	ip, err := s.backend.IP(r.Context(), sb.ID)
	if err != nil {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	ports, _ := s.backend.ListeningPorts(r.Context(), sb.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"sandbox_id": sb.ID,
		"name":       sb.Name,
		"ip":         ip,
		"ports":      ports,
	})
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	accs, err := s.store.ListAIAccounts(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accs})
}

func (s *Server) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	var req protocol.AddAIAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	switch provider {
	case "anthropic", "openai", "gemini", "xai", "openrouter", "deepseek", "mistral", "moonshot":
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: "provider must be one of: anthropic, openai, gemini, xai, openrouter, deepseek, mistral, moonshot",
		})
		return
	}
	secret := strings.Join(strings.Fields(req.Secret), "")
	if secret == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "secret is required"})
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = provider + "-" + uuid.NewString()[:6]
	}

	acc, err := s.store.SetAIAccount(r.Context(), s.masterKey, "ya_"+uuid.NewString()[:8], provider, label, secret)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, acc)
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleted, err := s.store.DeleteAIAccount(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "account not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": deleted})
}

func (s *Server) loadSecretEnv(ctx context.Context) map[string]string {
	secs, err := s.store.ListSecrets(ctx)
	if err != nil || len(secs) == 0 {
		return nil
	}
	env := make(map[string]string, len(secs))
	for _, sec := range secs {
		env[sec.Name] = sec.Placeholder
	}
	return env
}

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	secs, err := s.store.ListSecrets(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": secs})
}

func (s *Server) handleAddSecret(w http.ResponseWriter, r *http.Request) {
	var req protocol.AddSecretRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	name := strings.TrimSpace(req.Name)
	val := strings.TrimSpace(req.Value)
	sec, err := s.store.SetSecret(r.Context(), s.masterKey, "yk_"+uuid.NewString()[:8], name, val, req.AllowedHosts)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.kickPool()
	writeJSON(w, http.StatusCreated, sec)
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleted, err := s.store.DeleteSecret(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "secret not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.kickPool()
	writeJSON(w, http.StatusOK, map[string]string{"deleted": deleted})
}

func newSandboxToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "yass_sbx_" + hex.EncodeToString(b)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	sandboxFilter := strings.TrimSpace(r.URL.Query().Get("sandbox"))
	if sandboxFilter != "" {
		if sb, err := s.store.GetSandbox(r.Context(), sandboxFilter); err == nil {
			sandboxFilter = sb.ID
		}
	}
	replay := parseIntQuery(r, "replay", 0, 0, maxRecentEvents)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan protocol.Event, 32)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	var backlog []protocol.Event
	if replay > 0 {
		backlog = s.recentEventsLocked(sandboxFilter, replay)
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: {\"status\":\"connected\"}\n\n")
	for _, ev := range backlog {
		b, _ := json.Marshal(ev)
		_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, string(b))
	}
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			if sandboxFilter != "" && ev.SandboxID != sandboxFilter {
				continue
			}
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, string(b))
			flusher.Flush()
		}
	}
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	list, _, err := s.store.ListWebhooks(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": list})
}

func (s *Server) handleAddWebhook(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateWebhookRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	if strings.TrimSpace(req.URL) == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "url is required"})
		return
	}
	wh, err := s.store.AddWebhook(r.Context(), "yw_"+uuid.NewString()[:8], strings.TrimSpace(req.URL), req.Secret, req.Events)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, wh)
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteWebhook(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "webhook not found"})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Server) publish(ev protocol.Event) {
	if s.webhooks != nil {
		s.webhooks.Dispatch(ev)
	}
	s.mu.Lock()
	s.recentEvents = append(s.recentEvents, ev)
	if len(s.recentEvents) > maxRecentEvents {
		s.recentEvents = s.recentEvents[len(s.recentEvents)-maxRecentEvents:]
	}
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	s.mu.Unlock()
}

func (s *Server) recentEventsFor(sandboxID string, limit int) []protocol.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.recentEventsLocked(sandboxID, limit)
}

func (s *Server) recentEventsLocked(sandboxID string, limit int) []protocol.Event {
	if limit <= 0 || len(s.recentEvents) == 0 {
		return nil
	}
	var matched []protocol.Event
	for _, ev := range s.recentEvents {
		if sandboxID == "" || ev.SandboxID == sandboxID {
			matched = append(matched, ev)
		}
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	out := make([]protocol.Event, len(matched))
	copy(out, matched)
	return out
}

func sanitizeTag(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
