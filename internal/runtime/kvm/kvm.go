package kvm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const GuestVsockPort = 7744

type Config struct {
	DataDir    string
	ZFSPool    string
	KernelPath string
	BaseZvol   string
	Bridge     string
	DenyBridge string
	GatewayIP  string
}

type VMState struct {
	ID            string `json:"id"`
	CID           uint32 `json:"cid"`
	IP            string `json:"ip"`
	TAP           string `json:"tap"`
	Zvol          string `json:"zvol"`
	NetworkPolicy string `json:"network_policy"`
}

type Backend struct {
	cfg    Config
	chBin  string
	zfsBin string
	mu     sync.Mutex
}

func Available() bool {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return false
	}
	if _, err := exec.LookPath("cloud-hypervisor"); err != nil {
		return false
	}
	if _, err := exec.LookPath("zfs"); err != nil {
		return false
	}
	return true
}

func New(cfg Config) (*Backend, error) {
	if !Available() {
		return nil, errors.New("kvm backend requires /dev/kvm, cloud-hypervisor, and zfs")
	}
	return NewUnchecked(cfg)
}

func NewUnchecked(cfg Config) (*Backend, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "/var/lib/yass/kvm"
	}
	if cfg.ZFSPool == "" {
		cfg.ZFSPool = "yasspool"
	}
	if cfg.KernelPath == "" {
		cfg.KernelPath = "/var/lib/yass/vmlinux"
	}
	if cfg.BaseZvol == "" {
		cfg.BaseZvol = cfg.ZFSPool + "/base@clean"
	}
	if cfg.Bridge == "" {
		cfg.Bridge = "yassbr0"
	}
	if cfg.DenyBridge == "" {
		cfg.DenyBridge = "yassbr-deny"
	}
	if cfg.GatewayIP == "" {
		cfg.GatewayIP = "10.99.0.1"
	}
	chBin, _ := exec.LookPath("cloud-hypervisor")
	zfsBin, _ := exec.LookPath("zfs")
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, err
	}
	return &Backend{cfg: cfg, chBin: chBin, zfsBin: zfsBin}, nil
}

func (b *Backend) Name() string { return "microVM" }

type IPTablesRule struct {
	Table string
	Chain string
	Spec  []string
	Front bool
}

