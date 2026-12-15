package container

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

const (
	dockerNetName    = "yass-net"
	dockerNetSubnet  = "10.96.0.0/16"
	dockerNetGateway = "10.96.0.1"
	dockerNetBridge  = "yassbr-net"
	isolatedBridge   = "yassbr-iso"

	proxyPort = "7743"

	inputChain   = "YASS-INPUT"
	forwardChain = "YASS-FORWARD"

	stagingSuffix = "-NEW"
	pinSuffixA    = "-PIN-A"
	pinSuffixB    = "-PIN-B"

	maxJumpCopies = 64
)

var (
	blockedEgressV4 = []string{"169.254.0.0/16"}
	blockedEgressV6 = []string{"fd00:ec2::254/128"}
)

var firewallMu sync.Mutex

func ProxyGateways() []string {
	return []string{dockerNetGateway, isolatedNetGateway}
}

var fallbackNameservers = []string{"1.1.1.1", "8.8.8.8"}

var hostResolvConfPaths = []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"}

func (b *Backend) ensureDockerNetworks(ctx context.Context, dataDir string) error {
	resolvPath := filepath.Join(dataDir, "resolv.conf")
	if err := writeSandboxResolvConf(resolvPath, hostResolvConfPaths); err != nil {
		return err
	}
	if err := b.ensureDockerNetwork(ctx, dockerNetName, dockerNetSubnet, dockerNetGateway, dockerNetBridge, false); err != nil {
		return err
	}
	if err := b.ensureDockerNetwork(ctx, isolatedNetName, isolatedNetSubnet, isolatedNetGateway, isolatedBridge, true); err != nil {
		return err
	}
	var bridges []string
	for _, name := range []string{dockerNetName, isolatedNetName} {
		br, err := b.bridgeName(ctx, name)
		if err != nil {
			return err
		}
		bridges = append(bridges, br)
	}
	if err := b.applyFirewalls(ctx, bridges, bridges[1]); err != nil {
		return err
	}
	b.defaultNetwork = dockerNetName
	b.defaultGateway = dockerNetGateway
	b.resolvConf = resolvPath
	b.isolated = true
	return nil
}

type firewall struct {
	run     iptablesFunc
	blocked []string
}

func (b *Backend) firewalls() []firewall {
	if b.iptables != nil {
		fws := []firewall{{run: b.iptables, blocked: blockedEgressV4}}
		if b.ip6tables != nil {
			fws = append(fws, firewall{run: b.ip6tables, blocked: blockedEgressV6})
		}
		return fws
	}
	fws := []firewall{{run: runIptables, blocked: blockedEgressV4}}
	if _, err := exec.LookPath("ip6tables"); err == nil {
		fws = append(fws, firewall{run: firewallCommand("ip6tables"), blocked: blockedEgressV6})
	}
	return fws
}

func (b *Backend) applyFirewalls(ctx context.Context, bridges []string, isolated string) error {
	firewallMu.Lock()
	defer firewallMu.Unlock()
	for _, fw := range b.firewalls() {
		if err := applyFirewall(ctx, fw.run, bridges, isolated, fw.blocked); err != nil {
			return err
		}
	}
	return nil
}

func (b *Backend) pinForward(ctx context.Context) error {
	firewallMu.Lock()
	defer firewallMu.Unlock()
	for _, fw := range b.firewalls() {
		if err := pinFirst(ctx, fw.run, "FORWARD", forwardChain); err != nil {
			return err
		}
	}
	return nil
}

var (
	bridgeNetfilterPath  = "/proc/sys/net/bridge/bridge-nf-call-iptables"
	bridgeNetfilter6Path = "/proc/sys/net/bridge/bridge-nf-call-ip6tables"
)

