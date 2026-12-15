package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
)

const maxCopyBytes = 4 << 30

func isFileCopyUpload(r *http.Request) bool {
	return r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/") && strings.HasSuffix(r.URL.Path, "/files")
}

type countingReader struct {
	r     io.Reader
	n     int64
	limit int64
	over  bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n >= c.limit {
		c.over = true
		return 0, fmt.Errorf("the upload is larger than %d bytes", c.limit)
	}
	if rest := c.limit - c.n; int64(len(p)) > rest {
		p = p[:rest]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type lazyWriter struct {
	w       http.ResponseWriter
	started bool
	n       int64
}

func (l *lazyWriter) Write(p []byte) (int, error) {
	if !l.started {
		l.started = true
		l.w.Header().Set("Content-Type", "application/gzip")
		l.w.WriteHeader(http.StatusOK)
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

func (s *Server) sandboxForFiles(w http.ResponseWriter, r *http.Request) (*protocol.Sandbox, runtime.FileCopier, string, bool) {
	sb, err := s.store.GetSandbox(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return nil, nil, "", false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return nil, nil, "", false
	}
	path := r.URL.Query().Get("path")
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\n\x00") {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "path must be an absolute path in the sandbox", Code: "bad_path"})
		return nil, nil, "", false
	}
	copier, ok := s.backend.(runtime.FileCopier)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, protocol.ErrorResponse{
			Error: fmt.Sprintf("copying files is not supported on the %s runtime", s.backend.Name()),
			Code:  "not_supported",
		})
		return nil, nil, "", false
	}
	if sb.Status == "paused" {
		if err := s.wakeSandbox(r.Context(), sb); err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return nil, nil, "", false
		}
	} else if sb.Status != "running" {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("sandbox %s is %s (must be running)", sb.Name, sb.Status),
			Code:  "not_running",
		})
		return nil, nil, "", false
	}
	return sb, copier, path, true
}

func (s *Server) handlePutFiles(w http.ResponseWriter, r *http.Request) {
	sb, copier, dir, ok := s.sandboxForFiles(w, r)
	if !ok {
		return
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	body := &countingReader{r: r.Body, limit: maxCopyBytes}
	_, err := s.playbackRun(r.Context(), sb, "yass cp → "+dir, func(ctx context.Context) (*protocol.ExecResponse, error) {
		if err := copier.CopyIn(ctx, sb.ID, dir, body); err != nil {
			return nil, err
		}
		return &protocol.ExecResponse{Stdout: fmt.Sprintf("copied %d bytes (compressed) into %s\n", body.n, dir)}, nil
	})
	if body.over {
		w.Header().Set("Connection", "close")
		writeJSON(w, http.StatusRequestEntityTooLarge, protocol.ErrorResponse{
			Error: fmt.Sprintf("the upload is larger than %d bytes", int64(maxCopyBytes)),
			Code:  "body_too_large",
		})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	s.publish(protocol.Event{
		ID:        uuid.NewString(),
		Type:      "sandbox.files.copied_in",
		SandboxID: sb.ID,
		Message:   fmt.Sprintf("copied files into %s:%s", sb.Name, dir),
		Timestamp: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, protocol.CopyResult{Path: dir, Bytes: body.n})
}

func (s *Server) handleGetFiles(w http.ResponseWriter, r *http.Request) {
	sb, copier, path, ok := s.sandboxForFiles(w, r)
	if !ok {
		return
	}
	_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
	out := &lazyWriter{w: w}
	err := copier.CopyOut(r.Context(), sb.ID, path, out)
	if err == nil {
		if !out.started {
			_, _ = out.Write(nil)
		}
		_ = s.store.TouchSandboxActivity(r.Context(), sb.ID)
		return
	}
	if out.started {
		s.logger.Warn("files: copy out failed mid-stream", "sandbox", sb.ID, "path", path, "err", err)
		panic(http.ErrAbortHandler)
	}
	if errors.Is(err, runtime.ErrPathNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: fmt.Sprintf("%s does not exist in sandbox %s", path, sb.Name), Code: "path_not_found"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
}
