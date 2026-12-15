package bootstrap

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/tunnel"
	"golang.org/x/crypto/ssh"
)

const systemdUnit = `[Unit]
Description=yass Linux Host Daemon
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/yassd --listen 127.0.0.1:7742 --data-dir /var/lib/yass --token-file /etc/yass/token
Restart=always
RestartSec=2
TimeoutStopSec=5
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
`

// Options controls `yass init`.
type Options struct {
	Name       string
	Host       string
	Port       int
	User       string
	Identity   string
	BinaryDir  string // directory containing yassd-linux-{amd64,arm64}
	Provider   string
	InstanceID string
}

// ResolveLima reads ~/.lima/<vmName>/ssh.config and populates SSH options.
func ResolveLima(vmName string) (Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Options{}, err
	}
	cfgPath := filepath.Join(home, ".lima", vmName, "ssh.config")
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		// Fallback to `limactl show-ssh --format=config` for older Lima versions
		out, cmdErr := exec.Command("limactl", "show-ssh", "--format=config", vmName).CombinedOutput()
		if cmdErr != nil {
			return Options{}, fmt.Errorf("read %s: %w (limactl fallback failed: %s)", cfgPath, err, strings.TrimSpace(string(out)))
		}
		b = out
	}

	opts := Options{
		Name:       vmName,
		Host:       "127.0.0.1",
		Port:       22,
		Provider:   "lima",
		InstanceID: vmName,
	}

	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), `"`)
		switch strings.ToLower(key) {
		case "hostname":
			opts.Host = val
		case "port":
			opts.Port, _ = strconv.Atoi(val)
		case "user":
			opts.User = val
		case "identityfile":
			opts.Identity = val
		}
	}
	return opts, nil
}

func serverConfigFromOptions(opts Options) config.ServerConfig {
	if opts.Name == "" {
		opts.Name = "default"
	}
	if opts.Port == 0 {
		opts.Port = 22
	}
	if opts.User == "" {
		opts.User = "root"
	}
	return config.ServerConfig{
		Name:       opts.Name,
		Host:       opts.Host,
		Port:       opts.Port,
		User:       opts.User,
		Identity:   opts.Identity,
		DaemonPort: 7742,
		Provider:   opts.Provider,
		InstanceID: opts.InstanceID,
	}
}

