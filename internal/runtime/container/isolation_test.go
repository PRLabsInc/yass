package container

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func writeConflist(t *testing.T, dir, name, body string) {
	t.Helper()
	sub := filepath.Join(dir, "default")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "nerdctl-"+name+".conflist"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func useFakeNetfilter(t *testing.T, loadErr error) string {
	t.Helper()
	oldPath, old6, oldLoad := bridgeNetfilterPath, bridgeNetfilter6Path, loadBridgeNetfilter
	t.Cleanup(func() { bridgeNetfilterPath, bridgeNetfilter6Path, loadBridgeNetfilter = oldPath, old6, oldLoad })
	dir := t.TempDir()
	bridgeNetfilterPath = filepath.Join(dir, "net", "bridge-nf-call-iptables")
	bridgeNetfilter6Path = filepath.Join(dir, "net", "bridge-nf-call-ip6tables")
	loadBridgeNetfilter = func(context.Context) error {
		if loadErr != nil {
			return loadErr
		}
		return os.MkdirAll(filepath.Dir(bridgeNetfilterPath), 0o755)
	}
	return bridgeNetfilterPath
}

func TestEnableBridgeNetfilter(t *testing.T) {
	path := useFakeNetfilter(t, nil)
	if err := enableBridgeNetfilter(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "1" {
		t.Fatalf("got %q", got)
	}
	if got, _ := os.ReadFile(bridgeNetfilter6Path); string(got) != "1" {
		t.Fatalf("ip6tables bridge filter not enabled: %q", got)
	}
	if err := enableBridgeNetfilter(t.Context()); err != nil {
		t.Fatal(err)
	}

	useFakeNetfilter(t, errors.New("no module"))
	if err := enableBridgeNetfilter(t.Context()); err == nil {
		t.Fatal("expected modprobe error")
	}

	useFakeNetfilter(t, nil)
	loadBridgeNetfilter = func(context.Context) error { return nil }
	if err := enableBridgeNetfilter(t.Context()); err == nil {
		t.Fatal("expected write error when the module gives no sysctl")
	}
}

func TestLoadBridgeNetfilterReportsFailure(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := loadBridgeNetfilter(t.Context()); err == nil {
		t.Fatal("expected error without modprobe")
	}
}

func TestConflistBridge(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	os.WriteFile(good, []byte(`{"plugins":[{"type":"bridge","bridge":"nerdctl1"},{"type":"loopback"}]}`), 0o644)
	if br, err := conflistBridge(good); err != nil || br != "nerdctl1" {
		t.Fatalf("got %q %v", br, err)
	}
	none := filepath.Join(dir, "none")
	os.WriteFile(none, []byte(`{"plugins":[{"type":"loopback"}]}`), 0o644)
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte(`{`), 0o644)
	for _, p := range []string{none, bad, filepath.Join(dir, "missing")} {
		if _, err := conflistBridge(p); err == nil {
			t.Fatalf("expected error for %s", p)
		}
	}
}

func TestIsolateNerdctlNetworks(t *testing.T) {
	old := cniConfDir
	t.Cleanup(func() { cniConfDir = old })
	cniConfDir = t.TempDir()
	useFakeNetfilter(t, nil)

	b := NewWithOptions("nerdctl", true)
	f := &fakeIptables{existing: map[string]bool{}}
	b.iptables = f.run
	if err := b.isolateNerdctlNetworks(t.Context()); err == nil {
		t.Fatal("expected error without conflists")
	}
	writeConflist(t, cniConfDir, "yass-net", `{"plugins":[{"type":"bridge","bridge":"nerdctl1"}]}`)
	if err := b.isolateNerdctlNetworks(t.Context()); err == nil {
		t.Fatal("expected error without isolated conflist")
	}
	writeConflist(t, cniConfDir, "yass-isolated", `{"plugins":[{"type":"loopback"}]}`)
	if err := b.isolateNerdctlNetworks(t.Context()); err == nil {
		t.Fatal("expected error without a bridge plugin")
	}
	writeConflist(t, cniConfDir, "yass-isolated", `{"plugins":[{"type":"bridge","bridge":"nerdctl2"}]}`)

	loadBridgeNetfilter = func(context.Context) error { return errors.New("no module") }
	if err := b.isolateNerdctlNetworks(t.Context()); err == nil || b.isolated {
		t.Fatal("expected netfilter error")
	}
	useFakeNetfilter(t, nil)

	b.iptables = (&fakeIptables{existing: map[string]bool{}, failOn: "-N"}).run
	if err := b.isolateNerdctlNetworks(t.Context()); err == nil || b.isolated {
		t.Fatal("expected firewall error")
	}

	b.iptables = f.run
	if err := b.isolateNerdctlNetworks(t.Context()); err != nil || !b.isolated {
		t.Fatalf("isolation failed: %v", err)
	}
	joined := strings.Join(f.calls, "\n")
	for _, want := range []string{"-A YASS-FORWARD -i nerdctl1 -o nerdctl1 -j DROP", "-A YASS-INPUT -i nerdctl2 -j DROP", "-A YASS-FORWARD -i nerdctl2 -j DROP", "-A YASS-FORWARD -o nerdctl2 -j DROP", "-I FORWARD 1 -j YASS-FORWARD"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q:\n%s", want, joined)
		}
	}
}