var loadBridgeNetfilter = func(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "modprobe", "br_netfilter").CombinedOutput()
	if err != nil {
		return fmt.Errorf("modprobe br_netfilter: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func enableBridgeNetfilter(ctx context.Context) error {
	if os.WriteFile(bridgeNetfilterPath, []byte("1"), 0o644) != nil {
		if err := loadBridgeNetfilter(ctx); err != nil {
			return err
		}
		if err := os.WriteFile(bridgeNetfilterPath, []byte("1"), 0o644); err != nil {
			return fmt.Errorf("enable bridge netfilter: %w", err)
		}
	}
	_ = os.WriteFile(bridgeNetfilter6Path, []byte("1"), 0o644)
	return nil
}

func (b *Backend) ensureDockerNetwork(ctx context.Context, name, subnet, gateway, bridge string, internal bool) error {
	if _, err := b.run(ctx, "network", "inspect", name); err == nil {
		return nil
	}
	args := dockerNetworkCreateArgs(name, subnet, gateway, bridge, internal)
	if out, err := b.run(ctx, args...); err != nil {
		return fmt.Errorf("create network %s: %w (%s)", name, err, strings.TrimSpace(out))
	}
	return nil
}

func dockerNetworkCreateArgs(name, subnet, gateway, bridge string, internal bool) []string {
	args := []string{"network", "create",
		"--subnet", subnet,
		"--gateway", gateway,
		"-o", "com.docker.network.bridge.name=" + bridge,
		"-o", "com.docker.network.bridge.enable_icc=false",
	}
	if internal {
		args = append(args, "--internal")
	}
	return append(args, name)
}

func (b *Backend) bridgeName(ctx context.Context, network string) (string, error) {
	out, err := b.run(ctx, "network", "inspect", "-f", `{{.Id}} {{index .Options "com.docker.network.bridge.name"}}`, network)
	if err != nil {
		return "", fmt.Errorf("inspect network %s: %w (%s)", network, err, strings.TrimSpace(out))
	}
	return parseBridgeName(out)
}

func parseBridgeName(inspect string) (string, error) {
	fields := strings.Fields(inspect)
	if len(fields) == 0 {
		return "", fmt.Errorf("network inspect returned nothing")
	}
	if len(fields) > 1 && fields[1] != "<no" {
		return fields[1], nil
	}
	id := fields[0]
	if len(id) < 12 {
		return "", fmt.Errorf("unexpected network id %q", id)
	}
	return "br-" + id[:12], nil
}

func writeSandboxResolvConf(dst string, sources []string) error {
	var content string
	for _, src := range sources {
		if c, ok := sandboxResolvConf(src); ok {
			content = c
			break
		}
	}
	if content == "" {
		for _, ns := range fallbackNameservers {
			content += "nameserver " + ns + "\n"
		}
	}
	if cur, err := os.ReadFile(dst); err == nil && string(cur) == content {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", dst, err)
	}
	return nil
}

func sandboxResolvConf(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	var servers, rest []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "nameserver":
			if !strings.HasPrefix(fields[1], "127.") && fields[1] != "::1" {
				servers = append(servers, "nameserver "+fields[1])
			}
		case "search", "options":
			rest = append(rest, strings.Join(fields, " "))
		}
	}
	if len(servers) == 0 {
		return "", false
	}
	return strings.Join(append(servers, rest...), "\n") + "\n", true
}

type iptablesFunc func(ctx context.Context, args ...string) error

var runIptables = firewallCommand("iptables")