// Run installs yassd on the target Linux host, starts it via systemd, and saves local config.
func Run(ctx context.Context, opts Options) (*config.ServerConfig, error) {
	srv := serverConfigFromOptions(opts)

	fmt.Printf("→ Connecting to %s@%s:%d...\n", srv.User, srv.Host, srv.Port)
	sshClient, err := tunnel.DialSSH(srv)
	if err != nil {
		return nil, err
	}
	defer sshClient.Close()

	// 1. Detect remote architecture
	archRaw, err := runRemote(sshClient, "uname -m")
	if err != nil {
		return nil, fmt.Errorf("detect remote arch: %w", err)
	}
	if _, serr := runRemote(sshClient, "sudo -n true"); serr != nil {
		return nil, fmt.Errorf("%s", RemoteSudoHint(srv.User, srv.Host))
	}
	goArch, err := mapArch(strings.TrimSpace(archRaw))
	if err != nil {
		return nil, err
	}
	fmt.Printf("→ Detected Linux %s\n", goArch)

	// 2. Locate cross-compiled yassd binary
	binPath, err := findDaemonBinary(opts.BinaryDir, goArch)
	if err != nil {
		return nil, err
	}
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		return nil, err
	}

	// 3. Upload yassd binary over SSH stdin
	fmt.Printf("→ Uploading %s (%.1f MB)...\n", filepath.Base(binPath), float64(len(binBytes))/(1024*1024))
	remoteTmp, err := uploadTemp(sshExec(sshClient), binBytes)
	if err != nil {
		return nil, fmt.Errorf("upload yassd: %w", err)
	}

	// 4. Install container runtime if missing + yassd systemd unit + start service
	fmt.Println("→ Ensuring container runtime & installing yassd systemd service...")
	installScript := remoteInstallScript(remoteTmp)

	tokOut, err := runRemote(sshClient, installScript)
	if err != nil {
		removeRemoteTemp(sshExec(sshClient), remoteTmp)
		return nil, fmt.Errorf("install yassd service: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(tokOut), "\n")
	srv.Token = strings.TrimSpace(lines[len(lines)-1])
	if !strings.HasPrefix(srv.Token, "yass_") {
		return nil, fmt.Errorf("unexpected token output from host: %q", tokOut)
	}

	// 5. Save config locally
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	cfg.Servers[srv.Name] = srv
	cfg.ActiveServer = srv.Name
	if err := config.Save(cfg); err != nil {
		return nil, err
	}

	// 6. Verify health over encrypted SSH tunnel
	fmt.Println("→ Verifying yassd over encrypted tunnel...")
	tc, err := tunnel.Connect(srv)
	if err != nil {
		return nil, err
	}
	defer tc.Close()

	var healthErr error
	for range 10 {
		h, err := tc.Health(ctx)
		if err == nil {
			fmt.Printf("✓ Connected! %s (%s/%s, %d vCPU, %d MB RAM, KVM=%v, runtime=%s)\n",
				h.Host.Hostname, h.Host.OS, h.Host.Arch, h.Host.CPUs, h.Host.MemoryTotalMB, h.Host.HasKVM, h.RuntimeName())
			return &srv, nil
		}
		healthErr = err
		time.Sleep(300 * time.Millisecond)
	}
	return nil, fmt.Errorf("yassd health check failed: %w", healthErr)
}

func InitLocal(ctx context.Context, opts Options) (*config.ServerConfig, error) {
	if goruntime.GOOS != "linux" {
		return nil, fmt.Errorf("--local is only supported on Linux and Windows WSL2 (on macOS use `yass init --lima yass-dev`)")
	}
	if opts.Name == "" {
		opts.Name = "local"
	}

	sudoAuth := exec.CommandContext(ctx, "sudo", "-v")
	sudoAuth.Stdin = os.Stdin
	sudoAuth.Stdout = os.Stdout
	sudoAuth.Stderr = os.Stderr
	if err := sudoAuth.Run(); err != nil {
		return nil, fmt.Errorf("sudo authentication required: %w", err)
	}

	onWSL := IsWSL()
	if onWSL {
		if _, err := os.Stat("/run/systemd/system"); err != nil {
			existingBytes, _ := os.ReadFile("/etc/wsl.conf")
			merged := MergeWSLConf(string(existingBytes))
			writeCmd := exec.CommandContext(ctx, "sudo", "-n", "tee", "/etc/wsl.conf")
			writeCmd.Stdin = strings.NewReader(merged)
			writeCmd.Stdout = nil
			writeCmd.Stderr = os.Stderr
			if werr := writeCmd.Run(); werr != nil {
				return nil, fmt.Errorf("write /etc/wsl.conf: %w", werr)
			}
			fmt.Println("→ Enabled systemd in /etc/wsl.conf.")
			fmt.Println("  Run this once from Windows PowerShell:")
			fmt.Println("    wsl --shutdown")
			fmt.Println("  Then reopen Ubuntu and run:")
			fmt.Println("    yass init --local")
			return nil, nil
		}
	}

	binPath, err := findLocalDaemonBinary(opts.BinaryDir, goruntime.GOARCH)
	if err != nil {
		return nil, err
	}
	fmt.Printf("→ Bootstrapping local Linux/WSL2 host using %s...\n", binPath)

	script := localInstallScript(onWSL, binPath)

	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("local bootstrap failed: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	tok := strings.TrimSpace(lines[len(lines)-1])
	if !strings.HasPrefix(tok, "yass_") {
		return nil, fmt.Errorf("unexpected token output from local host: %q", string(out))
	}

	srv := config.ServerConfig{
		Name:       opts.Name,
		Host:       "127.0.0.1",
		DaemonPort: 7742,
		Token:      tok,
		Provider:   "local",
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	cfg.Servers[srv.Name] = srv
	cfg.ActiveServer = srv.Name
	if err := config.Save(cfg); err != nil {
		return nil, err
	}

	fmt.Println("→ Verifying local yassd on 127.0.0.1:7742...")
	tc, err := tunnel.Connect(srv)
	if err != nil {
		return nil, fmt.Errorf("verify local yassd: %w", err)
	}
	defer tc.Close()
	var healthErr error
	for range 10 {
		h, err := tc.Health(ctx)
		if err == nil {
			fmt.Printf("✓ Connected! %s (%s/%s, %d vCPU, %d MB RAM, KVM=%v, runtime=%s)\n",
				h.Host.Hostname, h.Host.OS, h.Host.Arch, h.Host.CPUs, h.Host.MemoryTotalMB, h.Host.HasKVM, h.RuntimeName())
			return &srv, nil
		}
		healthErr = err
		time.Sleep(300 * time.Millisecond)
	}
	return nil, fmt.Errorf("local yassd health check failed: %w", healthErr)
}

const (
	gvisorVersion     = "20261130.0"
	gvisorSHA512AMD64 = "8f8f9763dc3dc7df0962ad1cd694d06542154f9b56bfc5d385d94efb698a55e5bef9835841840f173725c3a8f029c33d786f6902225dbd05edeb5984fa2c2a55"
	gvisorSHA512ARM64 = "a4b84d18a5908a9aecf9fc4267d0832d8232a7cb199bd0b29a71c7f08aace9935a2fc98f543b29ac1479524a59a2837ba5e1716d2cf81cf1d0714cb83d07c617"

	isolatedNetworkName    = "yass-isolated"
	isolatedNetworkSubnet  = "10.98.0.0/16"
	isolatedNetworkGateway = "10.98.0.1"
	isolatedNetworkBridge  = "yassbr-iso"
)

func gvisorInstallScript(sudo string) string {
	return strings.ReplaceAll(`if ! command -v runsc >/dev/null 2>&1; then
  GVISOR_VERSION="`+gvisorVersion+`"
  ARCH=$(uname -m)
  EXPECTED_SHA512=""
  if [ "$ARCH" = "x86_64" ]; then
    EXPECTED_SHA512="`+gvisorSHA512AMD64+`"
  elif [ "$ARCH" = "aarch64" ]; then
    EXPECTED_SHA512="`+gvisorSHA512ARM64+`"
  fi
  if [ -n "$EXPECTED_SHA512" ] && ! command -v bzip2 >/dev/null 2>&1; then
    if command -v apt-get >/dev/null 2>&1; then
      export DEBIAN_FRONTEND=noninteractive
      {{SUDO}} apt-get update -qq
      {{SUDO}} apt-get install -y -qq bzip2 >/dev/null
    elif command -v pacman >/dev/null 2>&1; then
      {{SUDO}} pacman -S --noconfirm --needed bzip2 >/dev/null
    elif command -v dnf >/dev/null 2>&1; then
      {{SUDO}} dnf install -y -q bzip2 >/dev/null
    fi
  fi
  if [ -n "$EXPECTED_SHA512" ]; then
    BASE_URL="https://storage.googleapis.com/gvisor/releases/release/${GVISOR_VERSION}/${ARCH}"
    GVISOR_TMP=$(mktemp -d)
    if curl -fsSL "${BASE_URL}/gvisor.tar.bz2" -o "${GVISOR_TMP}/gvisor.tar.bz2"; then
      if echo "${EXPECTED_SHA512}  ${GVISOR_TMP}/gvisor.tar.bz2" | sha512sum -c - >/dev/null 2>&1; then
        {{SUDO}} tar -xjf "${GVISOR_TMP}/gvisor.tar.bz2" -C /usr/local/bin
      fi
    fi
    rm -rf "$GVISOR_TMP"
  fi
fi
`, "{{SUDO}}", sudo)
}

func isolatedNetworkScript(docker string) string {
	return docker + " network inspect " + isolatedNetworkName + " >/dev/null 2>&1 || " + docker +
		" network create --internal --subnet " + isolatedNetworkSubnet + " --gateway " + isolatedNetworkGateway +
		" -o com.docker.network.bridge.name=" + isolatedNetworkBridge +
		" -o com.docker.network.bridge.enable_icc=false " + isolatedNetworkName + " >/dev/null 2>&1 || true\n"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func remoteInstallScript(uploadedPath string) string {
	return `set -e
if ! command -v docker >/dev/null 2>&1 && ! command -v nerdctl >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then
    export DEBIAN_FRONTEND=noninteractive
    sudo apt-get update -qq
    sudo apt-get install -y -qq docker.io curl bzip2 iptables iproute2 >/dev/null
    sudo systemctl enable --now docker
  elif command -v pacman >/dev/null 2>&1; then
    sudo pacman -S --noconfirm --needed docker curl bzip2 iproute2 >/dev/null
    if ! command -v iptables >/dev/null 2>&1; then
      sudo pacman -S --noconfirm --needed iptables-nft >/dev/null 2>&1 || sudo pacman -S --noconfirm --needed iptables >/dev/null
    fi
    sudo systemctl enable --now docker
  elif command -v dnf >/dev/null 2>&1; then
    sudo dnf install -y -q docker curl bzip2 iptables iproute >/dev/null
    sudo systemctl enable --now docker
  else
    echo "no supported package manager to auto-install docker; install docker or containerd+nerdctl first" >&2
    exit 1
  fi
fi
` + gvisorInstallScript("sudo") + `if command -v runsc >/dev/null 2>&1 && command -v docker >/dev/null 2>&1; then
  if ! sudo grep -q '"--overlay2=none"' /etc/docker/daemon.json 2>/dev/null; then
    sudo "$(command -v runsc)" install -- --overlay2=none >/dev/null 2>&1 || true
    sudo systemctl restart docker 2>/dev/null || true
  fi
fi
if command -v docker >/dev/null 2>&1 && sudo docker info >/dev/null 2>&1; then
  ` + isolatedNetworkScript("sudo docker") + `fi
if [ -e /dev/kvm ]; then
  sudo ip link show yassbr0 >/dev/null 2>&1 || (sudo ip link add name yassbr0 type bridge && sudo ip addr replace 10.99.0.1/16 dev yassbr0 && sudo ip link set yassbr0 up)
  sudo ip link show yassbr-deny >/dev/null 2>&1 || (sudo ip link add name yassbr-deny type bridge && sudo ip addr replace 10.97.0.1/16 dev yassbr-deny && sudo ip link set yassbr-deny up)
  sudo sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
  FWD_CHAIN="FORWARD"
  if sudo iptables -n -L DOCKER-USER >/dev/null 2>&1; then
    FWD_CHAIN="DOCKER-USER"
  fi
  DEFAULT_IF=$(ip route show default | awk '/default/ {print $5; exit}')
  if [ -n "$DEFAULT_IF" ]; then
    sudo iptables -t nat -C POSTROUTING -s 10.99.0.0/16 -o "$DEFAULT_IF" -j MASQUERADE 2>/dev/null || sudo iptables -t nat -A POSTROUTING -s 10.99.0.0/16 -o "$DEFAULT_IF" -j MASQUERADE
    sudo iptables -C "$FWD_CHAIN" -i yassbr0 -o "$DEFAULT_IF" -j ACCEPT 2>/dev/null || sudo iptables -I "$FWD_CHAIN" 1 -i yassbr0 -o "$DEFAULT_IF" -j ACCEPT
    sudo iptables -C "$FWD_CHAIN" -i "$DEFAULT_IF" -o yassbr0 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT 2>/dev/null || sudo iptables -I "$FWD_CHAIN" 1 -i "$DEFAULT_IF" -o yassbr0 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
  fi
  sudo iptables -C "$FWD_CHAIN" -i yassbr-deny -j DROP 2>/dev/null || sudo iptables -I "$FWD_CHAIN" 1 -i yassbr-deny -j DROP
  sudo iptables -C INPUT -i yassbr-deny -p tcp --dport 7743 -j ACCEPT 2>/dev/null || sudo iptables -A INPUT -i yassbr-deny -p tcp --dport 7743 -j ACCEPT
  sudo iptables -C INPUT -i yassbr-deny -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT 2>/dev/null || sudo iptables -A INPUT -i yassbr-deny -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
  sudo iptables -C INPUT -i yassbr-deny -j DROP 2>/dev/null || sudo iptables -A INPUT -i yassbr-deny -j DROP
fi
sudo install -m 0755 ` + shellQuote(uploadedPath) + ` /usr/local/bin/yassd
rm -f -- ` + shellQuote(uploadedPath) + `
sudo mkdir -p /var/lib/yass /etc/yass
if systemctl list-unit-files | grep -q '^containerd.service'; then
  sudo systemctl enable --now containerd
fi
if systemctl list-unit-files | grep -q '^docker.service'; then
  sudo systemctl enable --now docker
fi
if [ -d /etc/needrestart ]; then
  sudo mkdir -p /etc/needrestart/conf.d
  cat <<'NEEDRESTART' | sudo tee /etc/needrestart/conf.d/yass.conf >/dev/null
$nrconf{override_rc}{qr(^yassd\.service$)} = 0;
$nrconf{override_rc}{qr(^yass-docker\.service$)} = 0;
$nrconf{override_rc}{qr(^docker\.service$)} = 0;
$nrconf{override_rc}{qr(^containerd\.service$)} = 0;
NEEDRESTART
fi
cat <<'EOF' | sudo tee /etc/systemd/system/yassd.service >/dev/null
` + systemdUnit + `
EOF
sudo systemctl daemon-reload
sudo systemctl enable yassd
sudo systemctl restart yassd
for i in $(seq 1 20); do
  if [ -f /etc/yass/token ]; then break; fi
  sleep 0.25
done
sudo cat /etc/yass/token
`
}

func localInstallScript(onWSL bool, binPath string) string {
	wslFlag := "0"
	if onWSL {
		wslFlag = "1"
	}
	return `set -e
ON_WSL=` + wslFlag + `
USE_YASS_DOCKER=0
if [ "$ON_WSL" = "1" ] && command -v docker >/dev/null 2>&1; then
  if docker info 2>/dev/null | grep -qi "Docker Desktop"; then
    USE_YASS_DOCKER=1
  fi
fi
if [ "$USE_YASS_DOCKER" = "1" ] && ! command -v dockerd >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then
    export DEBIAN_FRONTEND=noninteractive
    sudo -n apt-get update -qq
    sudo -n apt-get install -y -qq docker.io curl bzip2 iptables iproute2 >/dev/null
  fi
fi
if ! command -v docker >/dev/null 2>&1 && ! command -v nerdctl >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then
    export DEBIAN_FRONTEND=noninteractive
    sudo -n apt-get update -qq
    sudo -n apt-get install -y -qq docker.io curl bzip2 iptables iproute2 >/dev/null
  elif command -v pacman >/dev/null 2>&1; then
    sudo -n pacman -S --noconfirm --needed docker curl bzip2 iproute2 >/dev/null
    if ! command -v iptables >/dev/null 2>&1; then
      sudo -n pacman -S --noconfirm --needed iptables-nft >/dev/null 2>&1 || sudo -n pacman -S --noconfirm --needed iptables >/dev/null
    fi
  elif command -v dnf >/dev/null 2>&1; then
    sudo -n dnf install -y -q docker curl bzip2 iptables iproute >/dev/null
  else
    echo "no supported package manager to auto-install docker; install docker first" >&2
    exit 1
  fi
fi
` + gvisorInstallScript("sudo -n") + `sudo -n mkdir -p /var/lib/yass /etc/yass
DOCKER_ENV_LINE=""
DOCKER_BIN="sudo -n docker"
if [ "$USE_YASS_DOCKER" = "1" ]; then
  RUNSC_PATH="$(command -v runsc || echo /usr/local/bin/runsc)"
  cat <<JSON | sudo -n tee /etc/yass/docker-daemon.json >/dev/null
{
  "runtimes": {
    "runsc": {
      "path": "${RUNSC_PATH}",
      "runtimeArgs": ["--overlay2=none", "--platform=systrap"]
    }
  }
}
JSON
  sudo -n mkdir -p /var/lib/yass-docker /var/run/yass-docker
  cat <<'UNIT' | sudo -n tee /etc/systemd/system/yass-docker.service >/dev/null
[Unit]
Description=yass Isolated Docker Daemon (gVisor)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/bin/dockerd -H unix:///var/run/yass-docker.sock --data-root /var/lib/yass-docker --exec-root /var/run/yass-docker --pidfile /var/run/yass-docker.pid --config-file /etc/yass/docker-daemon.json
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
  sudo -n systemctl daemon-reload
  sudo -n systemctl enable --now yass-docker
  for i in $(seq 1 25); do
    if sudo -n DOCKER_HOST=unix:///var/run/yass-docker.sock docker info >/dev/null 2>&1; then break; fi
    sleep 0.25
  done
  DOCKER_BIN="sudo -n DOCKER_HOST=unix:///var/run/yass-docker.sock docker"
  DOCKER_ENV_LINE='Environment="DOCKER_HOST=unix:///var/run/yass-docker.sock"'
else
  if [ -d /run/systemd/system ]; then
    if systemctl list-unit-files | grep -q '^containerd.service'; then
      sudo -n systemctl enable --now containerd 2>/dev/null || true
    fi
    if systemctl list-unit-files | grep -q '^docker.service'; then
      sudo -n systemctl enable --now docker 2>/dev/null || true
    fi
  elif command -v service >/dev/null 2>&1; then
    sudo -n service docker start >/dev/null 2>&1 || true
  fi
  if command -v runsc >/dev/null 2>&1 && command -v docker >/dev/null 2>&1 && sudo -n docker info >/dev/null 2>&1; then
    if [ "$ON_WSL" = "1" ]; then
      if ! sudo -n grep -q '"--platform=systrap"' /etc/docker/daemon.json 2>/dev/null; then
        sudo -n "$(command -v runsc)" install -- --overlay2=none --platform=systrap >/dev/null 2>&1 || true
        sudo -n systemctl restart docker 2>/dev/null || true
      fi
    else
      if ! sudo -n grep -q '"--overlay2=none"' /etc/docker/daemon.json 2>/dev/null; then
        sudo -n "$(command -v runsc)" install -- --overlay2=none >/dev/null 2>&1 || true
        sudo -n systemctl restart docker 2>/dev/null || true
      fi
    fi
  fi
fi
` + isolatedNetworkScript("$DOCKER_BIN") + `sudo -n install -m 0755 ` + shellQuote(binPath) + ` /usr/local/bin/yassd
if [ -d /run/systemd/system ]; then
  cat <<EOF | sudo -n tee /etc/systemd/system/yassd.service >/dev/null
[Unit]
Description=yass Linux Host Daemon
After=network-online.target docker.service yass-docker.service
Wants=network-online.target

[Service]
Type=simple
${DOCKER_ENV_LINE}
ExecStart=/usr/local/bin/yassd --listen 127.0.0.1:7742 --data-dir /var/lib/yass --token-file /etc/yass/token
Restart=always
RestartSec=2
TimeoutStopSec=5
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
  sudo -n systemctl daemon-reload
  sudo -n systemctl enable yassd
  sudo -n systemctl restart yassd
else
  sudo -n pkill -x yassd 2>/dev/null || true
  sudo -n sh -c 'nohup /usr/local/bin/yassd --listen 127.0.0.1:7742 --data-dir /var/lib/yass --token-file /etc/yass/token >/var/log/yassd.log 2>&1 &'
fi
for i in $(seq 1 20); do
  if [ -f /etc/yass/token ]; then break; fi
  sleep 0.25
done
sudo -n cat /etc/yass/token
`
}

func findLocalDaemonBinary(binaryDir, goArch string) (string, error) {
	if p, err := findDaemonBinary(binaryDir, goArch); err == nil {
		return p, nil
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "yassd")
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("yassd"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("could not find yassd binary (run `make build` or place yassd next to yass)")
}

func mapArch(unameM string) (string, error) {
	switch unameM {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported remote architecture: %s", unameM)
	}
}

func findDaemonBinary(dir, goArch string) (string, error) {
	name := fmt.Sprintf("yassd-linux-%s", goArch)
	candidates := []string{}
	if dir != "" {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, name),
			filepath.Join(exeDir, "..", "dist", name),
		)
	}
	candidates = append(candidates, filepath.Join("dist", name))

	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("could not find %s (run `make build-linux` first)", name)
}

type remoteExec func(cmd string, stdin io.Reader) (string, error)

func sshExec(c *ssh.Client) remoteExec {
	return func(cmd string, stdin io.Reader) (string, error) {
		sess, err := c.NewSession()
		if err != nil {
			return "", err
		}
		defer sess.Close()

		var stdout, stderr bytes.Buffer
		if stdin != nil {
			sess.Stdin = stdin
		}
		sess.Stdout = &stdout
		sess.Stderr = &stderr
		if err := sess.Run(cmd); err != nil {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return stdout.String(), nil
	}
}

func runRemote(c *ssh.Client, cmd string) (string, error) {
	return sshExec(c)(cmd, nil)
}

const uploadTempCommand = `umask 077; p=$(mktemp /tmp/yassd.XXXXXXXXXX) || exit 1; if cat > "$p"; then printf %s "$p"; else rm -f -- "$p"; exit 1; fi`

var uploadedPathPattern = regexp.MustCompile(`^/tmp/yassd\.[A-Za-z0-9]{10}$`)

func uploadTemp(run remoteExec, data []byte) (string, error) {
	out, err := run(uploadTempCommand, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	remotePath := strings.TrimSpace(out)
	if !uploadedPathPattern.MatchString(remotePath) {
		return "", fmt.Errorf("unexpected upload path from host: %q", remotePath)
	}
	return remotePath, nil
}

func removeRemoteTemp(run remoteExec, remotePath string) {
	if !uploadedPathPattern.MatchString(remotePath) {
		return
	}
	_, _ = run("rm -f -- "+shellQuote(remotePath), nil)
}

func remoteUpdateScript(uploadedPath string) string {
	return `set -e
sudo install -m 0755 ` + shellQuote(uploadedPath) + ` /usr/local/bin/yassd
rm -f -- ` + shellQuote(uploadedPath) + `
sudo systemctl restart yassd`
}

func UpdateRemote(ctx context.Context, srv config.ServerConfig, binaryDir string) (string, error) {
	fmt.Printf("→ Connecting to %s@%s:%d...\n", srv.User, srv.Host, srv.Port)
	sshClient, err := tunnel.DialSSH(srv)
	if err != nil {
		return "", err
	}
	defer sshClient.Close()

	archRaw, err := runRemote(sshClient, "uname -m")
	if err != nil {
		return "", fmt.Errorf("detect remote arch: %w", err)
	}
	if _, serr := runRemote(sshClient, "sudo -n true"); serr != nil {
		return "", fmt.Errorf("%s", RemoteSudoHint(srv.User, srv.Host))
	}
	goArch, err := mapArch(strings.TrimSpace(archRaw))
	if err != nil {
		return "", err
	}
	binPath, err := findDaemonBinary(binaryDir, goArch)
	if err != nil {
		return "", err
	}
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		return "", err
	}
	fmt.Printf("→ Uploading %s (%.1f MB)...\n", filepath.Base(binPath), float64(len(binBytes))/(1024*1024))
	remoteTmp, err := uploadTemp(sshExec(sshClient), binBytes)
	if err != nil {
		return "", fmt.Errorf("upload yassd: %w", err)
	}
	fmt.Println("→ Restarting yassd (sandboxes keep running)...")
	if _, err := runRemote(sshClient, remoteUpdateScript(remoteTmp)); err != nil {
		removeRemoteTemp(sshExec(sshClient), remoteTmp)
		return "", fmt.Errorf("restart yassd: %w", err)
	}
	return waitHealthy(ctx, srv)
}

func waitHealthy(ctx context.Context, srv config.ServerConfig) (string, error) {
	var lastErr error
	for range 30 {
		tc, err := tunnel.Connect(srv)
		if err == nil {
			h, herr := tc.Health(ctx)
			tc.Close()
			if herr == nil {
				return h.Version, nil
			}
			err = herr
		}
		lastErr = err
		time.Sleep(500 * time.Millisecond)
	}
	return "", fmt.Errorf("yassd did not come back after the restart: %w", lastErr)
}
