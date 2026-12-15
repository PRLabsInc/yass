package container

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestExecCapsEachOutputStream(t *testing.T) {
	cli := fakeDocker(t, `i=0
while [ $i -lt 64 ]; do
  printf '%01024d' 0
  printf '%01024d' 1 >&2
  i=$((i+1))
done
exit 3
`)
	b := NewWithOptions(cli, false)
	b.outputCap = 4096
	res, err := b.Exec(t.Context(), "yx_1", protocol.ExecRequest{Command: "big", TimeoutSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf(execOutputMarker, 64*1024-4096)
	if res.ExitCode != 3 {
		t.Fatalf("exit code must survive a capped stream, got %d", res.ExitCode)
	}
	if res.Stdout != strings.Repeat("0", 4096)+marker {
		t.Fatalf("stdout must keep the first 4096 bytes and a marker, got %d bytes ending %q", len(res.Stdout), res.Stdout[max(0, len(res.Stdout)-80):])
	}
	if !strings.HasPrefix(res.Stderr, strings.Repeat("0", 1023)+"1") || !strings.HasSuffix(res.Stderr, marker) || len(res.Stderr) != 4096+len(marker) {
		t.Fatalf("stderr must be capped on its own, got %d bytes", len(res.Stderr))
	}

	b.outputCap = 64 * 1024
	res, err = b.Exec(t.Context(), "yx_1", protocol.ExecRequest{Command: "big", TimeoutSeconds: 30})
	if err != nil || len(res.Stdout) != 64*1024 || strings.Contains(res.Stdout, "cut by yass") {
		t.Fatalf("output at the cap must be kept whole: %d bytes, %v", len(res.Stdout), err)
	}
	if got := NewWithOptions(cli, false).execOutputCap(); got != 16<<20 {
		t.Fatalf("default cap = %d", got)
	}
}

func TestCappedOutputKeepsHeadAndCountsTheRest(t *testing.T) {
	c := &cappedOutput{limit: 5}
	for _, chunk := range []string{"ab", "cdé", "fgh", ""} {
		if n, err := c.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("write %q = %d, %v", chunk, n, err)
		}
	}
	if got, want := c.String(), "abcd"+fmt.Sprintf(execOutputMarker, 4); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	c = &cappedOutput{limit: 5}
	c.Write([]byte("abc"))
	if c.String() != "abc" {
		t.Fatalf("got %q", c.String())
	}
}

func TestEnsureHostSetupNerdctlWithoutGVisor(t *testing.T) {
	old := cniConfDir
	t.Cleanup(func() { cniConfDir = old })
	cniConfDir = t.TempDir()
	useFakeNetfilter(t, nil)
	writeConflist(t, cniConfDir, "yass-net", `{"plugins":[{"type":"bridge","bridge":"nerdctl1"}]}`)
	writeConflist(t, cniConfDir, "yass-isolated", `{"plugins":[{"type":"bridge","bridge":"nerdctl2"}]}`)

	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "nerdctl"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\ncase \"$*\" in \"network inspect\"*) exit 1 ;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")

	b := NewWithOptions(filepath.Join(bin, "nerdctl"), false)
	v4 := &fakeIptables{existing: map[string]bool{}}
	v6 := &fakeIptables{existing: map[string]bool{}}
	b.iptables, b.ip6tables = v4.run, v6.run
	dataDir := t.TempDir()
	if err := b.EnsureHostSetup(t.Context(), dataDir); err != nil {
		t.Fatal(err)
	}
	if !b.isolated || b.defaultNetwork != "yass-net" || b.defaultGateway != "10.96.0.1" {
		t.Fatalf("a runc nerdctl host must get the isolated setup: %+v", b)
	}
	if b.runtime != "runsc" {
		t.Fatalf("runtime must stay untouched without gVisor, got %q", b.runtime)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "bin")); !os.IsNotExist(err) {
		t.Fatalf("no runsc wrapper may be written without gVisor: %v", err)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{"network create --subnet 10.96.0.0/16 yass-net", "network create --subnet 10.98.0.0/16 --internal yass-isolated"} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("missing %q in:\n%s", want, calls)
		}
	}
	if !bridgeIsGateway(t, "yass-isolated") {
		t.Fatal("yass-isolated bridge must hold the proxy gateway address")
	}
	for _, f := range []*fakeIptables{v4, v6} {
		if !reflect.DeepEqual(f.chains["INPUT"], []string{"-j YASS-INPUT"}) || !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD"}) {
			t.Fatalf("jumps missing: %v", f.chains)
		}
		for _, want := range []string{"-i nerdctl1 -j DROP", "-i nerdctl2 -j DROP"} {
			if !slicesContain(f.chains["YASS-INPUT"], want) {
				t.Fatalf("missing %q in YASS-INPUT: %v", want, f.chains["YASS-INPUT"])
			}
		}
		for _, want := range []string{"-i nerdctl1 -o nerdctl1 -j DROP", "-i nerdctl2 -j DROP", "-o nerdctl2 -j DROP"} {
			if !slicesContain(f.chains["YASS-FORWARD"], want) {
				t.Fatalf("missing %q in YASS-FORWARD: %v", want, f.chains["YASS-FORWARD"])
			}
		}
	}
	args := strings.Join(b.BuildCreateArgs(&protocol.Sandbox{ID: "yx_1", Name: "a", Image: "ubuntu:24.04", VCPUs: 1, MemoryMB: 512, NetworkPolicy: "allow"}), " ")
	if !strings.Contains(args, "--network yass-net") || strings.Contains(args, "--runtime") {
		t.Fatalf("unexpected create args: %s", args)
	}
}

