package main

import (
	"strings"
	"testing"
)

func TestVersionMismatch(t *testing.T) {
	if msg := versionMismatch("v0.1.4", "v0.1.4"); msg != "" {
		t.Fatalf("same versions warned: %q", msg)
	}
	if msg := versionMismatch("v0.1.4", ""); msg != "" {
		t.Fatalf("empty server version warned: %q", msg)
	}
	if msg := versionMismatch("v0.1.4", "v0.1.3"); !strings.Contains(msg, "yass update --server") {
		t.Fatalf("older server: %q", msg)
	}
	if msg := versionMismatch("v0.1.3", "v0.1.4"); !strings.Contains(msg, "Run `yass update` to catch up") {
		t.Fatalf("newer server: %q", msg)
	}
	if msg := versionMismatch("dev", "v0.1.4"); !strings.Contains(msg, "yass update --server") {
		t.Fatalf("dev CLI: %q", msg)
	}
}
