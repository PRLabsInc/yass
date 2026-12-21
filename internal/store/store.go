package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

// Store manages persistent yassd state in embedded SQLite (WAL mode).
type Store struct {
	db        *sql.DB
	path      string
	keyMu     sync.RWMutex
	masterKey []byte
}

// Open opens (or creates) the SQLite database at dbPath and applies migrations.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}

	f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create db file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("create db file: %w", err)
	}
	if err := restrictDBFiles(dbPath); err != nil {
		return nil, err
	}

	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=secure_delete(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// SQLite works best with a single writer connection pool.
	db.SetMaxOpenConns(1)

	s := &Store{db: db, path: dbPath}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := restrictDBFiles(dbPath); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func restrictDBFiles(dbPath string) error {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("restrict db file permissions: %w", err)
		}
	}
	return nil
}

func (s *Store) SetMasterKey(masterKey []byte) error {
	if len(masterKey) != 32 {
		return fmt.Errorf("master key must be 32 bytes, got %d", len(masterKey))
	}
	key := append([]byte(nil), masterKey...)
	s.keyMu.Lock()
	s.masterKey = key
	s.keyMu.Unlock()

	migrated, err := s.encryptPlaintextWebhookSecrets(key)
	if err != nil {
		return err
	}
	if migrated > 0 {
		if _, err := s.db.Exec(`VACUUM`); err != nil {
			return fmt.Errorf("purge plaintext webhook secrets: %w", err)
		}
		if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return fmt.Errorf("purge plaintext webhook secrets: %w", err)
		}
	}
	return restrictDBFiles(s.path)
}

