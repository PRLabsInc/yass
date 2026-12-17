package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func LoadOrCreateMasterKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("master key %s is corrupted (%d bytes, expected 32); refusing to overwrite", path, len(b))
		}
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master key %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func encryptSecret(key []byte, plaintext string) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

func decryptSecret(key, ciphertext []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(ciphertext) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

type DecryptedAccount struct {
	ID       string
	Provider string
	Label    string
	Secret   string
}

func (s *Store) SetAIAccount(ctx context.Context, masterKey []byte, id, provider, label, secret string) (*protocol.AIAccount, error) {
	enc, err := encryptSecret(masterKey, secret)
	if err != nil {
		return nil, fmt.Errorf("encrypt credential: %w", err)
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("replace ai account: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM ai_accounts WHERE provider = ?`, provider); err != nil {
		return nil, fmt.Errorf("replace ai account: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO ai_accounts (id, provider, label, credential_enc, enabled, created_at)
		VALUES (?, ?, ?, ?, 1, ?)`,
		id, provider, label, enc, now.Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("insert ai account: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("replace ai account: %w", err)
	}
	return &protocol.AIAccount{
		ID:        id,
		Provider:  provider,
		Label:     label,
		Enabled:   true,
		CreatedAt: now,
	}, nil
}

func (s *Store) ListAIAccounts(ctx context.Context) ([]protocol.AIAccount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, provider, label, enabled, created_at
		FROM ai_accounts
		ORDER BY provider ASC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]protocol.AIAccount, 0)
	for rows.Next() {
		var a protocol.AIAccount
		var enabledInt int
		var createdStr string
		if err := rows.Scan(&a.ID, &a.Provider, &a.Label, &enabledInt, &createdStr); err != nil {
			return nil, err
		}
		a.Enabled = enabledInt != 0
		a.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAIAccount(ctx context.Context, idOrProviderOrLabel string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM ai_accounts WHERE id = ? OR provider = ? OR label = ?`,
		idOrProviderOrLabel, idOrProviderOrLabel, idOrProviderOrLabel).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM ai_accounts WHERE id = ?`, id)
	return id, err
}

func (s *Store) ListDecryptedAccounts(ctx context.Context, masterKey []byte) ([]DecryptedAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, provider, label, credential_enc FROM ai_accounts ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecryptedAccount
	for rows.Next() {
		var a DecryptedAccount
		var enc []byte
		if err := rows.Scan(&a.ID, &a.Provider, &a.Label, &enc); err != nil {
			return nil, err
		}
		sec, err := decryptSecret(masterKey, enc)
		if err != nil {
			return nil, fmt.Errorf("decrypt account %s: %w", a.ID, err)
		}
		a.Secret = sec
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetProviderAccount(ctx context.Context, masterKey []byte, provider string) (*DecryptedAccount, error) {
	var a DecryptedAccount
	var enc []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, provider, label, credential_enc
		FROM ai_accounts
		WHERE provider = ? AND enabled = 1
		ORDER BY created_at DESC
		LIMIT 1`, provider).Scan(&a.ID, &a.Provider, &a.Label, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sec, err := decryptSecret(masterKey, enc)
	if err != nil {
		return nil, fmt.Errorf("decrypt account %s: %w", a.ID, err)
	}
	a.Secret = sec
	return &a, nil
}

func (s *Store) ValidateSandboxToken(ctx context.Context, token string) (string, bool) {
	if token == "" {
		return "", false
	}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM sandboxes WHERE proxy_token = ? AND proxy_token != '' AND status = 'running'`, token).Scan(&id)
	if err != nil {
		return "", false
	}
	return id, true
}