func HostNetworkIPTablesRules(bridge, denyBridge, defaultIf string, hasDockerUser bool) []IPTablesRule {
	fwdChain := "FORWARD"
	if hasDockerUser {
		fwdChain = "DOCKER-USER"
	}
	var rules []IPTablesRule
	if defaultIf != "" {
		rules = append(rules,
			IPTablesRule{
				Table: "nat",
				Chain: "POSTROUTING",
				Spec:  []string{"-s", "10.99.0.0/16", "-o", defaultIf, "-j", "MASQUERADE"},
			},
			IPTablesRule{
				Table: "filter",
				Chain: fwdChain,
				Spec:  []string{"-i", bridge, "-o", defaultIf, "-j", "ACCEPT"},
				Front: hasDockerUser,
			},
			IPTablesRule{
				Table: "filter",
				Chain: fwdChain,
				Spec:  []string{"-i", defaultIf, "-o", bridge, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"},
				Front: hasDockerUser,
			},
		)
	}
	rules = append(rules,
		IPTablesRule{
			Table: "filter",
			Chain: fwdChain,
			Spec:  []string{"-i", denyBridge, "-j", "DROP"},
			Front: hasDockerUser,
		},
		IPTablesRule{
			Table: "filter",
			Chain: "INPUT",
			Spec:  []string{"-i", denyBridge, "-p", "tcp", "--dport", "7743", "-j", "ACCEPT"},
		},
		IPTablesRule{
			Table: "filter",
			Chain: "INPUT",
			Spec:  []string{"-i", denyBridge, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"},
		},
		IPTablesRule{
			Table: "filter",
			Chain: "INPUT",
			Spec:  []string{"-i", denyBridge, "-j", "DROP"},
		},
	)
	return rules
}

func (b *Backend) EnsureHostNetwork(ctx context.Context) error {
	if err := ensureBridge(ctx, b.cfg.Bridge, b.cfg.GatewayIP+"/16"); err != nil {
		return err
	}
	if err := ensureBridge(ctx, b.cfg.DenyBridge, "10.97.0.1/16"); err != nil {
		return err
	}
	_ = exec.CommandContext(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1").Run()
	defaultIf := detectDefaultInterface(ctx)
	hasDockerUser := exec.CommandContext(ctx, "iptables", "-n", "-L", "DOCKER-USER").Run() == nil
	for _, r := range HostNetworkIPTablesRules(b.cfg.Bridge, b.cfg.DenyBridge, defaultIf, hasDockerUser) {
		checkArgs := append([]string{"-t", r.Table, "-C", r.Chain}, r.Spec...)
		if exec.CommandContext(ctx, "iptables", checkArgs...).Run() == nil {
			continue
		}
		var applyArgs []string
		if r.Front {
			applyArgs = append([]string{"-t", r.Table, "-I", r.Chain, "1"}, r.Spec...)
		} else {
			applyArgs = append([]string{"-t", r.Table, "-A", r.Chain}, r.Spec...)
		}
		if out, err := exec.CommandContext(ctx, "iptables", applyArgs...).CombinedOutput(); err != nil {
			return fmt.Errorf("iptables %v: %v (%s)", applyArgs, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func ensureBridge(ctx context.Context, name, cidr string) error {
	if exec.CommandContext(ctx, "ip", "link", "show", name).Run() != nil {
		if out, err := exec.CommandContext(ctx, "ip", "link", "add", "name", name, "type", "bridge").CombinedOutput(); err != nil {
			return fmt.Errorf("create bridge %s: %v (%s)", name, err, strings.TrimSpace(string(out)))
		}
	}
	_ = exec.CommandContext(ctx, "ip", "addr", "replace", cidr, "dev", name).Run()
	if out, err := exec.CommandContext(ctx, "ip", "link", "set", name, "up").CombinedOutput(); err != nil {
		return fmt.Errorf("bring up bridge %s: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func detectDefaultInterface(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "ip", "route", "show", "default").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	for i := 0; i < len(fields)-1; i++ {
		if fields[i] == "dev" {
			return fields[i+1]
		}
	}
	return ""
}

func (b *Backend) zvolName(id string) string  { return fmt.Sprintf("%s/sbx-%s", b.cfg.ZFSPool, id) }
func (b *Backend) apiSock(id string) string   { return filepath.Join(b.cfg.DataDir, id+".api.sock") }
func (b *Backend) vsockPath(id string) string { return filepath.Join(b.cfg.DataDir, id+".vsock") }
func (b *Backend) statePath(id string) string { return filepath.Join(b.cfg.DataDir, id+".state.json") }
func (b *Backend) hibernateDir(id string) string {
	return filepath.Join(b.cfg.DataDir, id+".hibernate")
}

func (b *Backend) AllocateState(id, netPolicy string) (*VMState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	usedCIDs := make(map[uint32]bool)
	usedIPs := make(map[string]bool)

	entries, _ := os.ReadDir(b.cfg.DataDir)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".state.json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(b.cfg.DataDir, e.Name()))
		if err != nil {
			continue
		}
		var st VMState
		if json.Unmarshal(raw, &st) == nil {
			usedCIDs[st.CID] = true
			usedIPs[st.IP] = true
		}
	}

	var cid uint32 = 3
	for usedCIDs[cid] {
		cid++
	}

	subnetPrefix := "10.99"
	if netPolicy == "deny" {
		subnetPrefix = "10.97"
	}
	var ip string
	for host := 2; host < 65000; host++ {
		cand := fmt.Sprintf("%s.%d.%d", subnetPrefix, host/254, (host%254)+2)
		if !usedIPs[cand] {
			ip = cand
			break
		}
	}
	if ip == "" {
		return nil, errors.New("exhausted VM IP pool")
	}

	short := id
	if len(short) > 10 {
		short = short[len(short)-10:]
	}
	st := &VMState{
		ID:            id,
		CID:           cid,
		IP:            ip,
		TAP:           "ytap-" + short,
		Zvol:          b.zvolName(id),
		NetworkPolicy: netPolicy,
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(b.statePath(id), raw, 0o600); err != nil {
		return nil, err
	}
	return st, nil
}

func (b *Backend) LoadState(id string) (*VMState, error) {
	raw, err := os.ReadFile(b.statePath(id))
	if err != nil {
		return nil, err
	}
	var st VMState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (b *Backend) Create(ctx context.Context, sb *protocol.Sandbox) error {
	st, err := b.AllocateState(sb.ID, sb.NetworkPolicy)
	if err != nil {
		return err
	}

	srcSnap := b.cfg.BaseZvol
	if strings.Contains(sb.Image, "@") {
		srcSnap = sb.Image
	}
	if out, err := exec.CommandContext(ctx, b.zfsBin, "clone", srcSnap, st.Zvol).CombinedOutput(); err != nil {
		_ = os.Remove(b.statePath(sb.ID))
		return fmt.Errorf("zfs clone %s -> %s: %w (%s)", srcSnap, st.Zvol, err, strings.TrimSpace(string(out)))
	}

	bridge := b.cfg.Bridge
	if sb.NetworkPolicy == "deny" {
		bridge = b.cfg.DenyBridge
	}
	if err := setupTAP(ctx, st.TAP, bridge); err != nil {
		_ = os.Remove(b.statePath(sb.ID))
		return err
	}

	sock := b.apiSock(sb.ID)
	_ = os.Remove(sock)
	cmd := exec.Command(b.chBin, "--api-socket", sock)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cloud-hypervisor: %w", err)
	}

	for range 20 {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	gw := b.cfg.GatewayIP
	if sb.NetworkPolicy == "deny" {
		gw = "10.97.0.1"
	}
	cmdline := fmt.Sprintf("console=ttyS0 root=/dev/vda rw init=/sbin/init ip=%s::%s:255.255.0.0::eth0:off", st.IP, gw)
	vmCfg := map[string]any{
		"cpus":   map[string]any{"boot_vcpus": sb.VCPUs, "max_vcpus": sb.VCPUs},
		"memory": map[string]any{"size": int64(sb.MemoryMB) * 1024 * 1024, "shared": true},
		"payload": map[string]any{
			"kernel":  b.cfg.KernelPath,
			"cmdline": cmdline,
		},
		"disks": []map[string]any{
			{"path": "/dev/zvol/" + st.Zvol},
		},
		"net": []map[string]any{
			{"tap": st.TAP},
		},
		"vsock": map[string]any{
			"cid":    st.CID,
			"socket": b.vsockPath(sb.ID),
		},
	}
	if err := b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.create", vmCfg); err != nil {
		return err
	}
	return b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.boot", nil)
}

func (b *Backend) Start(ctx context.Context, id string) error {
	sock := b.apiSock(id)
	if _, err := os.Stat(sock); err == nil {
		if err := b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.resume", nil); err == nil {
			return nil
		}
	}
	hibDir := b.hibernateDir(id)
	if _, err := os.Stat(hibDir); err != nil {
		return fmt.Errorf("sandbox %s is not paused or hibernated", id)
	}
	st, err := b.LoadState(id)
	if err != nil {
		return fmt.Errorf("load vm state %s: %w", id, err)
	}
	bridge := b.cfg.Bridge
	if st.NetworkPolicy == "deny" {
		bridge = b.cfg.DenyBridge
	}
	if err := setupTAP(ctx, st.TAP, bridge); err != nil {
		return err
	}
	_ = os.Remove(sock)
	_ = os.Remove(b.vsockPath(id))
	cmd := exec.Command(b.chBin, "--api-socket", sock)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cloud-hypervisor for restore: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	for i := 0; i < 40; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := b.RestoreFromDir(ctx, sock, hibDir); err != nil {
		return err
	}
	_ = os.RemoveAll(hibDir)
	return nil
}

func (b *Backend) RestoreFromDir(ctx context.Context, sock, hibDir string) error {
	payload := map[string]any{"source_url": "file://" + hibDir}
	if err := b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.restore", payload); err != nil {
		return err
	}
	return b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.resume", nil)
}

func (b *Backend) Stop(ctx context.Context, id string) error {
	sock := b.apiSock(id)
	hibDir := b.hibernateDir(id)
	if err := b.HibernateToDir(ctx, sock, hibDir); err != nil {
		return err
	}
	_ = os.Remove(sock)
	_ = os.Remove(b.vsockPath(id))
	if st, err := b.LoadState(id); err == nil {
		_, _ = exec.CommandContext(ctx, "ip", "link", "del", st.TAP).CombinedOutput()
	}
	return nil
}

func (b *Backend) HibernateToDir(ctx context.Context, sock, hibDir string) error {
	if err := b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.pause", nil); err != nil {
		return err
	}
	_ = os.RemoveAll(hibDir)
	if err := os.MkdirAll(hibDir, 0o750); err != nil {
		return err
	}
	payload := map[string]any{"destination_url": "file://" + hibDir}
	if err := b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.snapshot", payload); err != nil {
		return err
	}
	return b.chCall(ctx, sock, http.MethodPut, "/api/v1/vm.shutdown", nil)
}

func (b *Backend) Delete(ctx context.Context, id string) error {
	st, _ := b.LoadState(id)
	_ = b.chCall(ctx, b.apiSock(id), http.MethodPut, "/api/v1/vm.shutdown", nil)
	_ = os.Remove(b.apiSock(id))
	_ = os.Remove(b.vsockPath(id))
	_ = os.RemoveAll(b.hibernateDir(id))
	if st != nil {
		_, _ = exec.CommandContext(ctx, "ip", "link", "del", st.TAP).CombinedOutput()
		_, _ = exec.CommandContext(ctx, b.zfsBin, "destroy", "-r", st.Zvol).CombinedOutput()
	} else {
		_, _ = exec.CommandContext(ctx, b.zfsBin, "destroy", "-r", b.zvolName(id)).CombinedOutput()
	}
	_ = os.Remove(b.statePath(id))
	return nil
}

func (b *Backend) Exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	guestClient := VsockHTTPClient(b.vsockPath(id), GuestVsockPort)
	body, _ := json.Marshal(req)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://yass-guest/exec", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := guestClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("kvm guest exec: %w", err)
	}
	defer resp.Body.Close()
	var out protocol.ExecResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (b *Backend) Snapshot(ctx context.Context, sandboxID string, snapRef string) error {
	target := fmt.Sprintf("%s@%s", b.zvolName(sandboxID), sanitizeSnap(snapRef))
	if out, err := exec.CommandContext(ctx, b.zfsBin, "snapshot", target).CombinedOutput(); err != nil {
		return fmt.Errorf("zfs snapshot %s: %w (%s)", target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (b *Backend) IP(ctx context.Context, id string) (string, error) {
	st, err := b.LoadState(id)
	if err != nil {
		return "", fmt.Errorf("load vm state %s: %w", id, err)
	}
	return st.IP, nil
}

func (b *Backend) ListeningPorts(ctx context.Context, id string) ([]int, error) {
	guestClient := VsockHTTPClient(b.vsockPath(id), GuestVsockPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://yass-guest/ports", nil)
	if err != nil {
		return nil, err
	}
	resp, err := guestClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Ports []int `json:"ports"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Ports, nil
}

func (b *Backend) IsRunning(ctx context.Context, id string) bool {
	if _, err := os.Stat(b.apiSock(id)); err != nil {
		return false
	}
	return b.chCall(ctx, b.apiSock(id), http.MethodGet, "/api/v1/vm.info", nil) == nil
}

func DialHybridVsock(ctx context.Context, sockPath string, port int) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", port); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("vsock handshake read: %w", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		_ = conn.Close()
		return nil, fmt.Errorf("vsock handshake rejected: %s", strings.TrimSpace(line))
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, r: br}, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func VsockHTTPClient(sockPath string, port int) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return DialHybridVsock(ctx, sockPath, port)
			},
		},
		Timeout: 60 * time.Second,
	}
}

func setupTAP(ctx context.Context, tapName, bridge string) error {
	cmds := [][]string{
		{"ip", "tuntap", "add", "dev", tapName, "mode", "tap"},
		{"ip", "link", "set", tapName, "master", bridge},
		{"ip", "link", "set", tapName, "up"},
	}
	for _, c := range cmds {
		if out, err := exec.CommandContext(ctx, c[0], c[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w (%s)", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func (b *Backend) chCall(ctx context.Context, sock, method, path string, payload any) error {
	var body *bytes.Reader
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := unixHTTPClient(sock).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("cloud-hypervisor %s %s: status %d", method, path, resp.StatusCode)
	}
	return nil
}

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
		Timeout: 10 * time.Second,
	}
}

func sanitizeSnap(ref string) string {
	ref = strings.NewReplacer("/", "-", ":", "-", "@", "-").Replace(ref)
	return strings.Trim(ref, "-")
}
