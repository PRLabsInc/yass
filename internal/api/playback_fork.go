package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

func PlaybackRestoreScript(gitDir, workDir, checkpoint string) string {
	return playbackPrelude(gitDir, workDir) + `cp=` + playbackShellQuote(checkpoint) + `
full=$(g rev-parse -q --verify "$cp^{commit}" 2>/dev/null) || { echo "$M error that file state is not in this sandbox"; exit 0; }
g read-tree --reset -u "$full" >/dev/null 2>&1 || { echo "$M error could not put the files back"; exit 0; }
g update-ref HEAD "$full" >/dev/null 2>&1 || { echo "$M error could not record the restored file state"; exit 0; }
echo "$M restored $full"
`
}

func (s *Server) handlePlaybackFork(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.playbackSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.PlaybackForkRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "the request body is not valid JSON", Code: "invalid_argument"})
		return
	}
	cp, status, bad := s.playbackForkPoint(r.Context(), sb, req)
	if cp == nil {
		writeJSON(w, status, bad)
		return
	}
	forked, status, bad := s.forkSandbox(r.Context(), sb.ID, protocol.ForkSandboxRequest{Name: req.Name})
	if forked == nil {
		writeJSON(w, status, bad)
		return
	}
	if err := s.playbackRestore(r.Context(), forked, cp.ID); err != nil {
		s.playbackDropFork(forked)
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: fmt.Sprintf("the fork was removed because its files could not be put back to step %d: %v", cp.Step, err), Code: "playback_failed"})
		return
	}
	if err := s.store.AddPlaybackFork(r.Context(), forked.ID, protocol.PlaybackFork{SandboxID: sb.ID, Name: sb.Name, Checkpoint: cp.ID, Step: cp.Step, At: time.Now().UTC()}); err != nil {
		s.logger.Warn("playback: could not record where a fork came from", "sandbox", forked.ID, "err", err)
	}
	writeJSON(w, http.StatusCreated, protocol.PlaybackForkResponse{
		Sandbox:    *forked,
		Source:     sb.Name,
		Checkpoint: cp.ID,
		Step:       cp.Step,
		Restored:   protocol.PlaybackForkRestored,
		NotChanged: protocol.PlaybackForkNotChanged,
	})
}

func (s *Server) playbackForkPoint(ctx context.Context, sb *protocol.Sandbox, req protocol.PlaybackForkRequest) (*store.PlaybackCheckpoint, int, protocol.ErrorResponse) {
	if req.Checkpoint != "" {
		if !playbackHashRe.MatchString(req.Checkpoint) {
			return nil, http.StatusBadRequest, protocol.ErrorResponse{Error: "checkpoint must be a hex id of 7 to 64 characters", Code: "invalid_argument"}
		}
		cp, err := s.store.FindPlaybackCheckpoint(ctx, sb.ID, req.Checkpoint)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil, http.StatusNotFound, protocol.ErrorResponse{Error: "checkpoint not found in this sandbox", Code: "not_found"}
		case errors.Is(err, store.ErrAmbiguous):
			return nil, http.StatusBadRequest, protocol.ErrorResponse{Error: "checkpoint id matches more than one checkpoint: use more characters", Code: "invalid_argument"}
		case err != nil:
			return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
		}
		return cp, 0, protocol.ErrorResponse{}
	}
	if req.Step < 0 {
		return nil, http.StatusBadRequest, protocol.ErrorResponse{Error: "step must be 0 or more", Code: "invalid_argument"}
	}
	all, err := s.store.ListPlaybackCheckpoints(ctx, sb.ID)
	if err != nil {
		return nil, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
	}
	var pick *store.PlaybackCheckpoint
	for i := range all {
		if all[i].Step > req.Step {
			continue
		}
		if pick == nil || all[i].Step > pick.Step || (all[i].Step == pick.Step && !all[i].At.Before(pick.At)) {
			pick = &all[i]
		}
	}
	if pick == nil {
		return nil, http.StatusConflict, protocol.ErrorResponse{Error: fmt.Sprintf("sandbox %s has no file state saved at or before step %d", sb.Name, req.Step), Code: "no_file_states"}
	}
	return pick, 0, protocol.ErrorResponse{}
}

func (s *Server) playbackRestore(ctx context.Context, forked *protocol.Sandbox, checkpoint string) error {
	cfg := s.playback.settings()
	box := s.playbackBox(ctx, forked.ID)
	box.work.Lock()
	defer box.work.Unlock()
	workDir := s.playbackWorkDir(cfg, forked)
	_, _ = s.backend.Exec(ctx, forked.ID, protocol.ExecRequest{Command: PlaybackCheckpointScript(cfg.gitDir, workDir, ""), TimeoutSeconds: 120})
	res, err := s.backend.Exec(ctx, forked.ID, protocol.ExecRequest{Command: PlaybackRestoreScript(cfg.gitDir, workDir, checkpoint), TimeoutSeconds: 120})
	if err != nil {
		return err
	}
	verb, fields, _, ok := playbackSplit(res.Stdout)
	switch {
	case !ok:
		return errors.New("the fork did not answer")
	case verb == "restored":
		return nil
	case verb == "nogit":
		return errors.New(playbackNoGitReason)
	case verb == "error":
		return errors.New(strings.Join(fields, " "))
	}
	return errors.New("the fork gave an unreadable answer")
}

func (s *Server) playbackDropFork(forked *protocol.Sandbox) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = s.backend.Delete(ctx, forked.ID)
	_, _ = s.store.DeleteSandbox(ctx, forked.ID)
	s.browserTools.forget(forked.ID)
	s.playback.forget(forked.ID)
}
