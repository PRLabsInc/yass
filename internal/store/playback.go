package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

var ErrAmbiguous = errors.New("ambiguous")

type PlaybackCheckpoint struct {
	protocol.PlaybackCheckpoint
	Parent string
}

type PlaybackState struct {
	Known        bool
	FileStates   bool
	Reason       string
	Baseline     string
	Head         string
	Files        []protocol.PlaybackFile
	FilesOmitted int
}

type PlaybackStats struct {
	Steps       int
	FailedSteps int
	FirstAt     time.Time
	LastAt      time.Time
}

func (s *Store) migratePlayback() error {
	const schema = `
CREATE TABLE IF NOT EXISTS playback_steps (
	sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL,
	started_at TEXT NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	command TEXT NOT NULL,
	exit_code INTEGER NOT NULL DEFAULT -1,
	status TEXT NOT NULL,
	stdout TEXT NOT NULL DEFAULT '',
	stderr TEXT NOT NULL DEFAULT '',
	truncated INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (sandbox_id, seq)
);

CREATE TABLE IF NOT EXISTS playback_checkpoints (
	sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
	ord INTEGER NOT NULL,
	id TEXT NOT NULL,
	parent TEXT NOT NULL DEFAULT '',
	step INTEGER NOT NULL,
	kind TEXT NOT NULL,
	at TEXT NOT NULL,
	files_json TEXT NOT NULL DEFAULT '[]',
	files_omitted INTEGER NOT NULL DEFAULT 0,
	concurrent_json TEXT NOT NULL DEFAULT '[]',
	PRIMARY KEY (sandbox_id, ord)
);

CREATE TABLE IF NOT EXISTS playback_proposals (
	sandbox_id TEXT NOT NULL REFERENCES sandboxes(id) ON DELETE CASCADE,
	id TEXT NOT NULL,
	at TEXT NOT NULL,
	after_step INTEGER NOT NULL DEFAULT 0,
	tool TEXT NOT NULL DEFAULT '',
	command TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (sandbox_id, id)
);

CREATE TABLE IF NOT EXISTS playback_forks (
	fork_id TEXT PRIMARY KEY REFERENCES sandboxes(id) ON DELETE CASCADE,
	source_id TEXT NOT NULL,
	source_name TEXT NOT NULL,
	checkpoint TEXT NOT NULL,
	step INTEGER NOT NULL,
	at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS playback_forks_source ON playback_forks (source_id);

CREATE TABLE IF NOT EXISTS playback_state (
	sandbox_id TEXT PRIMARY KEY REFERENCES sandboxes(id) ON DELETE CASCADE,
	file_states INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	baseline TEXT NOT NULL DEFAULT '',
	head TEXT NOT NULL DEFAULT '',
	files_json TEXT NOT NULL DEFAULT '[]',
	files_omitted INTEGER NOT NULL DEFAULT 0
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate playback schema: %w", err)
	}
	return nil
}

func (s *Store) BeginPlaybackStep(ctx context.Context, sandboxID, command string, startedAt time.Time) (int, error) {
	var seq int
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO playback_steps (sandbox_id, seq, started_at, command, status)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ? FROM playback_steps WHERE sandbox_id = ?
		RETURNING seq`,
		sandboxID, startedAt.UTC().Format(time.RFC3339Nano), command, protocol.PlaybackStatusRunning, sandboxID,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("insert playback step: %w", err)
	}
	return seq, nil
}

func (s *Store) FinishPlaybackStep(ctx context.Context, sandboxID string, step protocol.PlaybackStep) error {
	truncated := 0
	if step.Truncated {
		truncated = 1
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE playback_steps
		SET duration_ms = ?, exit_code = ?, status = ?, stdout = ?, stderr = ?, truncated = ?, error = ?
		WHERE sandbox_id = ? AND seq = ?`,
		step.DurationMS, step.ExitCode, step.Status, step.Stdout, step.Stderr, truncated, step.Error, sandboxID, step.Seq)
	return err
}

func (s *Store) CutUnfinishedPlaybackSteps(ctx context.Context, sandboxID, reason string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE playback_steps SET status = ?, exit_code = -1, error = ?
		WHERE sandbox_id = ? AND status = ?`,
		protocol.PlaybackStatusCut, reason, sandboxID, protocol.PlaybackStatusRunning)
	return err
}