func TestLegacySandboxNames(t *testing.T) {
	out := "web bridge\napi yass-net\nscratch yass-isolated\nboth bridge,yass-net\n\nodd\n"
	if got := legacySandboxNames(out); !reflect.DeepEqual(got, []string{"web"}) {
		t.Fatalf("got %v", got)
	}
}

func statuses(checks []protocol.DoctorCheck) map[string]string {
	m := map[string]string{}
	for _, c := range checks {
		m[c.Name] = c.Status
	}
	return m
}

func TestDiagnoseIsolationChecks(t *testing.T) {
	b := NewWithOptions(fakeDocker(t, `case "$1" in ps) echo "old-box bridge"; echo "new-box yass-net" ;; esac`), false)
	got := statuses(b.Diagnose(t.Context(), t.TempDir()))
	if got["sandbox_isolation"] != "fail" || got["legacy_network"] != "warn" {
		t.Fatalf("got %v", got)
	}

	b = NewWithOptions(fakeDocker(t, `case "$1" in ps) echo "new-box yass-net" ;; esac`), false)
	b.isolated = true
	got = statuses(b.Diagnose(t.Context(), t.TempDir()))
	if got["sandbox_isolation"] != "ok" {
		t.Fatalf("got %v", got)
	}
	if _, ok := got["legacy_network"]; ok {
		t.Fatalf("no legacy sandboxes expected: %v", got)
	}

	b = NewWithOptions(fakeDocker(t, `case "$1" in ps) exit 1 ;; esac`), false)
	if _, ok := statuses(b.Diagnose(t.Context(), t.TempDir()))["legacy_network"]; ok {
		t.Fatal("ps failure must skip the legacy check")
	}
}