func TestEnsureHostSetupNerdctlGVisorNeedsRunsc(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	b := NewWithOptions(filepath.Join(bin, "nerdctl"), true)
	b.iptables = (&fakeIptables{existing: map[string]bool{}}).run
	if err := b.EnsureHostSetup(t.Context(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "runsc not found") {
		t.Fatalf("expected runsc error, got %v", err)
	}
}

func TestDropJumpsGivesUpOnAFirewallThatNeverChanges(t *testing.T) {
	calls := 0
	stuck := func(context.Context, ...string) error {
		calls++
		return nil
	}
	if err := dropJumps(t.Context(), stuck, "FORWARD", "YASS-FORWARD-NEW"); err == nil || calls != 2*maxJumpCopies {
		t.Fatalf("expected a bounded failure, got %v after %d calls", err, calls)
	}
}

func slicesContain(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestFirewallBlocksMetadataPerFamily(t *testing.T) {
	_, forward := firewallRules([]string{"yassbr-net", "yassbr-iso"}, "yassbr-iso", blockedEgressV4)
	var got []string
	for _, r := range forward {
		got = append(got, strings.Join(r, " "))
	}
	want := []string{
		"-i yassbr-net -o yassbr-net -j DROP",
		"-i yassbr-iso -o yassbr-iso -j DROP",
		"-i yassbr-iso -j DROP",
		"-o yassbr-iso -j DROP",
		"-i yassbr-net -d 169.254.0.0/16 -p udp --dport 53 -j RETURN",
		"-i yassbr-net -d 169.254.0.0/16 -p tcp --dport 53 -j RETURN",
		"-i yassbr-net -d 169.254.0.0/16 -j DROP",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}

	b := NewWithOptions("docker", false)
	v4 := &fakeIptables{existing: map[string]bool{}}
	v6 := &fakeIptables{existing: map[string]bool{}}
	b.iptables, b.ip6tables = v4.run, v6.run
	if err := b.applyFirewalls(t.Context(), []string{"yassbr-net", "yassbr-iso"}, "yassbr-iso"); err != nil {
		t.Fatal(err)
	}
	all4, all6 := strings.Join(v4.calls, "\n"), strings.Join(v6.calls, "\n")
	if !slicesContain(v4.chains["YASS-FORWARD"], "-i yassbr-net -d 169.254.0.0/16 -j DROP") || strings.Contains(all4, "fd00:") {
		t.Fatalf("iptables must block link-local only:\n%s", all4)
	}
	if !slicesContain(v6.chains["YASS-FORWARD"], "-i yassbr-net -d fd00:ec2::254/128 -j DROP") || strings.Contains(all6, "169.254") {
		t.Fatalf("ip6tables must block the IPv6 metadata address only:\n%s", all6)
	}
	for _, all := range []string{all4, all6} {
		if strings.Contains(all, "-i yassbr-iso -d ") {
			t.Fatalf("the isolated bridge drops everything and must get no DNS exception:\n%s", all)
		}
	}

	b = NewWithOptions("docker", false)
	bin := t.TempDir()
	for _, name := range []string{"iptables", "ip6tables"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho \"$@\" >> "+filepath.Join(bin, name+".log")+"\ncase \"$2\" in -C) exit 1 ;; esac\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	if err := b.applyFirewalls(t.Context(), []string{"yassbr-net"}, ""); err != nil {
		t.Fatal(err)
	}
	log4, _ := os.ReadFile(filepath.Join(bin, "iptables.log"))
	log6, _ := os.ReadFile(filepath.Join(bin, "ip6tables.log"))
	if !strings.Contains(string(log4), "-w -A YASS-FORWARD -i yassbr-net -d 169.254.0.0/16 -j DROP") || strings.Contains(string(log4), "fd00:") {
		t.Fatalf("system iptables:\n%s", log4)
	}
	if !strings.Contains(string(log6), "-w -A YASS-FORWARD -i yassbr-net -d fd00:ec2::254/128 -j DROP") || strings.Contains(string(log6), "169.254") {
		t.Fatalf("system ip6tables:\n%s", log6)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(log4)+string(log6)), "\n") {
		if !strings.HasPrefix(line, "-w ") {
			t.Fatalf("every firewall command must wait for the xtables lock, got %q", line)
		}
	}
}

func watchCoverage(t *testing.T, f *fakeIptables, parent, chain string, rules [][]string) {
	t.Helper()
	f.seed()
	if !f.reaches(parent, chain, rules) {
		t.Fatalf("%s must start covered by %s", parent, chain)
	}
	f.after = func(call string) {
		if !f.reaches(parent, chain, rules) {
			t.Fatalf("after %q nothing in %s leads to the full %s rules: %v", call, parent, chain, f.chains)
		}
	}
}

func TestRefreshingFirewallNeverLeavesAGap(t *testing.T) {
	bridges := []string{"yassbr-net", "yassbr-iso"}
	input, forward := firewallRules(bridges, "yassbr-iso", blockedEgressV4)
	f := &fakeIptables{existing: map[string]bool{}}
	if err := applyFirewall(t.Context(), f.run, bridges, "yassbr-iso", blockedEgressV4); err != nil {
		t.Fatal(err)
	}
	if !f.holds("YASS-INPUT", input) || !f.holds("YASS-FORWARD", forward) || len(f.chains["YASS-FORWARD"]) != len(forward) {
		t.Fatalf("chains not filled: %v", f.chains)
	}
	before := len(f.calls)
	f.after = func(call string) {
		if !f.reaches("INPUT", "YASS-INPUT", input) || !f.reaches("FORWARD", "YASS-FORWARD", forward) {
			t.Fatalf("after %q a chain was left open: %v", call, f.chains)
		}
	}
	if err := applyFirewall(t.Context(), f.run, bridges, "yassbr-iso", blockedEgressV4); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) == before {
		t.Fatal("refresh ran no commands")
	}
	if !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD"}) || len(f.chains["YASS-FORWARD"]) != len(forward) || len(f.chains) != 4 {
		t.Fatalf("refresh must end in the same state: %v", f.chains)
	}
}

