package container

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestParseStatsJSON(t *testing.T) {
	raw := `WARNING: some runtime notice
{"CPUPerc":"12.34%","MemUsage":"128MiB / 2GiB","MemPerc":"6.25%","NetIO":"1.5kB / 2.5MB","PIDs":"17"}
`
	st, err := parseStatsJSON("yx_abc", raw)
	if err != nil {
		t.Fatalf("parseStatsJSON: %v", err)
	}
	if st.SandboxID != "yx_abc" {
		t.Errorf("SandboxID = %q, want yx_abc", st.SandboxID)
	}
	if math.Abs(st.CPUPercent-12.34) > 0.01 {
		t.Errorf("CPUPercent = %v, want 12.34", st.CPUPercent)
	}
	if math.Abs(st.MemoryUsageMB-128) > 0.1 {
		t.Errorf("MemoryUsageMB = %v, want 128", st.MemoryUsageMB)
	}
	if math.Abs(st.MemoryLimitMB-2048) > 0.1 {
		t.Errorf("MemoryLimitMB = %v, want 2048", st.MemoryLimitMB)
	}
	if math.Abs(st.MemoryPercent-6.25) > 0.01 {
		t.Errorf("MemoryPercent = %v, want 6.25", st.MemoryPercent)
	}
	if st.PIDs != 17 {
		t.Errorf("PIDs = %d, want 17", st.PIDs)
	}
	if st.NetRxBytes != 1500 {
		t.Errorf("NetRxBytes = %d, want 1500", st.NetRxBytes)
	}
	if st.NetTxBytes != 2500000 {
		t.Errorf("NetTxBytes = %d, want 2500000", st.NetTxBytes)
	}
}

func TestParseStatsJSONErrors(t *testing.T) {
	if _, err := parseStatsJSON("yx_1", "no json here"); err == nil {
		t.Fatal("expected error for non-JSON output")
	}
	if _, err := parseStatsJSON("yx_1", "{bad json}"); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestCheckRunscWrapper(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "runsc-yass")

	// Missing wrapper -> fail
	if c := checkRunscWrapper(wrapper, wrapper); c.Status != "fail" {
		t.Fatalf("missing wrapper: got %q, want fail", c.Status)
	}

	// Wrapper without --overlay2=none -> warn
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec /usr/bin/runsc \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := checkRunscWrapper(wrapper, wrapper); c.Status != "warn" {
		t.Fatalf("wrapper without overlay2=none: got %q, want warn", c.Status)
	}

	// Wrapper valid but runtime not pointing to it -> warn
	if err := os.WriteFile(wrapper, []byte(runscWrapperScript("/usr/bin/runsc")), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := checkRunscWrapper(wrapper, "runsc"); c.Status != "warn" {
		t.Fatalf("inactive wrapper: got %q, want warn", c.Status)
	}

	// Wrapper valid and active -> ok
	if c := checkRunscWrapper(wrapper, wrapper); c.Status != "ok" {
		t.Fatalf("valid active wrapper: got %q, want ok", c.Status)
	}
}

func TestCheckNerdctlLoopback(t *testing.T) {
	dir := t.TempDir()
	if c := checkNerdctlLoopback(dir, "yass-net"); c.Status != "fail" {
		t.Fatalf("missing conflist: got %q, want fail", c.Status)
	}

	sub := filepath.Join(dir, "default")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(sub, "nerdctl-yass-net.conflist")
	if err := os.WriteFile(confPath, []byte(`{"plugins":[{"type":"bridge"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := checkNerdctlLoopback(dir, "yass-net"); c.Status != "fail" {
		t.Fatalf("conflist without loopback: got %q, want fail", c.Status)
	}

	if err := addLoopbackPlugin(confPath); err != nil {
		t.Fatal(err)
	}
	if c := checkNerdctlLoopback(dir, "yass-net"); c.Status != "ok" {
		t.Fatalf("conflist with loopback: got %q, want ok (%s)", c.Status, c.Detail)
	}
}

func TestCheckDockerGVisorConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "daemon.json")

	if c := checkDockerGVisorConfig(p); c.Status != "warn" {
		t.Fatalf("missing daemon.json: got %q, want warn", c.Status)
	}
	if err := os.WriteFile(p, []byte(`{"runtimes":{"runsc":{"path":"/usr/bin/runsc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := checkDockerGVisorConfig(p); c.Status != "warn" {
		t.Fatalf("daemon.json without overlay2=none: got %q, want warn", c.Status)
	}
	if err := os.WriteFile(p, []byte(`{"runtimes":{"runsc":{"path":"/usr/bin/runsc","runtimeArgs":["--overlay2=none"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := checkDockerGVisorConfig(p); c.Status != "ok" {
		t.Fatalf("daemon.json with overlay2=none: got %q, want ok", c.Status)
	}
}