func TestCreateDenyOnNerdctl(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	cli := filepath.Join(dir, "nerdctl")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := NewWithOptions(cli, false)
	if err := b.Create(t.Context(), &protocol.Sandbox{ID: "yx_8", Name: "n", Image: "alpine", VCPUs: 1, MemoryMB: 256, NetworkPolicy: "deny"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "network create --internal --subnet 10.98.0.0/16 --gateway 10.98.0.1 yass-isolated") || strings.Contains(string(got), "com.docker") {
		t.Fatalf("nerdctl must get plain network args:\n%s", got)
	}
}

func TestEnsureHostSetupNerdctlGVisor(t *testing.T) {
	old := cniConfDir
	t.Cleanup(func() { cniConfDir = old })
	cniConfDir = t.TempDir()
	useFakeNetfilter(t, nil)
	writeConflist(t, cniConfDir, "yass-net", `{"plugins":[{"type":"bridge","bridge":"nerdctl1"}]}`)
	writeConflist(t, cniConfDir, "yass-isolated", `{"plugins":[{"type":"bridge","bridge":"nerdctl2"}]}`)

	bin := t.TempDir()
	for _, name := range []string{"runsc", "nerdctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	b := NewWithOptions(filepath.Join(bin, "nerdctl"), true)
	b.iptables = (&fakeIptables{existing: map[string]bool{}}).run
	dataDir := t.TempDir()
	if err := b.EnsureHostSetup(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	if !b.isolated || b.defaultNetwork != "yass-net" || b.runtime != filepath.Join(dataDir, "bin", "runsc-yass") {
		t.Fatalf("nerdctl backend not set up: %+v", b)
	}
	if bridgeIsGateway(t, "yass-net") {
		t.Fatal("yass-net conflist must be left as nerdctl wrote it")
	}
	if !bridgeIsGateway(t, "yass-isolated") {
		t.Fatal("yass-isolated bridge must hold the proxy gateway address")
	}

	writeConflist(t, cniConfDir, "yass-isolated", `{"plugins":[{"type":"loopback"}]}`)
	if err := b.EnsureHostSetup(t.Context(), dataDir); err == nil {
		t.Fatal("expected error for an isolated conflist without a bridge plugin")
	}
}

func bridgeIsGateway(t *testing.T, name string) bool {
	t.Helper()
	path, err := findNerdctlConflist(name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var conf struct {
		Plugins []map[string]any `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		t.Fatal(err)
	}
	for _, p := range conf.Plugins {
		if p["type"] == "bridge" {
			return p["isGateway"] == true
		}
	}
	return false
}

func TestEnableBridgeGateway(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.conflist")
	orig := `{"name":"yass-isolated","nerdctlID":"abc","plugins":[{"type":"bridge","bridge":"br-1","ipam":{"type":"host-local"}},{"type":"firewall"}]}`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := enableBridgeGateway(path); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	if err := enableBridgeGateway(path); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) {
		t.Fatalf("second run changed the file:\n%s\n%s", first, second)
	}
	var conf map[string]any
	if err := json.Unmarshal(first, &conf); err != nil {
		t.Fatal(err)
	}
	bridge := conf["plugins"].([]any)[0].(map[string]any)
	if conf["nerdctlID"] != "abc" || bridge["isGateway"] != true || bridge["ipMasq"] != nil || bridge["isDefaultGateway"] != nil {
		t.Fatalf("unexpected conflist: %s", first)
	}

	if err := enableBridgeGateway(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected read error")
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := enableBridgeGateway(path); err == nil {
		t.Fatal("expected parse error")
	}
	if err := os.WriteFile(path, []byte(`{"plugins":["x",{"type":"loopback"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := enableBridgeGateway(path); err == nil {
		t.Fatal("expected error without a bridge plugin")
	}
	if err := os.WriteFile(path, []byte(orig), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := enableBridgeGateway(path); err == nil {
		t.Fatal("expected write error on a read-only conflist")
	}
}

func TestCreatePinsForwardJumpOnNerdctl(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "nerdctl")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := NewWithOptions(cli, true)
	b.isolated = true
	f := &fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD": true, "-C FORWARD -j YASS-FORWARD": true}}
	b.iptables = f.run
	sb := &protocol.Sandbox{ID: "yx_7", Name: "p", Image: "alpine", VCPUs: 1, MemoryMB: 256}
	if err := b.Create(t.Context(), sb); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-C FORWARD -j YASS-FORWARD-PIN-A", "-n -L YASS-FORWARD-PIN-A", "-N YASS-FORWARD-PIN-A",
		"-C YASS-FORWARD-PIN-A -j YASS-FORWARD", "-A YASS-FORWARD-PIN-A -j YASS-FORWARD",
		"-I FORWARD 1 -j YASS-FORWARD-PIN-A", "-C FORWARD -j YASS-FORWARD-PIN-B",
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("got %v", f.calls)
	}

	for _, fail := range []string{"-N", "-A", "-I"} {
		b.iptables = (&fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD": true}, failOn: fail}).run
		if err := b.Create(t.Context(), sb); err == nil {
			t.Fatalf("expected pin error when %s fails", fail)
		}
	}
	b.iptables = (&fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD": true, "-C FORWARD -j YASS-FORWARD-PIN-B": true}, failOn: "-D"}).run
	if err := b.Create(t.Context(), sb); err == nil {
		t.Fatal("expected delete error")
	}
}

func TestFirewallsCoverIPv6(t *testing.T) {
	b := NewWithOptions("docker", false)
	v4 := &fakeIptables{existing: map[string]bool{}}
	v6 := &fakeIptables{existing: map[string]bool{}}
	b.iptables, b.ip6tables = v4.run, v6.run
	if err := b.applyFirewalls(t.Context(), []string{"yassbr-net"}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(v6.calls, "\n"), "-A YASS-FORWARD -i yassbr-net -o yassbr-net -j DROP") {
		t.Fatalf("ip6tables rules missing: %v", v6.calls)
	}
	b.ip6tables = (&fakeIptables{existing: map[string]bool{}, failOn: "-N"}).run
	if err := b.applyFirewalls(t.Context(), []string{"yassbr-net"}, ""); err == nil {
		t.Fatal("expected ip6tables error")
	}

	b = NewWithOptions("docker", false)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if got := len(b.firewalls()); got != 1 {
		t.Fatalf("without ip6tables expected 1 firewall, got %d", got)
	}
	if err := os.WriteFile(filepath.Join(bin, "ip6tables"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fws := b.firewalls()
	if len(fws) != 2 {
		t.Fatalf("expected iptables and ip6tables, got %d", len(fws))
	}
	if err := fws[1].run(t.Context(), "-n", "-L"); err == nil || !strings.Contains(err.Error(), "ip6tables -w -n -L") {
		t.Fatalf("expected ip6tables error, got %v", err)
	}
}
