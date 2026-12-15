package main

import (
	"reflect"
	"testing"
	"time"
)

func TestReorderFlags(t *testing.T) {
	bools := map[string]bool{"f": true, "json": true}
	got := reorderFlags([]string{"my-box", "-f", "--tail", "50", "--source=browser"}, bools)
	want := []string{"-f", "--tail", "50", "--source=browser", "my-box"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reorderFlags = %v, want %v", got, want)
	}
}

func TestFormatHelpers(t *testing.T) {
	if got := formatBytes(512); got != "512B" {
		t.Errorf("formatBytes(512) = %q", got)
	}
	if got := formatBytes(2048); got != "2.0KiB" {
		t.Errorf("formatBytes(2048) = %q", got)
	}
	if got := formatBytes(3 * 1024 * 1024); got != "3.0MiB" {
		t.Errorf("formatBytes(3MiB) = %q", got)
	}
	if got := formatDurationShort(45 * time.Second); got != "45s" {
		t.Errorf("formatDurationShort(45s) = %q", got)
	}
	if got := formatDurationShort(3*time.Minute + 5*time.Second); got != "3m5s" {
		t.Errorf("formatDurationShort(3m5s) = %q", got)
	}
	if got := formatDurationShort(2*time.Hour + 15*time.Minute); got != "2h15m" {
		t.Errorf("formatDurationShort(2h15m) = %q", got)
	}
}
