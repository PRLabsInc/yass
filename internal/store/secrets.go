package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type DecryptedSecret struct {
	ID           string
	Name         string
	Placeholder  string
	Value        string
	AllowedHosts []string
}

func ValidateSecretName(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func NormalizeAllowedHosts(hosts []string) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range hosts {
		for _, part := range strings.Split(raw, ",") {
			h := normalizeHostName(part)
			if h == "" {
				if strings.TrimSpace(part) == "" {
					continue
				}
				return nil, fmt.Errorf("invalid allowed host %q", strings.TrimSpace(part))
			}
			if strings.ContainsAny(h, "/@: ") {
				return nil, fmt.Errorf("invalid allowed host %q", h)
			}
			if err := validateHostPattern(h); err != nil {
				return nil, err
			}
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("at least one allowed host is required")
	}
	return out, nil
}

func normalizeHostName(h string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(h)), ".")
}

var genericSecondLevelLabels = map[string]bool{
	"ac": true, "co": true, "com": true, "edu": true, "go": true, "gob": true,
	"gov": true, "govt": true, "gv": true, "ltd": true, "mil": true, "ne": true,
	"net": true, "nom": true, "or": true, "org": true, "plc": true, "sch": true,
}

var sharedHostingSuffixes = map[string]bool{
	"amazonaws.com": true, "appspot.com": true, "azureedge.net": true,
	"azurewebsites.net": true, "blogspot.com": true, "cloudapp.net": true,
	"cloudfront.net": true, "cloudfunctions.net": true, "deno.dev": true,
	"elasticbeanstalk.com": true, "firebaseapp.com": true, "fly.dev": true,
	"github.io": true, "githubusercontent.com": true, "gitlab.io": true,
	"glitch.me": true, "herokuapp.com": true, "myshopify.com": true,
	"netlify.app": true, "ngrok-free.app": true, "ngrok.app": true,
	"ngrok.io": true, "onrender.com": true, "pages.dev": true, "r2.dev": true,
	"railway.app": true, "repl.co": true, "replit.app": true, "run.app": true,
	"supabase.co": true, "surge.sh": true, "trycloudflare.com": true,
	"vercel.app": true, "web.app": true, "windows.net": true,
	"wordpress.com": true, "workers.dev": true,
}

func isPublicSuffixLike(domain string) bool {
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return true
	}
	if sharedHostingSuffixes[domain] {
		return true
	}
	return len(labels) == 2 && len(labels[1]) == 2 && genericSecondLevelLabels[labels[0]]
}

func validateHostPattern(h string) error {
	base := h
	wildcard := strings.HasPrefix(h, "*.")
	if wildcard {
		base = h[2:]
	}
	if base == "" || strings.Contains(base, "*") {
		return fmt.Errorf("invalid allowed host %q (a wildcard is only allowed as a leading \"*.\")", h)
	}
	if !wildcard {
		return nil
	}
	for _, label := range strings.Split(base, ".") {
		if label == "" {
			return fmt.Errorf("invalid allowed host %q", h)
		}
	}
	if isPublicSuffixLike(base) {
		return fmt.Errorf("invalid allowed host %q (wildcard is too broad; use a registrable domain such as *.example.com)", h)
	}
	return nil
}

func SecretHostAllowed(allowed []string, targetHost string) bool {
	target := normalizeHostName(targetHost)
	if target == "" {
		return false
	}
	for _, pat := range allowed {
		p := normalizeHostName(pat)
		if p == target {
			return true
		}
		if strings.HasPrefix(p, "*.") {
			suffix := p[1:]
			if strings.HasSuffix(target, suffix) && len(target) > len(suffix) {
				return true
			}
		}
	}
	return false
}

func generateSecretPlaceholder() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "yass_sec_" + hex.EncodeToString(b), nil
}

func (s *Store) SetSecret(ctx context.Context, masterKey []byte, id, name, value string, allowedHosts []string) (*protocol.Secret, error) {
	if !ValidateSecretName(name) {
		return nil, fmt.Errorf("invalid secret name %q (must match [A-Z_][A-Z0-9_]*)", name)
	}
	if strings.TrimSpace(value) == "" {
		return nil, errors.New("secret value is required")
	}
	hosts, err := NormalizeAllowedHosts(allowedHosts)
	if err != nil {
		return nil, err
	}
	enc, err := encryptSecret(masterKey, value)
	if err != nil {
		return nil, fmt.Errorf("encrypt secret: %w", err)
	}
	placeholder, err := generateSecretPlaceholder()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("replace secret: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM secrets WHERE name = ?`, name); err != nil {
		return nil, fmt.Errorf("replace secret: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO secrets (id, name, placeholder, value_enc, allowed_hosts, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		id, name, placeholder, enc, strings.Join(hosts, ","), now.Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("insert secret: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("replace secret: %w", err)
	}
	return &protocol.Secret{
		ID:           id,
		Name:         name,
		Placeholder:  placeholder,
		AllowedHosts: hosts,
		CreatedAt:    now,
	}, nil
}

func (s *Store) ListSecrets(ctx context.Context) ([]protocol.Secret, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, placeholder, allowed_hosts, created_at
		FROM secrets
		ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.Secret, 0)
	for rows.Next() {
		var sec protocol.Secret
		var hostsCSV, createdStr string
		if err := rows.Scan(&sec.ID, &sec.Name, &sec.Placeholder, &hostsCSV, &createdStr); err != nil {
			return nil, err
		}
		if hostsCSV != "" {
			sec.AllowedHosts = strings.Split(hostsCSV, ",")
		}
		sec.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, sec)
	}
	return out, rows.Err()
}

func (s *Store) GetDecryptedSecretByPlaceholder(ctx context.Context, masterKey []byte, placeholder string) (*DecryptedSecret, error) {
	var sec DecryptedSecret
	var enc []byte
	var hostsCSV string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, placeholder, value_enc, allowed_hosts
		FROM secrets
		WHERE placeholder = ?`, placeholder).
		Scan(&sec.ID, &sec.Name, &sec.Placeholder, &enc, &hostsCSV)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	val, err := decryptSecret(masterKey, enc)
	if err != nil {
		return nil, fmt.Errorf("decrypt secret %s: %w", sec.Name, err)
	}
	sec.Value = val
	if hostsCSV != "" {
		sec.AllowedHosts = strings.Split(hostsCSV, ",")
	}
	return &sec, nil
}

func (s *Store) ListDecryptedSecrets(ctx context.Context, masterKey []byte) ([]DecryptedSecret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, placeholder, value_enc FROM secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecryptedSecret
	for rows.Next() {
		var sec DecryptedSecret
		var enc []byte
		if err := rows.Scan(&sec.ID, &sec.Name, &sec.Placeholder, &enc); err != nil {
			return nil, err
		}
		val, err := decryptSecret(masterKey, enc)
		if err != nil {
			return nil, fmt.Errorf("decrypt secret %s: %w", sec.Name, err)
		}
		sec.Value = val
		out = append(out, sec)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSecret(ctx context.Context, idOrName string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM secrets WHERE id = ? OR name = ?`, idOrName, idOrName).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM secrets WHERE id = ?`, id); err != nil {
		return "", err
	}
	return id, nil
}