func (s *Store) ListPlaybackSteps(ctx context.Context, sandboxID string, from, limit int, output bool) ([]protocol.PlaybackStep, error) {
	columns := `seq, started_at, duration_ms, command, exit_code, status, '', '', truncated, error`
	if output {
		columns = `seq, started_at, duration_ms, command, exit_code, status, stdout, stderr, truncated, error`
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+columns+`
		FROM playback_steps WHERE sandbox_id = ? AND seq >= ?
		ORDER BY seq LIMIT ?`, sandboxID, from, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.PlaybackStep, 0)
	for rows.Next() {
		var st protocol.PlaybackStep
		var startedStr string
		var truncated int
		if err := rows.Scan(&st.Seq, &startedStr, &st.DurationMS, &st.Command, &st.ExitCode, &st.Status, &st.Stdout, &st.Stderr, &truncated, &st.Error); err != nil {
			return nil, err
		}
		st.StartedAt, _ = time.Parse(time.RFC3339Nano, startedStr)
		st.Truncated = truncated != 0
		st.Checkpoints = []protocol.PlaybackCheckpoint{}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) PlaybackStats(ctx context.Context, sandboxID string) (PlaybackStats, error) {
	var stats PlaybackStats
	var first, last sql.NullString
	var lastDuration sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN status IN (?, ?, ?) THEN 1 ELSE 0 END), 0),
			MIN(started_at),
			(SELECT started_at FROM playback_steps WHERE sandbox_id = ? ORDER BY seq DESC LIMIT 1),
			(SELECT duration_ms FROM playback_steps WHERE sandbox_id = ? ORDER BY seq DESC LIMIT 1)
		FROM playback_steps WHERE sandbox_id = ?`,
		protocol.PlaybackStatusFailed, protocol.PlaybackStatusError, protocol.PlaybackStatusCut,
		sandboxID, sandboxID, sandboxID,
	).Scan(&stats.Steps, &stats.FailedSteps, &first, &last, &lastDuration)
	if err != nil {
		return stats, err
	}
	if first.Valid {
		stats.FirstAt, _ = time.Parse(time.RFC3339Nano, first.String)
	}
	if last.Valid {
		stats.LastAt, _ = time.Parse(time.RFC3339Nano, last.String)
		stats.LastAt = stats.LastAt.Add(time.Duration(lastDuration.Int64) * time.Millisecond)
	}
	return stats, nil
}

func (s *Store) AddPlaybackCheckpoint(ctx context.Context, sandboxID string, cp PlaybackCheckpoint) error {
	files := cp.Files
	if files == nil {
		files = []protocol.PlaybackFile{}
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return err
	}
	concurrent := cp.ConcurrentSteps
	if concurrent == nil {
		concurrent = []int{}
	}
	concurrentJSON, err := json.Marshal(concurrent)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO playback_checkpoints (sandbox_id, ord, id, parent, step, kind, at, files_json, files_omitted, concurrent_json)
		SELECT ?, COALESCE(MAX(ord), 0) + 1, ?, ?, ?, ?, ?, ?, ?, ? FROM playback_checkpoints WHERE sandbox_id = ?`,
		sandboxID, cp.ID, cp.Parent, cp.Step, cp.Kind, cp.At.UTC().Format(time.RFC3339Nano),
		string(filesJSON), cp.FilesOmitted, string(concurrentJSON), sandboxID)
	if err != nil {
		return fmt.Errorf("insert playback checkpoint: %w", err)
	}
	return nil
}

func (s *Store) ListPlaybackCheckpoints(ctx context.Context, sandboxID string) ([]PlaybackCheckpoint, error) {
	return s.queryPlaybackCheckpoints(ctx, `sandbox_id = ? ORDER BY ord`, sandboxID)
}

func (s *Store) FindPlaybackCheckpoint(ctx context.Context, sandboxID, idOrPrefix string) (*PlaybackCheckpoint, error) {
	list, err := s.queryPlaybackCheckpoints(ctx, `sandbox_id = ? AND substr(id, 1, ?) = ? ORDER BY ord`, sandboxID, len(idOrPrefix), idOrPrefix)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	for _, cp := range list[1:] {
		if cp.ID != list[0].ID {
			return nil, ErrAmbiguous
		}
	}
	return &list[len(list)-1], nil
}

func (s *Store) queryPlaybackCheckpoints(ctx context.Context, where string, args ...any) ([]PlaybackCheckpoint, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, parent, step, kind, at, files_json, files_omitted, concurrent_json
		FROM playback_checkpoints WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PlaybackCheckpoint, 0)
	for rows.Next() {
		var cp PlaybackCheckpoint
		var atStr, filesJSON, concurrentJSON string
		if err := rows.Scan(&cp.ID, &cp.Parent, &cp.Step, &cp.Kind, &atStr, &filesJSON, &cp.FilesOmitted, &concurrentJSON); err != nil {
			return nil, err
		}
		cp.At, _ = time.Parse(time.RFC3339Nano, atStr)
		_ = json.Unmarshal([]byte(filesJSON), &cp.Files)
		if cp.Files == nil {
			cp.Files = []protocol.PlaybackFile{}
		}
		_ = json.Unmarshal([]byte(concurrentJSON), &cp.ConcurrentSteps)
		if len(cp.ConcurrentSteps) == 0 {
			cp.ConcurrentSteps = nil
		}
		out = append(out, cp)
	}
	return out, rows.Err()
}

func (s *Store) SetPlaybackState(ctx context.Context, sandboxID string, st PlaybackState) error {
	files := st.Files
	if files == nil {
		files = []protocol.PlaybackFile{}
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return err
	}
	fileStates := 0
	if st.FileStates {
		fileStates = 1
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO playback_state (sandbox_id, file_states, reason, baseline, head, files_json, files_omitted)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sandbox_id) DO UPDATE SET
			file_states = excluded.file_states,
			reason = excluded.reason,
			baseline = excluded.baseline,
			head = excluded.head,
			files_json = excluded.files_json,
			files_omitted = excluded.files_omitted`,
		sandboxID, fileStates, st.Reason, st.Baseline, st.Head, string(filesJSON), st.FilesOmitted)
	return err
}

func (s *Store) GetPlaybackState(ctx context.Context, sandboxID string) (PlaybackState, error) {
	var st PlaybackState
	var fileStates int
	var filesJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT file_states, reason, baseline, head, files_json, files_omitted
		FROM playback_state WHERE sandbox_id = ?`, sandboxID,
	).Scan(&fileStates, &st.Reason, &st.Baseline, &st.Head, &filesJSON, &st.FilesOmitted)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackState{}, nil
	}
	if err != nil {
		return st, err
	}
	st.Known = true
	st.FileStates = fileStates != 0
	_ = json.Unmarshal([]byte(filesJSON), &st.Files)
	return st, nil
}