func (s *Store) encryptPlaintextWebhookSecrets(key []byte) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("migrate webhook secrets: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(`SELECT id, secret FROM webhooks WHERE secret != ''`)
	if err != nil {
		return 0, fmt.Errorf("migrate webhook secrets: %w", err)
	}
	type plainRow struct{ id, secret string }
	var pending []plainRow
	for rows.Next() {
		var r plainRow
		if err := rows.Scan(&r.id, &r.secret); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("migrate webhook secrets: %w", err)
		}
		pending = append(pending, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("migrate webhook secrets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("migrate webhook secrets: %w", err)
	}
	for _, r := range pending {
		enc, err := encryptSecret(key, r.secret)
		if err != nil {
			return 0, fmt.Errorf("encrypt webhook secret: %w", err)
		}
		if _, err := tx.Exec(`UPDATE webhooks SET secret = '', secret_enc = ? WHERE id = ?`, enc, r.id); err != nil {
			return 0, fmt.Errorf("migrate webhook secrets: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("migrate webhook secrets: %w", err)
	}
	return len(pending), nil
}

func (s *Store) currentMasterKey() []byte {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	return s.masterKey
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS sandboxes (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	runtime TEXT NOT NULL,
	image TEXT NOT NULL,
	status TEXT NOT NULL,
	vcpus INTEGER NOT NULL,
	memory_mb INTEGER NOT NULL,
	work_dir TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS snapshots (
	id TEXT PRIMARY KEY,
	sandbox_id TEXT NOT NULL,
	name TEXT NOT NULL UNIQUE,
	storage_ref TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS ai_accounts (
	id TEXT PRIMARY KEY,
	provider TEXT NOT NULL UNIQUE,
	label TEXT NOT NULL,
	credential_enc BLOB NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS webhooks (
	id TEXT PRIMARY KEY,
	url TEXT NOT NULL,
	secret TEXT NOT NULL DEFAULT '',
	events TEXT NOT NULL DEFAULT '*',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS secrets (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	placeholder TEXT NOT NULL UNIQUE,
	value_enc BLOB NOT NULL,
	allowed_hosts TEXT NOT NULL,
	created_at TEXT NOT NULL
);
`
	_, err := s.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if err := s.migratePlayback(); err != nil {
		return err
	}
	// Idempotent column migration for existing DBs
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN proxy_token TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN idle_timeout_sec INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN last_activity_at TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN browser INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN network_policy TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN pooled INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE sandboxes ADD COLUMN pool_key TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.Exec(`ALTER TABLE webhooks ADD COLUMN secret_enc BLOB`)
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("migrate settings table: %w", err)
	}
	// Migrate old snapshots table that had ON DELETE CASCADE so deleting a sandbox never deletes saved snapshots.
	var createSQL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='snapshots'`).Scan(&createSQL); err == nil {
		if len(createSQL) > 0 && containsCascade(createSQL) {
			_, _ = s.db.Exec(`
				CREATE TABLE snapshots_new (
					id TEXT PRIMARY KEY,
					sandbox_id TEXT NOT NULL,
					name TEXT NOT NULL UNIQUE,
					storage_ref TEXT NOT NULL,
					created_at TEXT NOT NULL
				);
				INSERT INTO snapshots_new SELECT id, sandbox_id, name, storage_ref, created_at FROM snapshots;
				DROP TABLE snapshots;
				ALTER TABLE snapshots_new RENAME TO snapshots;
			`)
		}
	}
	return s.migrateSnapshotNetworkPolicy()
}

func (s *Store) migrateSnapshotNetworkPolicy() error {
	_, _ = s.db.Exec(`ALTER TABLE snapshots ADD COLUMN network_policy TEXT NOT NULL DEFAULT ''`)
	if _, err := s.db.Exec(`
		UPDATE snapshots SET network_policy = (SELECT network_policy FROM sandboxes WHERE sandboxes.id = snapshots.sandbox_id)
		WHERE network_policy = '' AND sandbox_id IN (SELECT id FROM sandboxes)`); err != nil {
		return fmt.Errorf("migrate snapshot network policy: %w", err)
	}
	return nil
}

func containsCascade(s string) bool {
	for i := 0; i+7 <= len(s); i++ {
		if s[i:i+7] == "CASCADE" {
			return true
		}
	}
	return false
}

func (s *Store) CreateSandbox(ctx context.Context, sb *protocol.Sandbox) error {
	return s.insertSandbox(ctx, sb, 0, "")
}

func (s *Store) insertSandbox(ctx context.Context, sb *protocol.Sandbox, pooled int, poolKey string) error {
	metaBytes, err := json.Marshal(sb.Metadata)
	if err != nil {
		return err
	}
	if sb.Metadata == nil {
		metaBytes = []byte("{}")
	}

	lastAct := sb.LastActivityAt
	if lastAct.IsZero() {
		lastAct = sb.CreatedAt
	}
	browserInt := 0
	if sb.Browser {
		browserInt = 1
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO sandboxes (id, name, runtime, image, status, vcpus, memory_mb, work_dir, proxy_token, browser, network_policy, idle_timeout_sec, last_activity_at, metadata_json, created_at, updated_at, pooled, pool_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sb.ID, sb.Name, sb.Runtime, sb.Image, sb.Status, sb.VCPUs, sb.MemoryMB, sb.WorkDir, sb.ProxyToken,
		browserInt, sb.NetworkPolicy, sb.IdleTimeoutSec, lastAct.UTC().Format(time.RFC3339Nano),
		string(metaBytes), sb.CreatedAt.UTC().Format(time.RFC3339Nano), sb.UpdatedAt.UTC().Format(time.RFC3339Nano),
		pooled, poolKey,
	)
	if err != nil {
		return fmt.Errorf("insert sandbox: %w", err)
	}
	return nil
}

func (s *Store) ListSandboxes(ctx context.Context) ([]protocol.Sandbox, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, runtime, image, status, vcpus, memory_mb, work_dir, browser, network_policy, idle_timeout_sec, last_activity_at, metadata_json, created_at, updated_at
		FROM sandboxes
		WHERE pooled = 0
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.Sandbox, 0)
	for rows.Next() {
		sb, err := scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sb)
	}
	return out, rows.Err()
}

func (s *Store) GetSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, runtime, image, status, vcpus, memory_mb, work_dir, browser, network_policy, idle_timeout_sec, last_activity_at, metadata_json, created_at, updated_at
		FROM sandboxes
		WHERE (id = ? OR name = ?) AND pooled = 0`, idOrName, idOrName)

	sb, err := scanSandbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sb, nil
}

func (s *Store) DeleteSandbox(ctx context.Context, idOrName string) (string, error) {
	sb, err := s.GetSandbox(ctx, idOrName)
	if err != nil {
		return "", err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM sandboxes WHERE id = ?`, sb.ID)
	if err != nil {
		return "", err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return "", ErrNotFound
	}
	return sb.ID, nil
}

func (s *Store) UpdateSandboxStatus(ctx context.Context, id, status string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		UPDATE sandboxes SET status = ?, updated_at = ? WHERE id = ?`,
		status, now, id)
	return err
}

func (s *Store) TouchSandboxActivity(ctx context.Context, id string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		UPDATE sandboxes SET last_activity_at = ?, updated_at = ? WHERE id = ?`,
		now, now, id)
	return err
}

func (s *Store) ListIdleSandboxes(ctx context.Context, now time.Time) ([]protocol.Sandbox, error) {
	all, err := s.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	var idle []protocol.Sandbox
	for _, sb := range all {
		if sb.Status != "running" || sb.IdleTimeoutSec <= 0 {
			continue
		}
		ref := sb.LastActivityAt
		if ref.IsZero() {
			ref = sb.UpdatedAt
		}
		if now.Sub(ref) >= time.Duration(sb.IdleTimeoutSec)*time.Second {
			idle = append(idle, sb)
		}
	}
	return idle, nil
}

func (s *Store) CreateSnapshot(ctx context.Context, snap *protocol.Snapshot) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO snapshots (id, sandbox_id, name, storage_ref, network_policy, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.SandboxID, snap.Name, snap.StorageRef, snap.NetworkPolicy, snap.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

func (s *Store) GetSnapshot(ctx context.Context, idOrName string) (*protocol.Snapshot, error) {
	var snap protocol.Snapshot
	var createdStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, sandbox_id, name, storage_ref, network_policy, created_at
		FROM snapshots WHERE id = ? OR name = ?`, idOrName, idOrName).
		Scan(&snap.ID, &snap.SandboxID, &snap.Name, &snap.StorageRef, &snap.NetworkPolicy, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	snap.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	return &snap, nil
}

// DeleteSnapshot removes a snapshot record by ID or name and returns it.
func (s *Store) DeleteSnapshot(ctx context.Context, idOrName string) (*protocol.Snapshot, error) {
	snap, err := s.GetSnapshot(ctx, idOrName)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ?`, snap.ID); err != nil {
		return nil, fmt.Errorf("delete snapshot: %w", err)
	}
	return snap, nil
}

func (s *Store) ListSnapshots(ctx context.Context) ([]protocol.Snapshot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sandbox_id, name, storage_ref, network_policy, created_at
		FROM snapshots ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.Snapshot, 0)
	for rows.Next() {
		var snap protocol.Snapshot
		var createdStr string
		if err := rows.Scan(&snap.ID, &snap.SandboxID, &snap.Name, &snap.StorageRef, &snap.NetworkPolicy, &createdStr); err != nil {
			return nil, err
		}
		snap.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, snap)
	}
	return out, rows.Err()
}

