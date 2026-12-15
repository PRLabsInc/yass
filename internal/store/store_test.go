package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

func TestStoreSnapshotsSurviveSandboxDeleteAndSingleCredentialPerProvider(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "yass.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	key, err := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("master key: %v", err)
	}

	ctx := context.Background()
	now := time.Now().UTC()
	sb := &protocol.Sandbox{
		ID: "yx_s1", Name: "builder", Runtime: "container", Image: "ubuntu:24.04",
		Status: "running", VCPUs: 2, MemoryMB: 1024, ProxyToken: "yass_sbx_abc",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSandbox(ctx, sb); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if err := st.CreateSnapshot(ctx, &protocol.Snapshot{
		ID: "ys_1", SandboxID: sb.ID, Name: "warm", StorageRef: "yass-snap/warm:latest", CreatedAt: now,
	}); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	if _, err := st.DeleteSandbox(ctx, sb.ID); err != nil {
		t.Fatalf("delete sandbox: %v", err)
	}
	if _, err := st.GetSnapshot(ctx, "warm"); err != nil {
		t.Fatalf("snapshot must survive source sandbox deletion: %v", err)
	}

	if _, err := st.SetAIAccount(ctx, key, "ya_1", "anthropic", "first", "sk-first"); err != nil {
		t.Fatalf("set 1: %v", err)
	}
	if _, err := st.SetAIAccount(ctx, key, "ya_2", "anthropic", "second", "sk-second"); err != nil {
		t.Fatalf("set 2: %v", err)
	}
	accs, err := st.ListAIAccounts(ctx)
	if err != nil || len(accs) != 1 || accs[0].Label != "second" {
		t.Fatalf("expected single replaced credential per provider, got %+v (err=%v)", accs, err)
	}
	dec, err := st.GetProviderAccount(ctx, key, "anthropic")
	if err != nil || dec.Secret != "sk-second" {
		t.Fatalf("expected decrypted sk-second, got %+v (err=%v)", dec, err)
	}
}

func TestLoadOrCreateMasterKeyRefusesCorruptedFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "master.key")
	corrupted := []byte("short-key")
	if err := os.WriteFile(p, corrupted, 0o600); err != nil {
		t.Fatalf("write corrupted: %v", err)
	}
	if _, err := store.LoadOrCreateMasterKey(p); err == nil {
		t.Fatalf("expected error on corrupted master.key")
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != string(corrupted) {
		t.Fatalf("corrupted master.key must not be overwritten: got=%q err=%v", string(got), err)
	}
}
