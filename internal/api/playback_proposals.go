package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const playbackMaxProposalBody = 256 * 1024

func (s *Server) handlePlaybackProposal(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.playbackSandbox(w, r)
	if !ok {
		return
	}
	var req protocol.PlaybackProposalRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, playbackMaxProposalBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "the body is not a proposal: " + err.Error(), Code: "invalid_argument"})
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" || len(req.ID) > 200 {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "id is required and is at most 200 characters", Code: "invalid_argument"})
		return
	}
	if s.playback.settings().off {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ctx := r.Context()
	var err error
	switch req.Event {
	case protocol.PlaybackEventProposed:
		if strings.TrimSpace(req.Command) == "" {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "command is required for a proposed action", Code: "invalid_argument"})
			return
		}
		command, _ := playbackCapOutput(req.Command)
		err = s.store.AddPlaybackProposal(ctx, sb.ID, protocol.PlaybackProposal{
			ID:      req.ID,
			At:      time.Now().UTC(),
			Tool:    playbackClip(req.Tool, 200),
			Command: command,
			Source:  playbackClip(req.Source, 60),
		})
	case protocol.PlaybackEventRan:
		err = s.store.MarkPlaybackProposalRan(ctx, sb.ID, req.ID)
	case protocol.PlaybackEventBlocked:
		err = s.store.MarkPlaybackProposalBlocked(ctx, sb.ID, req.ID, playbackClip(req.Reason, 500))
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "event must be proposed, ran or blocked", Code: "invalid_argument"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