func firewallCommand(bin string) iptablesFunc {
	return func(ctx context.Context, args ...string) error {
		args = append([]string{"-w"}, args...)
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s %s: %w (%s)", bin, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

func firewallRules(bridges []string, isolated string, blocked []string) (input, forward [][]string) {
	for _, br := range bridges {
		input = append(input,
			[]string{"-i", br, "-p", "tcp", "--dport", proxyPort, "-j", "ACCEPT"},
			[]string{"-i", br, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"},
			[]string{"-i", br, "-j", "DROP"},
		)
		forward = append(forward, []string{"-i", br, "-o", br, "-j", "DROP"})
	}
	if isolated != "" {
		forward = append(forward,
			[]string{"-i", isolated, "-j", "DROP"},
			[]string{"-o", isolated, "-j", "DROP"},
		)
	}
	for _, br := range bridges {
		if br == isolated {
			continue
		}
		for _, dst := range blocked {
			forward = append(forward,
				[]string{"-i", br, "-d", dst, "-p", "udp", "--dport", "53", "-j", "RETURN"},
				[]string{"-i", br, "-d", dst, "-p", "tcp", "--dport", "53", "-j", "RETURN"},
				[]string{"-i", br, "-d", dst, "-j", "DROP"},
			)
		}
	}
	return input, forward
}

func applyFirewall(ctx context.Context, ipt iptablesFunc, bridges []string, isolated string, blocked []string) error {
	input, forward := firewallRules(bridges, isolated, blocked)
	if err := fillChain(ctx, ipt, inputChain, "INPUT", input); err != nil {
		return err
	}
	parent := "FORWARD"
	if ipt(ctx, "-n", "-L", "DOCKER-USER") == nil {
		parent = "DOCKER-USER"
	}
	return fillChain(ctx, ipt, forwardChain, parent, forward)
}

func ensureChain(ctx context.Context, ipt iptablesFunc, chain string) error {
	if ipt(ctx, "-n", "-L", chain) == nil {
		return nil
	}
	return ipt(ctx, "-N", chain)
}

func appendRules(ctx context.Context, ipt iptablesFunc, chain string, rules [][]string) error {
	for _, r := range rules {
		if err := ipt(ctx, append([]string{"-A", chain}, r...)...); err != nil {
			return err
		}
	}
	return nil
}

func dropJumps(ctx context.Context, ipt iptablesFunc, parent, chain string) error {
	for range maxJumpCopies {
		if ipt(ctx, "-C", parent, "-j", chain) != nil {
			return nil
		}
		if err := ipt(ctx, "-D", parent, "-j", chain); err != nil {
			return err
		}
	}
	return fmt.Errorf("%s still jumps to %s after %d removals", parent, chain, maxJumpCopies)
}

func fillChain(ctx context.Context, ipt iptablesFunc, chain, parent string, rules [][]string) error {
	staging := chain + stagingSuffix
	if err := ensureChain(ctx, ipt, staging); err != nil {
		return err
	}
	if err := appendRules(ctx, ipt, staging, rules); err != nil {
		return err
	}
	if err := ipt(ctx, "-I", parent, "1", "-j", staging); err != nil {
		return err
	}
	if err := ensureChain(ctx, ipt, chain); err != nil {
		return err
	}
	if err := ipt(ctx, "-F", chain); err != nil {
		return err
	}
	if err := appendRules(ctx, ipt, chain, rules); err != nil {
		return err
	}
	if ipt(ctx, "-C", parent, "-j", chain) != nil {
		if err := ipt(ctx, "-I", parent, "1", "-j", chain); err != nil {
			return err
		}
	}
	if err := dropJumps(ctx, ipt, parent, staging); err != nil {
		return err
	}
	if err := ipt(ctx, "-F", staging); err != nil {
		return err
	}
	_ = ipt(ctx, "-X", staging)
	return nil
}

func pinFirst(ctx context.Context, ipt iptablesFunc, parent, chain string) error {
	next, prev := chain+pinSuffixA, chain+pinSuffixB
	if ipt(ctx, "-C", parent, "-j", next) == nil {
		next, prev = prev, next
	}
	if err := ensureChain(ctx, ipt, next); err != nil {
		return err
	}
	if ipt(ctx, "-C", next, "-j", chain) != nil {
		if err := ipt(ctx, "-A", next, "-j", chain); err != nil {
			return err
		}
	}
	if err := ipt(ctx, "-I", parent, "1", "-j", next); err != nil {
		return err
	}
	return dropJumps(ctx, ipt, parent, prev)
}
