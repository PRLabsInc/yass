package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

func TestOldSnapshotsTakeTheirSourceNetworkSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yass.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	for id, policy := range map[string]string{"yx_deny": "deny", "yx_allow": "allow"} {
		if err := st.CreateSandbox(ctx, &protocol.Sandbox{ID: id, Name: id, NetworkPolicy: policy, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	for name, src := range map[string]string{"locked": "yx_deny", "open": "yx_allow", "orphan": "yx_gone"} {
		if err := st.CreateSnapshot(ctx, &protocol.Snapshot{ID: "ys_" + name, SandboxID: src, Name: name, StorageRef: name, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE snapshots DROP COLUMN network_policy`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for range 2 {
		st, err = store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"locked": "deny", "open": "allow", "orphan": ""} {
			snap, err := st.GetSnapshot(ctx, name)
			if err != nil || snap.NetworkPolicy != want {
				t.Fatalf("%s = %+v, %v; want %q", name, snap, err, want)
			}
		}
		if _, err := st.DeleteSandbox(ctx, "yx_deny"); err != nil && err != store.ErrNotFound {
			t.Fatal(err)
		}
		st.Close()
	}
}
