package bootstrap_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/bootstrap"
)

func TestDetectWSL(t *testing.T) {
	dir := t.TempDir()
	interop := filepath.Join(dir, "WSLInterop")
	procVer := filepath.Join(dir, "version")

	if bootstrap.DetectWSL(procVer, interop) {
		t.Fatalf("expected false when neither file exists")
	}

	_ = os.WriteFile(procVer, []byte("Linux version 6.6.87.2-microsoft-standard-WSL2"), 0o644)
	if !bootstrap.DetectWSL(procVer, interop) {
		t.Fatalf("expected true when /proc/version contains microsoft")
	}

	_ = os.WriteFile(procVer, []byte("Linux version 6.8.0-generic"), 0o644)
	if bootstrap.DetectWSL(procVer, interop) {
		t.Fatalf("expected false for standard linux kernel without WSLInterop")
	}

	_ = os.WriteFile(interop, []byte("enabled\n"), 0o644)
	if !bootstrap.DetectWSL(procVer, interop) {
		t.Fatalf("expected true when WSLInterop exists")
	}
}

func TestMergeWSLConf(t *testing.T) {
	cases := []struct {
		name  string
		input string
		wants []string
	}{
		{
			name:  "empty",
			input: "",
			wants: []string{"[boot]", "systemd=true"},
		},
		{
			name:  "existing network section preserved",
			input: "[network]\ngenerateResolvConf = false\n",
			wants: []string{"[network]", "generateResolvConf = false", "[boot]", "systemd=true"},
		},
		{
			name:  "existing boot section with systemd=false",
			input: "[boot]\nsystemd=false\ncommand=echo hi\n",
			wants: []string{"[boot]", "systemd=true", "command=echo hi"},
		},
		{
			name:  "existing boot section without systemd",
			input: "[boot]\ncommand=echo hi\n[interop]\nenabled=true\n",
			wants: []string{"[boot]", "command=echo hi", "systemd=true", "[interop]", "enabled=true"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := bootstrap.MergeWSLConf(tc.input)
			for _, w := range tc.wants {
				if !strings.Contains(got, w) {
					t.Fatalf("MergeWSLConf(%q) = %q, missing %q", tc.input, got, w)
				}
			}
			if strings.Contains(got, "systemd=false") {
				t.Fatalf("MergeWSLConf left systemd=false: %q", got)
			}
		})
	}
}

func TestRemoteSudoHint(t *testing.T) {
	msg := bootstrap.RemoteSudoHint("dev", "10.0.0.5")
	if !strings.Contains(msg, "yass init --local") || !strings.Contains(msg, "NOPASSWD") {
		t.Fatalf("unexpected sudo hint: %q", msg)
	}
}
