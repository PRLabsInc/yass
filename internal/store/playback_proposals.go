package store

import (
	"context"
	"fmt"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	proposalStateProposed = "proposed"
	proposalStateRan      = "ran"
	proposalStateBlocked  = "blocked"
)

func (s *Store) AddPlaybackProposal(ctx context.Context, sandboxID string, p protocol.PlaybackProposal) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO playback_proposals (sandbox_id, id, at, after_step, tool, command, source, state)
		SELECT ?, ?, ?, COALESCE((SELECT MAX(seq) FROM playback_steps WHERE sandbox_id = ?), 0), ?, ?, ?, ?
		ON CONFLICT (sandbox_id, id) DO NOTHING`,
		sandboxID, p.ID, p.At.UTC().Format(time.RFC3339Nano), sandboxID, p.Tool, p.Command, p.Source, proposalStateProposed)
	if err != nil {
		return fmt.Errorf("insert playback proposal: %w", err)
	}
	return nil
}

func (s *Store) MarkPlaybackProposalRan(ctx context.Context, sandboxID, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE playback_proposals SET state = ? WHERE sandbox_id = ? AND id = ?`, proposalStateRan, sandboxID, id)
	return err
}

func (s *Store) MarkPlaybackProposalBlocked(ctx context.Context, sandboxID, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE playback_proposals SET state = ?, reason = ? WHERE sandbox_id = ? AND id = ? AND state = ?`,
		proposalStateBlocked, reason, sandboxID, id, proposalStateProposed)
	return err
}

func (s *Store) MatchPlaybackProposal(ctx context.Context, sandboxID, command string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE playback_proposals SET state = ?
		WHERE sandbox_id = ? AND id = (
			SELECT id FROM playback_proposals
			WHERE sandbox_id = ? AND state = ? AND command = ?
			ORDER BY at DESC, id DESC LIMIT 1)`,
		proposalStateRan, sandboxID, sandboxID, proposalStateProposed, command)
	return err
}

func (s *Store) ListPlaybackProposals(ctx context.Context, sandboxID string, limit int) ([]protocol.PlaybackProposal, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, at, after_step, tool, command, source, state, reason
		FROM playback_proposals WHERE sandbox_id = ? AND state != ?
		ORDER BY at, id LIMIT ?`, sandboxID, proposalStateRan, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.PlaybackProposal, 0)
	for rows.Next() {
		var p protocol.PlaybackProposal
		var at, state string
		if err := rows.Scan(&p.ID, &at, &p.AfterStep, &p.Tool, &p.Command, &p.Source, &state, &p.Reason); err != nil {
			return nil, err
		}
		p.At, _ = time.Parse(time.RFC3339Nano, at)
		p.Status = protocol.PlaybackProposalNotRun
		if state == proposalStateBlocked {
			p.Status = protocol.PlaybackProposalBlocked
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
