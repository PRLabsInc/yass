package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func (s *Store) AddPlaybackFork(ctx context.Context, forkID string, from protocol.PlaybackFork) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO playback_forks (fork_id, source_id, source_name, checkpoint, step, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (fork_id) DO NOTHING`,
		forkID, from.SandboxID, from.Name, from.Checkpoint, from.Step, from.At.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("insert playback fork: %w", err)
	}
	return nil
}

func (s *Store) GetPlaybackForkSource(ctx context.Context, forkID string) (*protocol.PlaybackFork, error) {
	var f protocol.PlaybackFork
	var at string
	err := s.db.QueryRowContext(ctx, `
		SELECT f.source_id, COALESCE(sb.name, f.source_name), f.checkpoint, f.step, f.at
		FROM playback_forks f LEFT JOIN sandboxes sb ON sb.id = f.source_id
		WHERE f.fork_id = ?`, forkID).Scan(&f.SandboxID, &f.Name, &f.Checkpoint, &f.Step, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.At, _ = time.Parse(time.RFC3339Nano, at)
	return &f, nil
}

func (s *Store) ListPlaybackForks(ctx context.Context, sourceID string) ([]protocol.PlaybackFork, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.fork_id, sb.name, f.checkpoint, f.step, f.at
		FROM playback_forks f JOIN sandboxes sb ON sb.id = f.fork_id
		WHERE f.source_id = ? ORDER BY f.at, f.fork_id`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.PlaybackFork, 0)
	for rows.Next() {
		var f protocol.PlaybackFork
		var at string
		if err := rows.Scan(&f.SandboxID, &f.Name, &f.Checkpoint, &f.Step, &at); err != nil {
			return nil, err
		}
		f.At, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, f)
	}
	return out, rows.Err()
}