func TestRefreshingFirewallRecoversFromACrashWithoutAGap(t *testing.T) {
	bridges := []string{"yassbr-net"}
	_, forward := firewallRules(bridges, "", blockedEgressV4)
	seedRules := func(f *fakeIptables, chain string) {
		f.seed()
		f.chains[chain] = nil
		for _, r := range forward {
			f.chains[chain] = append(f.chains[chain], strings.Join(r, " "))
		}
	}

	f := &fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD": true, "-C FORWARD -j YASS-FORWARD": true, "-C FORWARD -j YASS-FORWARD-NEW": true}}
	seedRules(f, "YASS-FORWARD-NEW")
	watchCoverage(t, f, "FORWARD", "YASS-FORWARD", forward)
	if err := fillChain(t.Context(), f.run, "YASS-FORWARD", "FORWARD", forward); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD"}) || len(f.chains["YASS-FORWARD"]) != len(forward) {
		t.Fatalf("crash leftovers not cleaned: %v", f.chains)
	}
	if _, ok := f.chains["YASS-FORWARD-NEW"]; ok {
		t.Fatalf("staging chain left behind: %v", f.chains)
	}

	f = &fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD-NEW": true, "-C FORWARD -j YASS-FORWARD": true}}
	seedRules(f, "YASS-FORWARD")
	f.chains["YASS-FORWARD-NEW"] = []string{strings.Join(forward[0], " ")}
	watchCoverage(t, f, "FORWARD", "YASS-FORWARD", forward)
	if err := fillChain(t.Context(), f.run, "YASS-FORWARD", "FORWARD", forward); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD"}) || len(f.chains["YASS-FORWARD"]) != len(forward) {
		t.Fatalf("half-built staging chain not cleaned: %v", f.chains)
	}
}

