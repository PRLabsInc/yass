package container

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestDockerNetworkCreateArgs(t *testing.T) {
	got := dockerNetworkCreateArgs("yass-isolated", "10.98.0.0/16", "10.98.0.1", "yassbr-iso", true)
	want := []string{"network", "create", "--subnet", "10.98.0.0/16", "--gateway", "10.98.0.1",
		"-o", "com.docker.network.bridge.name=yassbr-iso", "-o", "com.docker.network.bridge.enable_icc=false", "--internal", "yass-isolated"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := dockerNetworkCreateArgs("yass-net", "s", "g", "b", false); got[len(got)-1] != "yass-net" || strings.Contains(strings.Join(got, " "), "--internal") {
		t.Fatalf("allow network must not be internal: %v", got)
	}
}

func TestParseBridgeName(t *testing.T) {
	cases := map[string]string{
		"0123456789abcdef yassbr-net\n": "yassbr-net",
		"0123456789abcdef <no value>\n": "br-0123456789ab",
		"0123456789abcdef\n":            "br-0123456789ab",
	}
	for in, want := range cases {
		got, err := parseBridgeName(in)
		if err != nil || got != want {
			t.Fatalf("parseBridgeName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  \n", "short <no value>"} {
		if _, err := parseBridgeName(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestWriteSandboxResolvConf(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub.conf")
	upstream := filepath.Join(dir, "upstream.conf")
	if err := os.WriteFile(stub, []byte("nameserver 127.0.0.53\noptions edns0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upstream, []byte("# comment\nnameserver 10.0.0.2\nnameserver ::1\nsearch ec2.internal\noptions edns0 trust-ad\nbogus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out", "resolv.conf")

	if err := writeSandboxResolvConf(dst, []string{filepath.Join(dir, "missing"), stub, upstream}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "nameserver 10.0.0.2\nsearch ec2.internal\noptions edns0 trust-ad\n" {
		t.Fatalf("got %q", got)
	}
	if err := writeSandboxResolvConf(dst, []string{upstream}); err != nil {
		t.Fatal(err)
	}

	if err := writeSandboxResolvConf(dst, []string{stub}); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(dst)
	if string(got) != "nameserver 1.1.1.1\nnameserver 8.8.8.8\n" {
		t.Fatalf("loopback-only host must fall back to public resolvers, got %q", got)
	}

	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeSandboxResolvConf(filepath.Join(blocker, "sub", "resolv.conf"), nil); err == nil {
		t.Fatal("expected mkdir error")
	}
	if err := writeSandboxResolvConf(dir, nil); err == nil {
		t.Fatal("expected write error for a directory path")
	}
}

type fakeIptables struct {
	calls    []string
	existing map[string]bool
	failOn   string
	chains   map[string][]string
	after    func(call string)
}

func (f *fakeIptables) seed() {
	if f.chains != nil {
		return
	}
	f.chains = map[string][]string{"INPUT": nil, "FORWARD": nil}
	for key := range f.existing {
		fields := strings.Fields(key)
		switch fields[0] {
		case "-n":
			if _, ok := f.chains[fields[2]]; !ok {
				f.chains[fields[2]] = nil
			}
		case "-C":
			f.chains[fields[1]] = append(f.chains[fields[1]], strings.Join(fields[2:], " "))
		}
	}
}

func (f *fakeIptables) referenced(chain string) bool {
	for _, rules := range f.chains {
		for _, r := range rules {
			if strings.HasSuffix(r, "-j "+chain) {
				return true
			}
		}
	}
	return false
}

func (f *fakeIptables) reaches(from, chain string, rules [][]string) bool {
	for _, r := range f.chains[from] {
		target, ok := strings.CutPrefix(r, "-j ")
		if !ok {
			continue
		}
		if _, user := f.chains[target]; !user {
			continue
		}
		if target == chain || strings.HasPrefix(target, chain+"-") {
			if f.holds(target, rules) || f.reaches(target, chain, rules) {
				return true
			}
		}
	}
	return false
}

func (f *fakeIptables) holds(chain string, rules [][]string) bool {
	have := f.chains[chain]
	next := 0
	for _, r := range have {
		if next < len(rules) && r == strings.Join(rules[next], " ") {
			next++
		}
	}
	return next == len(rules)
}

func (f *fakeIptables) run(_ context.Context, args ...string) error {
	f.seed()
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.failOn != "" && strings.HasPrefix(call, f.failOn) {
		return errors.New("boom")
	}
	if f.after != nil {
		defer f.after(call)
	}
	if args[0] == "-n" {
		if _, ok := f.chains[args[2]]; !ok {
			return errors.New("missing")
		}
		return nil
	}
	chain := args[1]
	rules, ok := f.chains[chain]
	if args[0] == "-N" {
		if ok {
			return errors.New("chain exists")
		}
		f.chains[chain] = nil
		return nil
	}
	if !ok {
		return errors.New("no chain")
	}
	switch args[0] {
	case "-F":
		f.chains[chain] = nil
	case "-X":
		if len(rules) > 0 || f.referenced(chain) {
			return errors.New("chain in use")
		}
		delete(f.chains, chain)
	case "-A":
		f.chains[chain] = append(rules, strings.Join(args[2:], " "))
	case "-I":
		if args[2] != "1" {
			return errors.New("only position 1 is supported")
		}
		f.chains[chain] = append([]string{strings.Join(args[3:], " ")}, rules...)
	case "-C", "-D":
		at := slices.Index(rules, strings.Join(args[2:], " "))
		if at < 0 {
			return errors.New("missing")
		}
		if args[0] == "-D" {
			f.chains[chain] = slices.Delete(slices.Clone(rules), at, at+1)
		}
	default:
		return errors.New("unsupported " + call)
	}
	return nil
}

func TestApplyFirewall(t *testing.T) {
	f := &fakeIptables{existing: map[string]bool{"-n -L DOCKER-USER": true}}
	if err := applyFirewall(t.Context(), f.run, []string{"yassbr-net", "br-0123456789ab"}, "br-0123456789ab", blockedEgressV4); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.calls, "\n")
	for _, want := range []string{
		"-N YASS-INPUT",
		"-F YASS-INPUT",
		"-A YASS-INPUT -i yassbr-net -p tcp --dport 7743 -j ACCEPT",
		"-A YASS-INPUT -i yassbr-net -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT",
		"-A YASS-INPUT -i yassbr-net -j DROP",
		"-A YASS-INPUT -i br-0123456789ab -j DROP",
		"-I INPUT 1 -j YASS-INPUT",
		"-A YASS-FORWARD -i yassbr-net -o yassbr-net -j DROP",
		"-A YASS-FORWARD -i br-0123456789ab -o br-0123456789ab -j DROP",
		"-A YASS-FORWARD -i br-0123456789ab -j DROP",
		"-A YASS-FORWARD -o br-0123456789ab -j DROP",
		"-I DOCKER-USER 1 -j YASS-FORWARD",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in:\n%s", want, joined)
		}
	}
	if !reflect.DeepEqual(f.chains["INPUT"], []string{"-j YASS-INPUT"}) || !reflect.DeepEqual(f.chains["DOCKER-USER"], []string{"-j YASS-FORWARD"}) || len(f.chains["FORWARD"]) != 0 {
		t.Fatalf("unexpected jumps: %v", f.chains)
	}
	for _, staging := range []string{"YASS-INPUT-NEW", "YASS-FORWARD-NEW"} {
		if _, ok := f.chains[staging]; ok {
			t.Fatalf("staging chain %s must be removed", staging)
		}
	}

	f = &fakeIptables{existing: map[string]bool{
		"-n -L YASS-INPUT": true, "-n -L YASS-FORWARD": true,
		"-C INPUT -j YASS-INPUT": true, "-C FORWARD -j YASS-FORWARD": true,
	}}
	if err := applyFirewall(t.Context(), f.run, []string{"yassbr-net"}, "", nil); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(f.calls, "\n")
	if strings.Contains(joined, "-A YASS-FORWARD -i yassbr-net -j DROP") {
		t.Fatalf("an open network must keep its forwarding:\n%s", joined)
	}
	if strings.Contains(joined, "-N YASS-INPUT\n") || strings.Contains(joined, "-N YASS-FORWARD\n") || strings.Contains(joined, "-I INPUT 1 -j YASS-INPUT\n") || strings.Contains(joined, "-I FORWARD 1 -j YASS-FORWARD\n") {
		t.Fatalf("existing chains and jumps must be reused:\n%s", joined)
	}
	if !reflect.DeepEqual(f.chains["INPUT"], []string{"-j YASS-INPUT"}) || !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD"}) {
		t.Fatalf("unexpected jumps: %v", f.chains)
	}

	for _, fail := range []string{
		"-N YASS-INPUT-NEW", "-A YASS-INPUT-NEW", "-I INPUT 1 -j YASS-INPUT-NEW", "-N YASS-INPUT", "-F YASS-INPUT", "-A YASS-INPUT ",
		"-I INPUT 1 -j YASS-INPUT", "-D INPUT -j YASS-INPUT-NEW", "-F YASS-INPUT-NEW", "-N YASS-FORWARD",
	} {
		f = &fakeIptables{existing: map[string]bool{}, failOn: fail}
		if err := applyFirewall(t.Context(), f.run, []string{"yassbr-net"}, "", nil); err == nil {
			t.Fatalf("expected error when %q fails", fail)
		}
	}
}

func fakeDocker(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEnsureHostSetupDockerNetworks(t *testing.T) {
	old := hostResolvConfPaths
	t.Cleanup(func() { hostResolvConfPaths = old })
	hostResolvConfPaths = nil

	log := filepath.Join(t.TempDir(), "calls")
	cli := fakeDocker(t, `echo "$@" >> `+log+`
case "$*" in
  "network inspect -f"*yass-net) echo "0123456789abcdef yassbr-net" ;;
  "network inspect -f"*) echo "fedcba9876543210 <no value>" ;;
  "network inspect yass-isolated") exit 0 ;;
  "network inspect"*) exit 1 ;;
esac
`)
	b := NewWithOptions(cli, true)
	f := &fakeIptables{existing: map[string]bool{}}
	b.iptables = f.run
	dataDir := t.TempDir()
	if err := b.EnsureHostSetup(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "network create --subnet 10.96.0.0/16 --gateway 10.96.0.1 -o com.docker.network.bridge.name=yassbr-net -o com.docker.network.bridge.enable_icc=false yass-net") {
		t.Fatalf("yass-net not created:\n%s", calls)
	}
	if strings.Contains(string(calls), "create --subnet 10.98") {
		t.Fatalf("existing yass-isolated must be kept:\n%s", calls)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "-A YASS-FORWARD -i br-fedcba987654 -o br-fedcba987654 -j DROP") {
		t.Fatalf("isolated bridge not firewalled: %v", f.calls)
	}
	if b.defaultNetwork != "yass-net" || b.defaultGateway != "10.96.0.1" || b.resolvConf != filepath.Join(dataDir, "resolv.conf") || b.runtime != "runsc" {
		t.Fatalf("backend not configured: %+v", b)
	}

	args := strings.Join(b.BuildCreateArgs(&protocol.Sandbox{ID: "yx_1", Name: "a", Image: "ubuntu:24.04", VCPUs: 1, MemoryMB: 512, NetworkPolicy: "allow"}), " ")
	for _, want := range []string{"--network yass-net", "-v " + b.resolvConf + ":/etc/resolv.conf:ro", "--add-host host.yass.internal:10.96.0.1"} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing %q in %s", want, args)
		}
	}
	args = strings.Join(b.BuildCreateArgs(&protocol.Sandbox{ID: "yx_2", Name: "b", Image: "ubuntu:24.04", VCPUs: 1, MemoryMB: 512, NetworkPolicy: "deny"}), " ")
	if !strings.Contains(args, "--network yass-isolated") || strings.Contains(args, "resolv.conf") || !strings.Contains(args, "host.yass.internal:10.98.0.1") {
		t.Fatalf("deny sandbox args wrong: %s", args)
	}
}

func TestEnsureHostSetupDockerErrors(t *testing.T) {
	old := hostResolvConfPaths
	t.Cleanup(func() { hostResolvConfPaths = old })
	hostResolvConfPaths = nil

	cases := map[string]string{
		"create fails":   `case "$*" in "network inspect"*) exit 1 ;; "network create"*) echo nope; exit 1 ;; esac`,
		"inspect fails":  `case "$*" in "network inspect -f"*) echo nope; exit 1 ;; esac`,
		"bad inspect":    `case "$*" in "network inspect -f"*) echo "" ;; esac`,
		"isolated fails": `case "$*" in "network inspect yass-isolated") exit 1 ;; "network create"*yass-isolated) exit 1 ;; esac`,
	}
	for name, script := range cases {
		b := NewWithOptions(fakeDocker(t, script), false)
		b.iptables = (&fakeIptables{existing: map[string]bool{}}).run
		if err := b.EnsureHostSetup(t.Context(), t.TempDir()); err == nil {
			t.Fatalf("%s: expected error", name)
		}
		if b.defaultNetwork != "" {
			t.Fatalf("%s: network must stay unset on failure", name)
		}
	}

	b := NewWithOptions(fakeDocker(t, `case "$*" in "network inspect -f"*) echo "0123456789abcdef yassbr-net" ;; esac`), false)
	b.iptables = (&fakeIptables{existing: map[string]bool{}, failOn: "-N"}).run
	if err := b.EnsureHostSetup(t.Context(), t.TempDir()); err == nil {
		t.Fatal("expected firewall error")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.EnsureHostSetup(t.Context(), filepath.Join(dir, "x")); err == nil {
		t.Fatal("expected resolv.conf error")
	}
}

func TestRunIptablesReportsFailure(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := runIptables(t.Context(), "-n", "-L"); err == nil {
		t.Fatal("expected error without iptables")
	}
}

func TestEnsureHostSetupUsesSystemIptables(t *testing.T) {
	old := hostResolvConfPaths
	t.Cleanup(func() { hostResolvConfPaths = old })
	hostResolvConfPaths = nil

	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	if err := os.WriteFile(filepath.Join(bin, "iptables"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\ncase \"$2\" in -C) exit 1 ;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := NewWithOptions(fakeDocker(t, `case "$*" in "network inspect -f"*) echo "0123456789abcdef yassbr-net" ;; esac`), false)
	if err := b.EnsureHostSetup(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "-A YASS-INPUT -i yassbr-net -j DROP") {
		t.Fatalf("system iptables not used:\n%s", got)
	}
}

func TestCreateDenyMakesIsolatedNetwork(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	b := NewWithOptions(fakeDocker(t, `echo "$@" >> `+log), false)
	if err := b.Create(t.Context(), &protocol.Sandbox{ID: "yx_9", Name: "n", Image: "alpine", VCPUs: 1, MemoryMB: 256, NetworkPolicy: "deny"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "network create --subnet 10.98.0.0/16 --gateway 10.98.0.1 -o com.docker.network.bridge.name=yassbr-iso -o com.docker.network.bridge.enable_icc=false --internal yass-isolated") {
		t.Fatalf("isolated network not created:\n%s", got)
	}
}

func TestProxyGateways(t *testing.T) {
	got := ProxyGateways()
	if len(got) != 2 || got[0] != "10.96.0.1" || got[1] != "10.98.0.1" {
		t.Fatalf("got %v", got)
	}
}
