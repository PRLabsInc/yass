package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
	"github.com/google/uuid"
)

const (
	poolBrowserSetting  = "pool.browser"
	poolBrowserSnapshot = "yass-browser"
	poolVCPUs           = 2
	poolMemoryMB        = 2048
)

type poolSpec struct {
	key   string
	image string
	env   map[string]string
}

func (s *Server) poolSpec(ctx context.Context) (poolSpec, bool) {
	snap, err := s.store.GetSnapshot(ctx, poolBrowserSnapshot)
	if err != nil {
		return poolSpec{}, false
	}
	env := s.loadSecretEnv(ctx)
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, k := range names {
		_, _ = fmt.Fprintf(h, "%s=%s\n", k, env[k])
	}
	key := snap.ID + ":" + s.backend.Name() + ":" + version.Version + ":" + hex.EncodeToString(h.Sum(nil))[:16]
	return poolSpec{key: key, image: snap.StorageRef, env: env}, true
}

func (s *Server) poolSize(ctx context.Context) int {
	v, err := s.store.GetSetting(ctx, poolBrowserSetting)
	if err != nil || v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	if n > protocol.PoolMaxSize {
		return protocol.PoolMaxSize
	}
	return n
}

func (s *Server) kickPool() {
	select {
	case s.poolKick <- struct{}{}:
	default:
	}
}

func (s *Server) removePooled(ctx context.Context, id string) {
	removed, err := s.store.RemovePooledSandbox(ctx, id)
	if err != nil || !removed {
		return
	}
	_ = s.backend.Delete(ctx, id)
	s.browserTools.forget(id)
}

func (s *Server) PoolSync(ctx context.Context) error {
	return s.poolSync(ctx, true, true)
}

func (s *Server) poolSync(ctx context.Context, fill, probe bool) error {
	s.poolMu.Lock()
	defer s.poolMu.Unlock()

	spec, ok := s.poolSpec(ctx)
	target := 0
	if ok {
		target = s.poolSize(ctx)
	}

	entries, err := s.store.ListPooledSandboxes(ctx)
	if err != nil {
		return err
	}
	ready := 0
	for _, e := range entries {
		if ready >= target || e.PoolKey != spec.key || e.Status != "running" || !s.backend.IsRunning(ctx, e.ID) {
			s.removePooled(ctx, e.ID)
			continue
		}
		if probe && !s.startBrowserServices(ctx, e.ID) {
			s.removePooled(ctx, e.ID)
			continue
		}
		ready++
	}
	if !fill {
		return nil
	}
	for ready < target {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.poolFill(ctx, spec); err != nil {
			return err
		}
		ready++
	}
	return nil
}

func (s *Server) poolFill(ctx context.Context, spec poolSpec) error {
	now := time.Now().UTC()
	sb := &protocol.Sandbox{
		ID:             "yx_" + uuid.NewString()[:8],
		Name:           "sbx-" + uuid.NewString()[:8],
		Runtime:        s.backend.Name(),
		Image:          spec.image,
		Status:         "creating",
		VCPUs:          poolVCPUs,
		MemoryMB:       poolMemoryMB,
		WorkDir:        "/workspace",
		NetworkPolicy:  "allow",
		Browser:        true,
		LastActivityAt: now,
		ProxyToken:     newSandboxToken(),
		SecretEnv:      spec.env,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := s.store.CreatePooledSandbox(ctx, sb, spec.key); err != nil {
		return err
	}
	if err := s.backend.Create(ctx, sb); err != nil {
		_, _ = s.store.RemovePooledSandbox(ctx, sb.ID)
		_ = s.backend.Delete(context.WithoutCancel(ctx), sb.ID)
		return err
	}
	if !s.startBrowserServices(ctx, sb.ID) {
		s.removePooled(context.WithoutCancel(ctx), sb.ID)
		return fmt.Errorf("browser did not start in pooled sandbox %s", sb.ID)
	}
	if _, err := s.store.MarkPooledSandboxReady(ctx, sb.ID); err != nil {
		s.removePooled(context.WithoutCancel(ctx), sb.ID)
		return err
	}
	return nil
}

func (s *Server) StartPool(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	probe := true
	for {
		if err := s.poolSync(ctx, true, probe); err != nil && ctx.Err() == nil {
			s.logger.Warn("browser pool sync failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			probe = true
		case <-s.poolKick:
			probe = false
		}
	}
}

func (s *Server) claimPooled(ctx context.Context, name string, req protocol.CreateSandboxRequest) (*protocol.Sandbox, error) {
	spec, ok := s.poolSpec(ctx)
	if !ok {
		return nil, nil
	}
	for i := 0; i <= protocol.PoolMaxSize; i++ {
		sb, err := s.store.ClaimPooledSandbox(ctx, spec.key, name, req.Metadata, req.IdleTimeoutSec, time.Now().UTC())
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if s.backend.IsRunning(ctx, sb.ID) {
			return sb, nil
		}
		_ = s.backend.Delete(ctx, sb.ID)
		_, _ = s.store.DeleteSandbox(ctx, sb.ID)
	}
	return nil, nil
}

func (s *Server) poolStatus(ctx context.Context, withMemory bool) (*protocol.PoolStatus, error) {
	spec, ok := s.poolSpec(ctx)
	entries, err := s.store.ListPooledSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	kind := protocol.PoolKind{Size: s.poolSize(ctx), Snapshot: ok, Sandboxes: make([]protocol.PoolEntry, 0, len(entries))}
	stats, _ := s.backend.(runtime.StatsProvider)
	for _, e := range entries {
		entry := protocol.PoolEntry{ID: e.ID, Status: "starting", CreatedAt: e.CreatedAt}
		if e.Status == "running" && ok && e.PoolKey == spec.key {
			entry.Status = "ready"
			kind.Ready++
		} else if e.Status == "running" {
			entry.Status = "outdated"
		}
		if withMemory && stats != nil && e.Status == "running" {
			if st, err := stats.Stats(ctx, e.ID); err == nil {
				entry.MemoryMB = st.MemoryUsageMB
			}
		}
		kind.Sandboxes = append(kind.Sandboxes, entry)
	}
	return &protocol.PoolStatus{Browser: kind}, nil
}

func (s *Server) handleGetPool(w http.ResponseWriter, r *http.Request) {
	st, err := s.poolStatus(r.Context(), r.URL.Query().Get("memory") == "1")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSetPool(w http.ResponseWriter, r *http.Request) {
	var req protocol.SetPoolRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json body"})
		return
	}
	if req.Browser == nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "browser is required", Code: "missing_argument"})
		return
	}
	if *req.Browser < 0 || *req.Browser > protocol.PoolMaxSize {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: fmt.Sprintf("browser must be between 0 and %d", protocol.PoolMaxSize),
			Code:  "invalid_argument",
		})
		return
	}
	if err := s.store.SetSetting(r.Context(), poolBrowserSetting, strconv.Itoa(*req.Browser)); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.kickPool()
	st, err := s.poolStatus(r.Context(), false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}
