package main

import (
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestPoolSummary(t *testing.T) {
	for _, tc := range []struct {
		kind protocol.PoolKind
		want string
	}{
		{protocol.PoolKind{}, "is off"},
		{protocol.PoolKind{Size: 2}, "yass setup --browser"},
		{protocol.PoolKind{Size: 2, Ready: 1, Snapshot: true}, "1 ready of 2"},
	} {
		got := poolSummary(&protocol.PoolStatus{Browser: tc.kind})
		if !strings.Contains(got, tc.want) {
			t.Fatalf("poolSummary(%+v) = %q, want it to contain %q", tc.kind, got, tc.want)
		}
	}
}
