package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

func openTestStore(t *testing.T, dbPath string) *store.Store {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func testMasterKey(t *testing.T, dir string) []byte {
	t.Helper()
	key, err := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("master key: %v", err)
	}
	return key
}

func addSandbox(t *testing.T, st *store.Store, id, status, token string) {
	t.Helper()
	now := time.Now().UTC()
	err := st.CreateSandbox(context.Background(), &protocol.Sandbox{
		ID: id, Name: "box-" + id, Runtime: "container", Image: "ubuntu:24.04",
		Status: status, VCPUs: 1, MemoryMB: 512, ProxyToken: token,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("create sandbox %s: %v", id, err)
	}
}

func dbFilesContain(t *testing.T, dbPath string, needle string) bool {
	t.Helper()
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

func TestValidateSandboxTokenRequiresANonEmptyTokenOfARunningSandbox(t *testing.T) {
	st := openTestStore(t, filepath.Join(t.TempDir(), "yass.db"))
	ctx := context.Background()

	addSandbox(t, st, "yx_run", "running", "yass_sbx_running")
	addSandbox(t, st, "yx_paused", "paused", "yass_sbx_paused")
	addSandbox(t, st, "yx_stopped", "stopped", "yass_sbx_stopped")
	addSandbox(t, st, "yx_creating", "creating", "yass_sbx_creating")
	addSandbox(t, st, "yx_legacy", "running", "")

	if id, ok := st.ValidateSandboxToken(ctx, "yass_sbx_running"); !ok || id != "yx_run" {
		t.Fatalf("running sandbox token rejected: id=%q ok=%v", id, ok)
	}
	for _, tok := range []string{"", "yass_sbx_paused", "yass_sbx_stopped", "yass_sbx_creating", "yass_sbx_unknown"} {
		if id, ok := st.ValidateSandboxToken(ctx, tok); ok {
			t.Fatalf("token %q must not validate, matched sandbox %q", tok, id)
		}
	}

	if err := st.UpdateSandboxStatus(ctx, "yx_paused", "running"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if _, ok := st.ValidateSandboxToken(ctx, "yass_sbx_paused"); !ok {
		t.Fatal("token of a resumed sandbox must validate again")
	}

	if _, err := st.DeleteSandbox(ctx, "yx_run"); err != nil {
		t.Fatalf("delete sandbox: %v", err)
	}
	if _, ok := st.ValidateSandboxToken(ctx, "yass_sbx_running"); ok {
		t.Fatal("token of a deleted sandbox must not validate")
	}
}

func TestSetAIAccountKeepsTheOldCredentialWhenTheInsertFails(t *testing.T) {
	dir := t.TempDir()
	st := openTestStore(t, filepath.Join(dir, "yass.db"))
	key := testMasterKey(t, dir)
	ctx := context.Background()

	if _, err := st.SetAIAccount(ctx, key, "acc_anthropic", "anthropic", "owner", "cred-anthropic-original"); err != nil {
		t.Fatalf("set anthropic: %v", err)
	}
	if _, err := st.SetAIAccount(ctx, key, "acc_openai", "openai", "owner", "cred-openai-original"); err != nil {
		t.Fatalf("set openai: %v", err)
	}

	if _, err := st.SetAIAccount(ctx, key, "acc_openai", "anthropic", "owner", "cred-anthropic-replacement"); err == nil {
		t.Fatal("expected the colliding insert to fail")
	}

	acc, err := st.GetProviderAccount(ctx, key, "anthropic")
	if err != nil {
		t.Fatalf("anthropic credential was lost after a failed replace: %v", err)
	}
	if acc.ID != "acc_anthropic" || acc.Secret != "cred-anthropic-original" {
		t.Fatalf("anthropic credential changed after a failed replace: id=%s", acc.ID)
	}

	if _, err := st.SetAIAccount(ctx, key, "acc_anthropic_2", "anthropic", "owner", "cred-anthropic-replacement"); err != nil {
		t.Fatalf("replace after failure: %v", err)
	}
	acc, err = st.GetProviderAccount(ctx, key, "anthropic")
	if err != nil || acc.ID != "acc_anthropic_2" || acc.Secret != "cred-anthropic-replacement" {
		t.Fatalf("replace did not take effect: err=%v", err)
	}
	accounts, err := st.ListAIAccounts(ctx)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d (err=%v)", len(accounts), err)
	}
}

func TestSetSecretKeepsTheOldSecretWhenTheInsertFails(t *testing.T) {
	dir := t.TempDir()
	st := openTestStore(t, filepath.Join(dir, "yass.db"))
	key := testMasterKey(t, dir)
	ctx := context.Background()

	first, err := st.SetSecret(ctx, key, "yk_a", "TOKEN_A", "value-a-original", []string{"api.example.com"})
	if err != nil {
		t.Fatalf("set TOKEN_A: %v", err)
	}
	if _, err := st.SetSecret(ctx, key, "yk_b", "TOKEN_B", "value-b-original", []string{"api.example.com"}); err != nil {
		t.Fatalf("set TOKEN_B: %v", err)
	}

	if _, err := st.SetSecret(ctx, key, "yk_b", "TOKEN_A", "value-a-replacement", []string{"api.example.com"}); err == nil {
		t.Fatal("expected the colliding insert to fail")
	}

	got, err := st.GetDecryptedSecretByPlaceholder(ctx, key, first.Placeholder)
	if err != nil {
		t.Fatalf("TOKEN_A was lost after a failed replace: %v", err)
	}
	if got.ID != "yk_a" || got.Value != "value-a-original" {
		t.Fatalf("TOKEN_A changed after a failed replace: id=%s", got.ID)
	}

	second, err := st.SetSecret(ctx, key, "yk_a2", "TOKEN_A", "value-a-replacement", []string{"api.example.com"})
	if err != nil {
		t.Fatalf("replace after failure: %v", err)
	}
	got, err = st.GetDecryptedSecretByPlaceholder(ctx, key, second.Placeholder)
	if err != nil || got.Value != "value-a-replacement" {
		t.Fatalf("replace did not take effect: err=%v", err)
	}
	if _, err := st.GetDecryptedSecretByPlaceholder(ctx, key, first.Placeholder); err == nil {
		t.Fatal("replaced placeholder must stop resolving")
	}
}

func TestNormalizeAllowedHostsRejectsBroadWildcards(t *testing.T) {
	rejected := []string{
		"*", "*.", "*.com", "*.io", "*.co.uk", "*.com.au", "*.gov.in", "*.github.io",
		"*.amazonaws.com", "*.vercel.app", "*.com.", "*.co.uk.", "**.example.com",
		"*.*.example.com", "*example.com", "api.*.example.com", "*..example.com",
		".", "api.example.com/path", "user@example.com", "example.com:443",
	}
	for _, h := range rejected {
		if out, err := store.NormalizeAllowedHosts([]string{h}); err == nil {
			t.Errorf("NormalizeAllowedHosts(%q) = %v, want an error", h, out)
		}
	}

	accepted := map[string]string{
		"api.github.com":      "api.github.com",
		"API.GitHub.com.":     "api.github.com",
		"*.stripe.com":        "*.stripe.com",
		"*.Stripe.com.":       "*.stripe.com",
		"*.example.co.uk":     "*.example.co.uk",
		"*.s3.amazonaws.com":  "*.s3.amazonaws.com",
		"*.myteam.github.io":  "*.myteam.github.io",
		"*.api.example.com":   "*.api.example.com",
		" hooks.example.com ": "hooks.example.com",
		"*.ab.cd":             "*.ab.cd",
	}
	for in, want := range accepted {
		out, err := store.NormalizeAllowedHosts([]string{in})
		if err != nil || len(out) != 1 || out[0] != want {
			t.Errorf("NormalizeAllowedHosts(%q) = %v, %v; want [%s]", in, out, err, want)
		}
	}

	out, err := store.NormalizeAllowedHosts([]string{"api.github.com, api.github.com.,*.stripe.com", ""})
	if err != nil || strings.Join(out, ",") != "api.github.com,*.stripe.com" {
		t.Fatalf("unexpected normalized list %v (err=%v)", out, err)
	}
}

func TestSecretHostAllowedIgnoresTrailingDots(t *testing.T) {
	allowed := []string{"api.github.com", "*.stripe.com"}
	cases := map[string]bool{
		"api.github.com":  true,
		"api.github.com.": true,
		"API.GITHUB.COM.": true,
		"api.stripe.com.": true,
		"stripe.com":      false,
		"stripe.com.":     false,
		"evilstripe.com":  false,
		"github.com":      false,
		"":                false,
		".":               false,
	}
	for host, want := range cases {
		if got := store.SecretHostAllowed(allowed, host); got != want {
			t.Errorf("SecretHostAllowed(%q) = %v, want %v", host, got, want)
		}
	}
	if !store.SecretHostAllowed([]string{"api.github.com."}, "api.github.com") {
		t.Error("a stored pattern with a trailing dot must still match")
	}
	if !store.SecretHostAllowed([]string{"*.com"}, "api.example.com") {
		t.Error("patterns stored before the upgrade must keep matching")
	}
}

func TestWebhookSecretIsEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "yass.db")
	key := testMasterKey(t, dir)
	ctx := context.Background()
	const secret = "whsec_plaintext_marker_new_row_0123456789"

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.SetMasterKey(key); err != nil {
		t.Fatalf("set master key: %v", err)
	}
	if _, err := st.AddWebhook(ctx, "yw_1", "http://127.0.0.1:1/hook", secret, "sandbox.created"); err != nil {
		t.Fatalf("add webhook: %v", err)
	}
	if _, err := st.AddWebhook(ctx, "yw_2", "http://127.0.0.1:1/unsigned", "", ""); err != nil {
		t.Fatalf("add unsigned webhook: %v", err)
	}

	list, secrets, err := st.ListWebhooks(ctx)
	if err != nil {
		t.Fatalf("list webhooks: %v", err)
	}
	got := map[string]string{}
	for i, w := range list {
		got[w.ID] = secrets[i]
	}
	if len(got) != 2 || got["yw_1"] != secret || got["yw_2"] != "" {
		t.Fatalf("webhook secrets did not round-trip (%d rows)", len(got))
	}
	if dbFilesContain(t, dbPath, secret) {
		t.Fatal("webhook secret is stored in plaintext while the store is open")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if dbFilesContain(t, dbPath, secret) {
		t.Fatal("webhook secret is stored in plaintext after close")
	}

	noKey := openTestStore(t, dbPath)
	if list, secrets, err := noKey.ListWebhooks(ctx); err != nil || len(list) != 2 || secrets[0] != "" || secrets[1] != store.UnreadableWebhookSecret {
		t.Fatalf("without a key the webhook must still be listed, with its secret marked unreadable: %v %q %v", list, secrets, err)
	}

	wrongKey := bytes.Repeat([]byte{7}, 32)
	if err := noKey.SetMasterKey(wrongKey); err != nil {
		t.Fatalf("set wrong key: %v", err)
	}
	if list, secrets, err := noKey.ListWebhooks(ctx); err != nil || len(list) != 2 || secrets[0] != "" || secrets[1] != store.UnreadableWebhookSecret {
		t.Fatalf("with the wrong key the webhook must still be listed, with its secret marked unreadable: %v %q %v", list, secrets, err)
	}
	if err := noKey.SetMasterKey([]byte("short")); err == nil {
		t.Fatal("a master key of the wrong length must be rejected")
	}
}

func TestWebhookSecretsFromBeforeTheUpgradeAreMigrated(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "yass.db")
	key := testMasterKey(t, dir)
	ctx := context.Background()
	const oldSecret = "whsec_plaintext_marker_legacy_row_9876543210"

	raw, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	_, err = raw.Exec(`
		CREATE TABLE webhooks (
			id TEXT PRIMARY KEY,
			url TEXT NOT NULL,
			secret TEXT NOT NULL DEFAULT '',
			events TEXT NOT NULL DEFAULT '*',
			created_at TEXT NOT NULL
		);
		INSERT INTO webhooks (id, url, secret, events, created_at) VALUES
			('yw_old', 'http://127.0.0.1:1/old', '` + oldSecret + `', 'sandbox.created', '2026-01-01T00:00:00Z'),
			('yw_plain', 'http://127.0.0.1:1/plain', '', '*', '2026-01-02T00:00:00Z');`)
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	if !dbFilesContain(t, dbPath, oldSecret) {
		t.Fatal("test setup: legacy secret should be plaintext on disk before the upgrade")
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open upgraded store: %v", err)
	}
	list, secrets, err := st.ListWebhooks(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("legacy rows must stay readable before a key is set: %d rows, err=%v", len(list), err)
	}
	if err := st.SetMasterKey(key); err != nil {
		t.Fatalf("set master key: %v", err)
	}

	list, secrets, err = st.ListWebhooks(ctx)
	if err != nil {
		t.Fatalf("list webhooks after migration: %v", err)
	}
	got := map[string]string{}
	events := map[string]string{}
	for i, w := range list {
		got[w.ID] = secrets[i]
		events[w.ID] = w.Events
	}
	if len(got) != 2 || got["yw_old"] != oldSecret || got["yw_plain"] != "" {
		t.Fatalf("legacy webhook secrets did not survive migration (%d rows)", len(got))
	}
	if events["yw_old"] != "sandbox.created" || events["yw_plain"] != "*" {
		t.Fatalf("legacy webhook events changed: %v", events)
	}
	if dbFilesContain(t, dbPath, oldSecret) {
		t.Fatal("legacy webhook secret is still on disk in plaintext after migration")
	}
	if err := st.SetMasterKey(key); err != nil {
		t.Fatalf("second SetMasterKey must be a no-op: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if dbFilesContain(t, dbPath, oldSecret) {
		t.Fatal("legacy webhook secret is still on disk in plaintext after close")
	}

	reopened := openTestStore(t, dbPath)
	if err := reopened.SetMasterKey(key); err != nil {
		t.Fatalf("set master key on reopen: %v", err)
	}
	_, secrets, err = reopened.ListWebhooks(ctx)
	if err != nil || len(secrets) != 2 {
		t.Fatalf("list after reopen: %v", err)
	}
	found := false
	for _, s := range secrets {
		if s == oldSecret {
			found = true
		}
	}
	if !found {
		t.Fatal("migrated webhook secret did not decrypt after reopen")
	}
}

func assertOwnerOnly(t *testing.T, dbPath string, wantSidecars bool) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(dbPath + suffix)
		if os.IsNotExist(err) && suffix != "" && !wantSidecars {
			continue
		}
		if err != nil {
			t.Fatalf("stat %s: %v", dbPath+suffix, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s has mode %o, want 600", filepath.Base(dbPath+suffix), perm)
		}
	}
}

func TestDatabaseFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "yass.db")
	ctx := context.Background()

	st := openTestStore(t, dbPath)
	addSandbox(t, st, "yx_perm", "running", "yass_sbx_perm")
	if _, err := st.AddWebhook(ctx, "yw_perm", "http://127.0.0.1:1/hook", "", "*"); err != nil {
		t.Fatalf("add webhook: %v", err)
	}
	assertOwnerOnly(t, dbPath, true)

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(dbPath+suffix, 0o644); err != nil {
			t.Fatalf("loosen %s: %v", suffix, err)
		}
	}
	second := openTestStore(t, dbPath)
	assertOwnerOnly(t, dbPath, true)

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(dbPath+suffix, 0o644); err != nil {
			t.Fatalf("loosen %s: %v", suffix, err)
		}
	}
	if err := second.SetMasterKey(bytes.Repeat([]byte{3}, 32)); err != nil {
		t.Fatalf("set master key: %v", err)
	}
	assertOwnerOnly(t, dbPath, true)
}

func TestExistingWorldReadableDatabaseIsRestrictedOnOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "yass.db")

	first, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	addSandbox(t, first, "yx_old", "running", "yass_sbx_old")
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatalf("loosen db: %v", err)
	}

	st := openTestStore(t, dbPath)
	addSandbox(t, st, "yx_new", "running", "yass_sbx_new")
	assertOwnerOnly(t, dbPath, true)
	if _, ok := st.ValidateSandboxToken(context.Background(), "yass_sbx_old"); !ok {
		t.Fatal("existing data must stay readable after the permission change")
	}
}