func (s *Store) AddWebhook(ctx context.Context, id, url, secret, events string) (*protocol.Webhook, error) {
	if events == "" {
		events = "*"
	}
	now := time.Now().UTC()
	plain := secret
	var enc []byte
	if key := s.currentMasterKey(); key != nil && secret != "" {
		sealed, err := encryptSecret(key, secret)
		if err != nil {
			return nil, fmt.Errorf("encrypt webhook secret: %w", err)
		}
		plain = ""
		enc = sealed
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO webhooks (id, url, secret, secret_enc, events, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, url, plain, enc, events, now.Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	return &protocol.Webhook{ID: id, URL: url, Events: events, CreatedAt: now}, nil
}

func (s *Store) ListWebhooks(ctx context.Context) ([]protocol.Webhook, []string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, url, secret, secret_enc, events, created_at FROM webhooks ORDER BY created_at DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	key := s.currentMasterKey()
	var list []protocol.Webhook
	var secrets []string
	for rows.Next() {
		var w protocol.Webhook
		var sec, createdStr string
		var enc []byte
		if err := rows.Scan(&w.ID, &w.URL, &sec, &enc, &w.Events, &createdStr); err != nil {
			return nil, nil, err
		}
		unreadable := false
		if len(enc) > 0 {
			sec = ""
			unreadable = key == nil
			if key != nil {
				plain, derr := decryptSecret(key, enc)
				unreadable = derr != nil
				sec = plain
			}
		}
		w.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		list = append(list, w)
		if unreadable {
			sec = UnreadableWebhookSecret
		}
		secrets = append(secrets, sec)
	}
	return list, secrets, rows.Err()
}

const UnreadableWebhookSecret = "\x00unreadable"

func (s *Store) DeleteWebhook(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SandboxCounts(ctx context.Context) (active int, total int, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END), 0),
			COUNT(*)
		FROM sandboxes
		WHERE pooled = 0`).Scan(&active, &total)
	return active, total, err
}

type scanner interface {
	Scan(dest ...any) error
}

func scanSandbox(sc scanner) (protocol.Sandbox, error) {
	var sb protocol.Sandbox
	var browserInt int
	var metaJSON, lastActStr, createdStr, updatedStr string
	err := sc.Scan(
		&sb.ID, &sb.Name, &sb.Runtime, &sb.Image, &sb.Status,
		&sb.VCPUs, &sb.MemoryMB, &sb.WorkDir, &browserInt, &sb.NetworkPolicy, &sb.IdleTimeoutSec, &lastActStr, &metaJSON, &createdStr, &updatedStr,
	)
	if err != nil {
		return sb, err
	}
	sb.Browser = browserInt != 0
	if metaJSON != "" && metaJSON != "{}" {
		_ = json.Unmarshal([]byte(metaJSON), &sb.Metadata)
	}
	sb.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	sb.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	if lastActStr != "" {
		sb.LastActivityAt, _ = time.Parse(time.RFC3339Nano, lastActStr)
	}
	return sb, nil
}