func TestPinFirstKeepsTheChainReachableAndEndsOnTop(t *testing.T) {
	rules := [][]string{{"-i", "nerdctl1", "-o", "nerdctl1", "-j", "DROP"}}
	f := &fakeIptables{existing: map[string]bool{"-C FORWARD -j YASS-FORWARD": true}}
	f.seed()
	f.chains["YASS-FORWARD"] = []string{strings.Join(rules[0], " ")}
	watchCoverage(t, f, "FORWARD", "YASS-FORWARD", rules)

	wantTop := []string{"-j YASS-FORWARD-PIN-A", "-j YASS-FORWARD-PIN-B", "-j YASS-FORWARD-PIN-A"}
	for round, top := range wantTop {
		f.chains["FORWARD"] = append([]string{"-j CNI-FORWARD"}, f.chains["FORWARD"]...)
		if err := pinFirst(t.Context(), f.run, "FORWARD", "YASS-FORWARD"); err != nil {
			t.Fatal(err)
		}
		if got := f.chains["FORWARD"]; got[0] != top {
			t.Fatalf("round %d: top rule = %q, want %q (%v)", round, got[0], top, got)
		}
		pins := 0
		for _, r := range f.chains["FORWARD"] {
			if strings.HasPrefix(r, "-j YASS-FORWARD-PIN-") {
				pins++
			}
		}
		if pins != 1 {
			t.Fatalf("round %d: expected one pin jump, got %v", round, f.chains["FORWARD"])
		}
	}
	if !reflect.DeepEqual(f.chains["YASS-FORWARD-PIN-A"], []string{"-j YASS-FORWARD"}) || !reflect.DeepEqual(f.chains["YASS-FORWARD-PIN-B"], []string{"-j YASS-FORWARD"}) {
		t.Fatalf("pin chains must each hold one jump: %v", f.chains)
	}

	f.chains["FORWARD"] = []string{"-j CNI-FORWARD", "-j YASS-FORWARD-PIN-B", "-j YASS-FORWARD-PIN-A", "-j YASS-FORWARD-PIN-B"}
	for range 2 {
		if err := pinFirst(t.Context(), f.run, "FORWARD", "YASS-FORWARD"); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(f.chains["FORWARD"], []string{"-j YASS-FORWARD-PIN-A", "-j CNI-FORWARD"}) {
		t.Fatalf("leftover pins from a crash must clear within two pins: %v", f.chains["FORWARD"])
	}
}

func TestFirewallSequencesDoNotInterleave(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "nerdctl")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := NewWithOptions(cli, false)
	b.isolated = true
	f := &fakeIptables{existing: map[string]bool{"-n -L YASS-FORWARD": true}}
	var guard sync.Mutex
	var owners []int
	b.iptables = func(ctx context.Context, args ...string) error {
		guard.Lock()
		defer guard.Unlock()
		id := ctx.Value(ownerKey{}).(int)
		if len(owners) == 0 || owners[len(owners)-1] != id {
			owners = append(owners, id)
		}
		return f.run(ctx, args...)
	}
	const workers = 8
	var wg sync.WaitGroup
	for i := 1; i <= workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.WithValue(t.Context(), ownerKey{}, i)
			var err error
			if i%2 == 0 {
				err = b.applyFirewalls(ctx, []string{"nerdctl1"}, "")
			} else {
				err = b.pinForward(ctx)
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(owners) != workers {
		t.Fatalf("firewall sequences interleaved: order of callers was %v", owners)
	}
}

type ownerKey struct{}
