package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type PooledSandbox struct {
	protocol.Sandbox
	PoolKey string
}

const sandboxColumns = `id, name, runtime, image, status, vcpus, memory_mb, work_dir, browser, network_policy, idle_timeout_sec, last_activity_at, metadata_json, created_at, updated_at`

func (s *Store) CreatePooledSandbox(ctx context.Context, sb *protocol.Sandbox, poolKey string) error {
	return s.insertSandbox(ctx, sb, 1, poolKey)
}

func (s *Store) ListPooledSandboxes(ctx context.Context) ([]PooledSandbox, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, pool_key
		FROM sandboxes
		WHERE pooled = 1
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	type ref struct{ id, key string }
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.id, &r.key); err != nil {
			_ = rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]PooledSandbox, 0, len(refs))
	for _, r := range refs {
		sb, err := scanSandbox(s.db.QueryRowContext(ctx, `SELECT `+sandboxColumns+` FROM sandboxes WHERE id = ? AND pooled = 1`, r.id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, PooledSandbox{Sandbox: sb, PoolKey: r.key})
	}
	return out, nil
}

func (s *Store) ClaimPooledSandbox(ctx context.Context, poolKey, name string, metadata map[string]string, idleTimeoutSec int, now time.Time) (*protocol.Sandbox, error) {
	metaBytes := []byte("{}")
	if metadata != nil {
		b, err := json.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		metaBytes = b
	}
	ts := now.UTC().Format(time.RFC3339Nano)
	row := s.db.QueryRowContext(ctx, `
		UPDATE sandboxes
		SET pooled = 0, pool_key = '', name = ?, metadata_json = ?, idle_timeout_sec = ?, created_at = ?, updated_at = ?, last_activity_at = ?
		WHERE id = (
			SELECT id FROM sandboxes
			WHERE pooled = 1 AND status = 'running' AND pool_key = ?
			ORDER BY created_at, id
			LIMIT 1
		)
		RETURNING `+sandboxColumns,
		name, string(metaBytes), idleTimeoutSec, ts, ts, ts, poolKey)
	sb, err := scanSandbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sb, nil
}

func (s *Store) RemovePooledSandbox(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sandboxes WHERE id = ? AND pooled = 1`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) MarkPooledSandboxReady(ctx context.Context, id string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE sandboxes SET status = 'running', updated_at = ? WHERE id = ? AND pooled = 1`, now, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
