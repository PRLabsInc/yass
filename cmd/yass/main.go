package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/PRLabsInc/yass/internal/bootstrap"
	"github.com/PRLabsInc/yass/internal/cloud"
	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/mcp"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/tunnel"
	"github.com/PRLabsInc/yass/internal/version"
	"golang.org/x/term"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx, stop := commandContext(context.Background(), os.Args[1], func(os.Signal) {
		fmt.Fprintln(os.Stderr, "\n→ Interrupted. Cleaning up (press Ctrl+C again to quit right now)...")
	})
	defer stop()
	var err error

	switch os.Args[1] {
	case "init":
		err = cmdInit(ctx, os.Args[2:])
	case "server", "servers":
		err = cmdServer(ctx, os.Args[2:])
	case "setup":
		err = cmdSetup(ctx, os.Args[2:])
	case "status":
		err = cmdStatus(ctx)
	case "inspect":
		err = cmdInspect(ctx, os.Args[2:])
	case "logs", "log":
		err = cmdLogs(ctx, os.Args[2:])
	case "doctor":
		err = cmdDoctor(ctx, os.Args[2:])
	case "top", "stats":
		err = cmdTop(ctx, os.Args[2:])
	case "new":
		err = cmdNew(ctx, os.Args[2:])
	case "exec":
		err = cmdExec(ctx, os.Args[2:])
	case "ssh", "shell":
		err = cmdSSH(ctx, os.Args[2:])
	case "cp", "copy":
		err = cmdCp(ctx, os.Args[2:])
	case "stop":
		err = cmdStop(ctx, os.Args[2:])
	case "pause":
		err = cmdPause(ctx, os.Args[2:])
	case "resume":
		err = cmdResume(ctx, os.Args[2:])
	case "snapshot", "snap":
		err = cmdSnapshot(ctx, os.Args[2:])
	case "fork":
		err = cmdFork(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "prompt":
		err = cmdPrompt(ctx, os.Args[2:])
	case "interrupt":
		err = cmdInterrupt(ctx, os.Args[2:])
	case "desktop":
		err = cmdDesktop(ctx, os.Args[2:])
	case "cdp":
		err = cmdCDP(ctx, os.Args[2:])
	case "verify":
		err = cmdVerify(ctx, os.Args[2:])
	case "browser":
		err = cmdBrowser(ctx, os.Args[2:])
	case "pool":
		err = cmdPool(ctx, os.Args[2:])
	case "playback":
		err = cmdPlayback(ctx, os.Args[2:])
	case "hook":
		err = cmdHook(ctx, os.Args[2:])
	case "bench":
		err = cmdBench(ctx, os.Args[2:])
	case "events":
		err = cmdEvents(ctx, os.Args[2:])
	case "mcp":
		err = cmdMCP(ctx)
	case "forward", "port":
		err = cmdForward(ctx, os.Args[2:])
	case "accounts", "account":
		err = cmdAccounts(ctx, os.Args[2:])
	case "secrets", "secret":
		err = cmdSecrets(ctx, os.Args[2:])
	case "rm", "delete", "kill":
		err = cmdDelete(ctx, os.Args[2:])
	case "update", "upgrade":
		err = cmdUpdate(ctx, os.Args[2:])
	case "version", "--version", "-v":
		cmdVersion(ctx)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(usageText())
}

func hostLabel(goos string) string {
	if goos == "darwin" {
		return "your Mac"
	}
	return "this machine"
}

func usageText() string {
	return fmt.Sprintf(`yass %s — every AI agent, its own sandbox

Usage:
  yass init <user@host> [--port 22] [--identity <key>] [--name default]
  yass init --local [--name default]    Set up this Linux or Windows WSL2 machine as the server (no SSH)
  yass init --lima <vm-name>            Set up a local Lima VM as the server
  yass server up --aws [--region ap-south-1] [--type t4g.small] [--ssh-from <ip|cidr>]  Launch & bootstrap a cloud server
  yass server down [name]               Terminate a cloud server (stops billing!)
  yass server ls | use <name>           List or switch active servers
  yass setup [--browser]                One-time setup: build warm agent image (Node + Git + Claude Code), or the browser image
  yass status                           Show server health and active sandboxes
  yass inspect <id|name> [--json]       Inspect sandbox runtime, network, ports, stats, processes & events
  yass logs <id|name> [--source ...] [-f] Show sandbox container, browser, or agent logs
  yass logs --daemon [-f] [--tail N]    Show or follow yassd daemon logs
  yass doctor [--json]                  Run host, runtime, gVisor, CNI loopback & proxy health checks
  yass top [--once] [--interval 2s]     Live CPU, memory, PIDs & network stats across sandboxes
  yass new [name] [--from <snapshot>] [--browser] [--network allow|deny]  Create a new isolated sandbox
  yass exec [--workdir <dir>] [--timeout 60] <id|name> <command...>  Run a command inside a sandbox
  yass cp [--exclude <pattern>] <src> <dst>   Copy files in or out; one side is <sandbox>:/path
  yass ssh <id|name>                    Open an interactive shell inside a sandbox
  yass stop <id|name|--all>             Stop a sandbox (or all sandboxes)
  yass pause <id|name>                  Pause a sandbox (it wakes on the next exec, prompt or forward)
  yass resume <id|name>                 Resume a stopped or paused sandbox
  yass snapshot save <id|name> <name>   Save a CoW snapshot of a sandbox
  yass snapshot ls                      List saved snapshots
  yass snapshot rm <id|name>            Delete a saved snapshot
  yass fork <source> [new-name]         Fork a sandbox or snapshot into a new sandbox
  yass run [--agent claude|codex|shell] [--from <snapshot>] [--timeout 600] [--rm] [--public] [--browser] [--ephemeral] <prompt> [prompt...]
                                        Spawn 1 or N parallel isolated agents (auto-forwards ports)
  yass prompt <id|name> <message>       Send a follow-up prompt to an existing sandbox (multi-turn)
  yass interrupt <id|name>              Send SIGINT to a running agent inside a sandbox
  yass desktop <id|name>                Open the sandbox's virtual desktop (noVNC) in your browser
  yass cdp <id|name>                    Forward the sandbox's Chrome DevTools port (CDP :9222) and print its URL
  yass verify <id|name> [url]           Verify a running app (HTTP + JS console errors + screenshot)
  yass browser <id|name> <tool> ...     Drive the sandbox's Chromium by element: snapshot, click, type, console_messages (yass browser tools)
  yass pool [set --browser N]           Keep N browser sandboxes pre-started so yass new --browser returns at once
  yass playback <id|name> [--step N]    Step back through what ran in a sandbox: commands, output, and which step wrote which line (--diff, --blame)
  yass playback <id|name> --export <file>  Write the whole run to one file to share: .html, .md or .json (--no-content leaves out output, diffs and file contents)
  yass playback <id|name> --fork-at N   Make a new sandbox with the work-folder files as saved at or before step N (--name to name it)
  yass hook install claude              Have Claude Code report each sandbox command it proposes, so Playback can show the ones that did not run
  yass bench start [--n 10]             Benchmark sandbox start latency (median, p90, p99)
  yass events [--sandbox id] [--replay N] Stream live sandbox & proxy events (SSE)
  yass mcp                              Start stdio MCP server (for Cursor, Claude Desktop, Claude Code)
  yass forward [--public] <id|name> <port> [local-port]  Forward a sandbox port to localhost (and ngrok if --public)
  yass accounts login <claude|codex>    1-click browser sign-in for Claude or Codex
  yass accounts add <provider> ...      Store one encrypted AI credential per provider
  yass accounts ls                      List configured AI credentials
  yass accounts rm <id|provider|label>  Remove an AI credential
  yass secrets add <ENV_NAME> --allow-hosts <host1,host2> [--value <secret>]  Store an encrypted secret for sandboxes
  yass secrets ls                       List stored secrets
  yass secrets rm <name|id>             Delete a stored secret
  yass rm <id|name|--all>               Delete a sandbox (or all sandboxes)
  yass update [--check] [--force]       Update yass on this machine to the latest release
  yass update --server [name]           Update yassd on your server to match this CLI (sandboxes keep running)
  yass version                          Print version and say if a newer release is out
`, version.Version)
}

func cmdInit(ctx context.Context, args []string) error {
	// Allow positional <user@host> before flags (e.g. `yass init ubuntu@1.2.3.4 --identity key.pem`).
	positionalTarget := ""
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positionalTarget = args[0]
		flagArgs = args[1:]
	}

	fs := flag.NewFlagSet("init", flag.ExitOnError)
	var (
		localMode = fs.Bool("local", false, "bootstrap the current Linux or Windows WSL2 machine directly without SSH")
		limaVM    = fs.String("lima", "", "bootstrap a local Lima VM by name")
		name      = fs.String("name", "", "friendly name for this server")
		port      = fs.Int("port", 22, "SSH port")
		identity  = fs.String("identity", "", "path to SSH private key")
		binaryDir = fs.String("dist", "", "directory containing yassd-linux-* binaries")
	)
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}

	if *localMode {
		_, err := bootstrap.InitLocal(ctx, bootstrap.Options{
			Name:      *name,
			BinaryDir: *binaryDir,
		})
		return err
	}

	var opts bootstrap.Options
	if *limaVM != "" {
		var err error
		opts, err = bootstrap.ResolveLima(*limaVM)
		if err != nil {
			return err
		}
		if *name != "" {
			opts.Name = *name
		}
	} else {
		target := positionalTarget
		if target == "" {
			if fs.NArg() < 1 {
				return fmt.Errorf("usage: yass init <user@host> OR yass init --local OR yass init --lima <vm-name>")
			}
			target = fs.Arg(0)
		}
		user := "root"
		host := target
		if u, h, ok := strings.Cut(target, "@"); ok {
			user, host = u, h
		}
		opts = bootstrap.Options{
			Name:     *name,
			Host:     host,
			Port:     *port,
			User:     user,
			Identity: *identity,
		}
	}
	opts.BinaryDir = *binaryDir

	_, err := bootstrap.Run(ctx, opts)
	return err
}

func cmdServer(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass server <up|down|ls|use>")
	}
	switch args[0] {
	case "up":
		fs := flag.NewFlagSet("server up", flag.ExitOnError)
		var (
			useAWS  = fs.Bool("aws", true, "launch on AWS EC2 using local aws CLI")
			region  = fs.String("region", "ap-south-1", "AWS region")
			inst    = fs.String("type", "t4g.small", "EC2 instance type (e.g. t4g.small, t4g.medium)")
			profile = fs.String("profile", "", "AWS CLI profile")
			name    = fs.String("name", "", "friendly server name")
			diskGB  = fs.Int("disk", 20, "root gp3 disk size in GB")
			sshFrom = fs.String("ssh-from", "", "IPv4 address or CIDR allowed to reach SSH (default: any address, key-only login)")
		)
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if !*useAWS {
			return fmt.Errorf("currently supported cloud auto-provisioning: --aws")
		}
		srv, err := cloud.LaunchAWS(ctx, cloud.AWSOptions{
			Name:         *name,
			Region:       *region,
			InstanceType: *inst,
			Profile:      *profile,
			DiskGB:       *diskGB,
			SSHFrom:      *sshFrom,
		})
		if err != nil {
			return err
		}
		fmt.Printf("✓ Server %q is ready! Terminate anytime with: yass server down %s\n", srv.Name, srv.Name)
		return nil

	case "down", "terminate", "destroy":
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		targetName := cfg.ActiveServer
		if len(args) >= 2 {
			targetName = args[1]
		}
		if targetName == "" {
			return fmt.Errorf("no active server — specify a server name (`yass server ls`)")
		}
		srv, ok := cfg.Servers[targetName]
		if !ok {
			return fmt.Errorf("server %q not found", targetName)
		}
		switch srv.Provider {
		case "aws":
			fmt.Printf("→ Terminating AWS EC2 instance %s (%s)...\n", srv.InstanceID, srv.Region)
			if err := cloud.TerminateAWS(ctx, srv); err != nil {
				return err
			}
			fmt.Printf("✓ Terminated %s — billing stopped!\n", srv.InstanceID)
		case "lima":
			vm := limaInstanceName(srv)
			fmt.Printf("→ Stopping local Lima VM %s...\n", vm)
			_ = exec.CommandContext(ctx, "limactl", "stop", vm).Run()
			fmt.Printf("✓ Stopped Lima VM %s\n", vm)
		default:
			fmt.Printf("→ Removing %s from local yass config (unmanaged SSH server — stop it on your provider if needed)\n", srv.Name)
		}
		delete(cfg.Servers, targetName)
		if cfg.ActiveServer == targetName {
			cfg.ActiveServer = ""
			for k := range cfg.Servers {
				cfg.ActiveServer = k
				break
			}
		}
		return config.Save(cfg)

	case "ls", "list":
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if len(cfg.Servers) == 0 {
			fmt.Println("No servers configured. Run `yass server up --aws` or `yass init <user@host>`.")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ACTIVE\tNAME\tHOST\tPROVIDER\tINSTANCE")
		for _, s := range cfg.Servers {
			active := ""
			if s.Name == cfg.ActiveServer {
				active = "*"
			}
			prov := s.Provider
			if prov == "" {
				prov = "ssh"
			}
			inst := s.InstanceID
			if inst == "" {
				inst = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s@%s:%d\t%s\t%s\n", active, s.Name, s.User, s.Host, s.Port, prov, inst)
		}
		return tw.Flush()

	case "use", "switch":
		if len(args) < 2 {
			return fmt.Errorf("usage: yass server use <name>")
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if _, ok := cfg.Servers[args[1]]; !ok {
			return fmt.Errorf("server %q not found (`yass server ls`)", args[1])
		}
		cfg.ActiveServer = args[1]
		if err := config.Save(cfg); err != nil {
			return err
		}
		fmt.Printf("✓ Active server switched to %q\n", args[1])
		return nil

	default:
		return fmt.Errorf("unknown server subcommand: %s", args[0])
	}
}

const browserStackInstallScript = `set -e
export DEBIAN_FRONTEND=noninteractive
export NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules
export PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
apt-get update -qq
apt-get install -y -qq curl git gnupg ca-certificates python3 python3-pip xvfb openbox x11vnc novnc websockify xdotool scrot socat procps >/dev/null
if ! command -v npm >/dev/null 2>&1; then
  curl -fsSL https://deb.nodesource.com/setup_22.x | bash - >/dev/null
  apt-get install -y -qq nodejs >/dev/null
fi
npm install -g --no-audit --no-fund playwright@1.50.0 >/dev/null
pip3 install -q --break-system-packages playwright==1.50.0
mkdir -p /ms-playwright
playwright install chromium --with-deps >/dev/null
mkdir -p ` + protocol.BrowserToolsDir + `
npm install --no-audit --no-fund --prefix ` + protocol.BrowserToolsDir + ` ` + protocol.BrowserToolsPackage + ` >/dev/null
cat <<'EOF' > /etc/profile.d/yass-browser.sh
export DISPLAY=:99
export NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules
export PLAYWRIGHT_BROWSERS_PATH=/ms-playwright
EOF
grep -q '^NODE_PATH=' /etc/environment 2>/dev/null || echo 'NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules' >> /etc/environment
grep -q '^PLAYWRIGHT_BROWSERS_PATH=' /etc/environment 2>/dev/null || echo 'PLAYWRIGHT_BROWSERS_PATH=/ms-playwright' >> /etc/environment
grep -q '^DISPLAY=' /etc/environment 2>/dev/null || echo 'DISPLAY=:99' >> /etc/environment
NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules PLAYWRIGHT_BROWSERS_PATH=/ms-playwright node -e "const { chromium } = require('playwright'); console.log('playwright', require('playwright/package.json').version, chromium.executablePath());"`

func cmdSetup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	browser := fs.Bool("browser", false, "build warm yass-browser snapshot (Playwright Chromium + Xvfb + noVNC + xdotool)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	if *browser {
		const builderName = "yass-browser-builder-tmp"
		const snapName = "yass-browser"
		fmt.Println("→ Creating temporary browser builder sandbox (ubuntu:24.04)...")
		_, _ = tc.DeleteSandbox(ctx, builderName)
		_, _ = tc.DeleteSnapshot(ctx, snapName)
		sb, err := tc.CreateSandbox(ctx, protocol.CreateSandboxRequest{
			Name:     builderName,
			Image:    "ubuntu:24.04",
			VCPUs:    2,
			MemoryMB: 2048,
			Browser:  true,
		})
		if err != nil {
			return err
		}
		defer func() { _ = deleteSandboxForCleanup(ctx, tc, sb.ID) }()

		fmt.Println("→ Installing Node 22, Playwright 1.50.0 (Node + Python), Chromium, browser tools, Xvfb, openbox, x11vnc, noVNC, xdotool, scrot (one-time)...")
		res, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
			Command:        browserStackInstallScript,
			TimeoutSeconds: 1800,
		})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("browser setup failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
		}
		fmt.Printf("  Installed: %s\n", strings.TrimSpace(res.Stdout))
		fmt.Printf("→ Saving warm snapshot %q...\n", snapName)
		if _, err := tc.CreateSnapshot(ctx, sb.ID, snapName); err != nil {
			return err
		}
		fmt.Println("✓ Ready! Now run:")
		fmt.Println("  yass new my-browser --browser")
		return nil
	}

	const builderName = "yass-builder-tmp"
	const snapName = "claude-ready"

	fmt.Println("→ Creating temporary builder sandbox (ubuntu:24.04)...")
	_, _ = tc.DeleteSandbox(ctx, builderName)
	sb, err := tc.CreateSandbox(ctx, protocol.CreateSandboxRequest{
		Name:     builderName,
		Image:    "ubuntu:24.04",
		VCPUs:    2,
		MemoryMB: 2048,
	})
	if err != nil {
		return err
	}
	defer func() { _ = deleteSandboxForCleanup(ctx, tc, sb.ID) }()

	fmt.Println("→ Installing git, curl, Node.js 22, Claude Code & Codex (one-time, ~50s)...")
	installCmd := `set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq curl git ca-certificates python3 sudo >/dev/null
curl -fsSL https://deb.nodesource.com/setup_22.x | bash - >/dev/null 2>&1
apt-get install -y -qq nodejs >/dev/null
npm install -g --silent @anthropic-ai/claude-code @openai/codex >/dev/null 2>&1
id -u agent >/dev/null 2>&1 || useradd -m -s /bin/bash agent
echo "agent ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/agent
mkdir -p /workspace && chown -R agent:agent /workspace
echo "claude $(claude --version) | codex $(codex --version 2>/dev/null || echo installed)"`

	res, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
		Command:        installCmd,
		TimeoutSeconds: 1200,
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("setup failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	fmt.Printf("  Installed: %s\n", strings.TrimSpace(res.Stdout))

	fmt.Printf("→ Saving warm snapshot %q...\n", snapName)
	if _, err := tc.CreateSnapshot(ctx, sb.ID, snapName); err != nil {
		return err
	}
	fmt.Println("✓ Ready! Now run:")
	fmt.Println(`  yass run "Build a web app in /workspace and run tests"`)
	return nil
}

func cmdStatus(ctx context.Context) error {
	tc, srv, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	h, err := tc.Health(ctx)
	if err != nil {
		return err
	}
	sandboxes, err := tc.ListSandboxes(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("Server:  %s (%s@%s:%d)\n", srv.Name, srv.User, srv.Host, srv.Port)
	fmt.Printf("Host:    %s · %s/%s · %d vCPU · %d/%d MB RAM free · %d GB disk free\n",
		h.Host.Hostname, h.Host.OS, h.Host.Arch, h.Host.CPUs, h.Host.MemoryAvailableMB, h.Host.MemoryTotalMB, h.Host.DiskFreeGB)
	if h.Host.ProviderName != "" {
		fmt.Printf("Runs on: %s\n", h.Host.ProviderName)
	}
	fmt.Printf("Runtime: %s (KVM=%v, ZFS=%v, Docker=%v, Containerd=%v) · yassd %s · uptime %ds\n",
		h.RuntimeName(), h.Host.HasKVM, h.Host.HasZFS, h.Host.HasDocker, h.Host.HasContainerd, h.Version, h.UptimeSeconds)
	if msg := versionMismatch(version.Version, h.Version); msg != "" {
		fmt.Println(msg)
	}
	fmt.Println()

	if len(sandboxes) == 0 {
		fmt.Println("No sandboxes yet. Run `yass new` to create one.")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tRUNTIME\tSPECS\tIMAGE")
	for _, sb := range sandboxes {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%dvCPU / %dMB\t%s\n",
			sb.ID, sb.Name, sb.Status, sb.Runtime, sb.VCPUs, sb.MemoryMB, sb.Image)
	}
	return tw.Flush()
}

func cmdNew(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	var (
		image       = fs.String("image", "", "base image (default: the claude-ready snapshot from yass setup when it exists, else ubuntu:24.04)")
		from        = fs.String("from", "", "create from a saved snapshot name")
		vcpus       = fs.Int("vcpus", 2, "number of vCPUs")
		mem         = fs.Int("memory", 2048, "memory in MB")
		network     = fs.String("network", "", "internet access: allow or deny (default: allow, or what the --from snapshot had)")
		browser     = fs.Bool("browser", false, "include Playwright Chromium, CDP :9222, Xvfb + noVNC :6080, and computer-use tools")
		idleTimeout = fs.Int("idle-timeout", 0, "auto-pause after N seconds of inactivity (0 disables)")
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	name := fs.Arg(0)
	if _, err := protocol.ParseNetworkPolicy(*network); err != nil {
		return fmt.Errorf("--network must be allow or deny, not %q", *network)
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	hasWarmBrowser := false
	if *browser && *from == "" {
		if snaps, err := tc.ListSnapshots(ctx); err == nil {
			for _, s := range snaps {
				if s.Name == "yass-browser" {
					hasWarmBrowser = true
					break
				}
			}
		}
	}

	sb, err := tc.CreateSandbox(ctx, protocol.CreateSandboxRequest{
		Name:           name,
		Image:          *image,
		From:           *from,
		VCPUs:          *vcpus,
		MemoryMB:       *mem,
		NetworkPolicy:  *network,
		Browser:        *browser,
		IdleTimeoutSec: *idleTimeout,
	})
	if err != nil {
		return err
	}
	if *browser && *from == "" {
		needInstall := !hasWarmBrowser
		if hasWarmBrowser && !sb.BrowserReady {
			// yassd already tried to start the desktop from the warm snapshot;
			// check that it is really up rather than trusting the snapshot.
			if err := tc.StartBrowser(ctx, sb.ID); errors.Is(err, tunnel.ErrBrowserStackMissing) {
				fmt.Println("! The warm yass-browser snapshot has no browser stack in it, so installing it into this sandbox instead.")
				fmt.Println("  Rebuild the snapshot with `yass snapshot rm yass-browser && yass setup --browser`.")
				needInstall = true
			} else if err != nil {
				return fmt.Errorf("sandbox %s created, but its desktop did not start: %w", sb.Name, err)
			}
		}
		if needInstall {
			fmt.Println("→ First --browser start: installing Chromium, Playwright, Xvfb, noVNC and xdotool (run `yass setup --browser` once to make future starts warm)...")
			res, ierr := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
				Command:        browserStackInstallScript,
				TimeoutSeconds: 600,
			})
			if ierr != nil {
				return ierr
			}
			if res.ExitCode != 0 {
				return fmt.Errorf("browser stack install failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if err := tc.StartBrowser(ctx, sb.ID); err != nil {
				return fmt.Errorf("sandbox %s created, but its desktop did not start: %w", sb.Name, err)
			}
		}
	}
	fmt.Printf("✓ Created sandbox %s (%s) [%s, %d vCPU / %d MB, network=%s, image=%s]\n", sb.ID, sb.Name, sb.Runtime, sb.VCPUs, sb.MemoryMB, protocol.InheritNetworkPolicy(sb.NetworkPolicy), sb.Image)
	return nil
}

func cmdExec(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exec", flag.ExitOnError)
	var (
		workDir = fs.String("workdir", "", "working directory inside sandbox")
		timeout = fs.Int("timeout", 60, "command timeout in seconds")
	)
	if err := parseFlagsBeforeCommand(fs, args, 1); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("usage: yass exec [--workdir <dir>] [--timeout 60] <id|name> <command...>")
	}
	target := fs.Arg(0)
	cmdStr := strings.Join(fs.Args()[1:], " ")

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	res, err := tc.Exec(ctx, target, protocol.ExecRequest{
		Command:        cmdStr,
		WorkDir:        *workDir,
		TimeoutSeconds: *timeout,
	})
	if err != nil {
		return err
	}
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
	}
	if res.ExitCode != 0 {
		os.Exit(res.ExitCode)
	}
	return nil
}

func cmdSSH(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass ssh <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.GetSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	if sb.Status != "running" {
		return fmt.Errorf("sandbox %s is %s (run `yass resume %s` first)", sb.Name, sb.Status, sb.Name)
	}
	return tc.InteractiveShell(ctx, sb.ID)
}

func cmdStop(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass stop <id|name|--all>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	if args[0] == "--all" || args[0] == "-a" {
		sbs, err := tc.ListSandboxes(ctx)
		if err != nil {
			return err
		}
		if len(sbs) == 0 {
			fmt.Println("No sandboxes to stop.")
			return nil
		}
		for _, sb := range sbs {
			if sb.Status == "stopped" {
				continue
			}
			if _, err := tc.StopSandbox(ctx, sb.ID); err != nil {
				fmt.Fprintf(os.Stderr, "✗ failed to stop %s (%s): %v\n", sb.ID, sb.Name, err)
			} else {
				fmt.Printf("✓ Stopped %s (%s)\n", sb.ID, sb.Name)
			}
		}
		return nil
	}

	sb, err := tc.StopSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Printf("✓ Stopped sandbox %s (%s)\n", sb.ID, sb.Name)
	return nil
}

func cmdPause(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass pause <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.PauseSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Printf("✓ Paused sandbox %s (%s) (auto-wakes on next exec/prompt/forward)\n", sb.ID, sb.Name)
	return nil
}

func cmdResume(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass resume <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.ResumeSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Printf("✓ Resumed sandbox %s (%s)\n", sb.ID, sb.Name)
	return nil
}

func cmdSnapshot(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass snapshot <save|ls|rm>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	switch args[0] {
	case "save":
		if len(args) < 3 {
			return fmt.Errorf("usage: yass snapshot save <id|name> <snapshot-name>")
		}
		snap, err := tc.CreateSnapshot(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		fmt.Printf("✓ Saved snapshot %s (%s) -> %s\n", snap.ID, snap.Name, snap.StorageRef)
		return nil
	case "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: yass snapshot rm <id|name>")
		}
		id, err := tc.DeleteSnapshot(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("✓ Deleted snapshot %s (%s)\n", id, args[1])
		return nil
	case "ls", "list":
		snaps, err := tc.ListSnapshots(ctx)
		if err != nil {
			return err
		}
		if len(snaps) == 0 {
			fmt.Println("No saved snapshots yet.")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tSANDBOX\tIMAGE")
		for _, s := range snaps {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.ID, s.Name, s.SandboxID, s.StorageRef)
		}
		return tw.Flush()
	default:
		return fmt.Errorf("unknown snapshot subcommand: %s", args[0])
	}
}

func cmdFork(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass fork <source-sandbox|snapshot> [new-name]")
	}
	source := args[0]
	newName := ""
	if len(args) > 1 {
		newName = args[1]
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.ForkSandbox(ctx, source, protocol.ForkSandboxRequest{Name: newName})
	if err != nil {
		return err
	}
	fmt.Printf("✓ Forked %s -> %s (%s) [network=%s]\n", source, sb.ID, sb.Name, protocol.InheritNetworkPolicy(sb.NetworkPolicy))
	return nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var (
		from      = fs.String("from", "", "source snapshot or sandbox to fork from (optional)")
		agent     = fs.String("agent", "claude", "agent harness: claude, codex, or shell")
		timeout   = fs.Int("timeout", 600, "timeout per task in seconds")
		rmAfter   = fs.Bool("rm", false, "delete sandboxes automatically after completion")
		public    = fs.Bool("public", false, "also expose detected ports as public HTTPS URLs via ngrok")
		browser   = fs.Bool("browser", false, "start sandboxes with the --browser stack")
		ephemeral = fs.Bool("ephemeral", false, "terminate the backing AWS cloud server automatically when the run finishes ($0 idle bill)")
	)
	if err := parseFlagsWithText(fs, args); err != nil {
		return err
	}
	tasks := fs.Args()
	if len(tasks) == 0 {
		return fmt.Errorf("usage: yass run [--agent claude|codex|shell] [--from <snapshot>] [--timeout 600] [--rm] [--public] [--browser] [--ephemeral] <prompt1> [prompt2 ...]")
	}

	if *ephemeral {
		if cfg, err := config.Load(); err == nil {
			if srv, err := cfg.Active(); err == nil && srv.Provider == "aws" && srv.InstanceID != "" {
				defer func() {
					fmt.Printf("\n→ [--ephemeral] Terminating AWS server %s (%s) so billing stops...\n", srv.Name, srv.InstanceID)
					if err := cloud.TerminateAWS(context.Background(), srv); err != nil {
						fmt.Fprintf(os.Stderr, "✗ failed to terminate %s: %v\n", srv.InstanceID, err)
					} else {
						delete(cfg.Servers, srv.Name)
						if cfg.ActiveServer == srv.Name {
							cfg.ActiveServer = ""
							for k := range cfg.Servers {
								cfg.ActiveServer = k
								break
							}
						}
						_ = config.Save(cfg)
						fmt.Printf("✓ Terminated %s — $0 idle cost!\n", srv.InstanceID)
					}
				}()
			}
		}
	}

	// Auto-use the warm `claude-ready` snapshot if --from wasn't specified and it exists.
	if *from == "" && *agent != "shell" {
		if tc, _, err := connectActive(); err == nil {
			if snaps, err := tc.ListSnapshots(ctx); err == nil {
				for _, s := range snaps {
					if s.Name == "claude-ready" {
						*from = "claude-ready"
						break
					}
				}
			}
			_ = tc.Close()
		}
	}

	type runResult struct {
		idx       int
		sandboxID string
		sandbox   string
		prompt    string
		exitCode  int
		elapsed   time.Duration
		stdout    string
		stderr    string
		err       error
	}

	results := make([]runResult, len(tasks))
	var wg sync.WaitGroup
	var outMu sync.Mutex

	fmt.Printf("→ Spawning %d isolated %s agent(s) in parallel...\n", len(tasks), *agent)
	for i, prompt := range tasks {
		wg.Add(1)
		go func(idx int, task string) {
			defer wg.Done()
			start := time.Now()
			res := runResult{idx: idx, prompt: task}

			tc, _, err := connectActive()
			if err != nil {
				res.err = err
				results[idx] = res
				return
			}
			defer tc.Close()

			name := fmt.Sprintf("agent-%d-%d", idx+1, time.Now().Unix()%10000)
			var sb *protocol.Sandbox
			if *from != "" && !*browser {
				sb, err = tc.ForkSandbox(ctx, *from, protocol.ForkSandboxRequest{Name: name})
			} else {
				sb, err = tc.CreateSandbox(ctx, protocol.CreateSandboxRequest{Name: name, From: *from, Browser: *browser})
			}
			if err != nil {
				res.err = err
				results[idx] = res
				return
			}
			res.sandboxID = sb.ID
			res.sandbox = sb.Name

			outMu.Lock()
			fmt.Printf("  [%s] started (%s) → %q\n", sb.Name, sb.ID, truncate(task, 60))
			outMu.Unlock()

			cmdStr := buildAgentCommand(*agent, task)
			execRes, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
				Command:        cmdStr,
				TimeoutSeconds: *timeout,
			})
			res.elapsed = time.Since(start)
			if err != nil {
				res.err = err
			} else {
				res.exitCode = execRes.ExitCode
				res.stdout = execRes.Stdout
				res.stderr = execRes.Stderr
			}

			if *rmAfter {
				_ = deleteSandboxForCleanup(ctx, tc, sb.ID)
			}

			outMu.Lock()
			if res.err != nil {
				fmt.Printf("  [%s] ✗ error after %.1fs: %v\n", sb.Name, res.elapsed.Seconds(), res.err)
			} else if res.exitCode != 0 {
				fmt.Printf("  [%s] ✗ exit %d after %.1fs\n", sb.Name, res.exitCode, res.elapsed.Seconds())
			} else {
				fmt.Printf("  [%s] ✓ done in %.1fs\n", sb.Name, res.elapsed.Seconds())
			}
			outMu.Unlock()

			results[idx] = res
		}(i, prompt)
	}
	wg.Wait()

	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SANDBOX\tSTATUS\tTIME\tTASK")
	failed := 0
	for _, r := range results {
		status := "✓ ok"
		if r.err != nil || r.exitCode != 0 {
			status = fmt.Sprintf("✗ exit %d", r.exitCode)
			if r.err != nil {
				status = "✗ err"
			}
			failed++
		}
		fmt.Fprintf(tw, "%s\t%s\t%.1fs\t%s\n", r.sandbox, status, r.elapsed.Seconds(), truncate(r.prompt, 50))
	}
	_ = tw.Flush()

	for _, r := range results {
		if r.stdout != "" && (len(results) == 1 || r.exitCode != 0 || r.err != nil) {
			fmt.Printf("\n--- %s stdout ---\n%s", r.sandbox, r.stdout)
		}
		if r.stderr != "" && (r.exitCode != 0 || r.err != nil || len(results) == 1) {
			fmt.Fprintf(os.Stderr, "\n--- %s stderr ---\n%s", r.sandbox, r.stderr)
		}
		if r.err != nil && r.sandbox == "" {
			fmt.Fprintf(os.Stderr, "error: %v\n", r.err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d agent run(s) failed", failed, len(results))
	}

	// Auto-detect any open listening ports across finished sandboxes and forward them to localhost!
	if !*rmAfter {
		var ids []string
		for _, r := range results {
			if r.sandboxID != "" {
				ids = append(ids, r.sandboxID)
			}
		}
		autoForwardSandboxes(ctx, ids, *public)
	}
	return nil
}

func autoForwardSandboxes(ctx context.Context, sandboxIDs []string, public bool) {
	tc, _, err := connectActive()
	if err != nil {
		return
	}
	defer tc.Close()

	type target struct {
		name       string
		ip         string
		remotePort int
		localPort  int
	}
	usedLocal := make(map[int]bool)
	var forwards []target

	for _, id := range sandboxIDs {
		info, err := tc.SandboxNetwork(ctx, id)
		if err != nil || info.IP == "" || len(info.Ports) == 0 {
			continue
		}
		for _, rp := range info.Ports {
			lp := rp
			for usedLocal[lp] {
				lp++
			}
			usedLocal[lp] = true
			forwards = append(forwards, target{
				name:       info.Name,
				ip:         info.IP,
				remotePort: rp,
				localPort:  lp,
			})
		}
	}

	if len(forwards) == 0 {
		return
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fmt.Println()
	var wg sync.WaitGroup
	var cleanups []func()
	for _, f := range forwards {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			_ = tc.ForwardPort(sigCtx, t.ip, t.remotePort, t.localPort)
		}(f)

		if public {
			pubURL, cleanup, err := tunnel.StartNgrok(sigCtx, f.localPort)
			if err != nil {
				fmt.Printf("✓ Live preview: http://localhost:%d  → %s (%s:%d)  [ngrok failed: %v]\n", f.localPort, f.name, f.ip, f.remotePort, err)
			} else {
				cleanups = append(cleanups, cleanup)
				fmt.Printf("✓ Live preview: http://localhost:%d  |  %s  → %s\n", f.localPort, pubURL, f.name)
			}
		} else {
			fmt.Printf("✓ Live preview: http://localhost:%d  → %s (%s:%d)\n", f.localPort, f.name, f.ip, f.remotePort)
		}
	}
	defer func() {
		for _, fn := range cleanups {
			fn()
		}
	}()

	fmt.Println("  Press Ctrl+C to stop forwarding (sandboxes stay running).")
	wg.Wait()
}

func buildAgentCommand(agent, prompt string) string {
	quoted := "'" + strings.ReplaceAll(prompt, "'", `'\''`) + "'"
	switch strings.ToLower(agent) {
	case "claude":
		// Run as non-root `agent` user with HOME=/home/agent (preserving proxy env vars).
		inner := fmt.Sprintf("export HOME=/home/agent; cd /workspace && claude -p %s --dangerously-skip-permissions", quoted)
		innerQuoted := "'" + strings.ReplaceAll(inner, "'", `'\''`) + "'"
		return fmt.Sprintf("chown -R agent:agent /workspace 2>/dev/null || true; su -m -s /bin/bash agent -c %s", innerQuoted)
	case "codex":
		inner := fmt.Sprintf("export HOME=/home/agent; cd /workspace && codex exec --full-auto %s", quoted)
		innerQuoted := "'" + strings.ReplaceAll(inner, "'", `'\''`) + "'"
		return fmt.Sprintf("chown -R agent:agent /workspace 2>/dev/null || true; su -m -s /bin/bash agent -c %s", innerQuoted)
	case "shell", "sh":
		return prompt
	default:
		return fmt.Sprintf("%s %s", agent, quoted)
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

func cmdPrompt(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: yass prompt <id|name> <message>")
	}
	target := args[0]
	msg := strings.Join(args[1:], " ")

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.GetSandbox(ctx, target)
	if err != nil {
		return err
	}
	quoted := "'" + strings.ReplaceAll(msg, "'", `'\''`) + "'"
	// Continue existing Claude session if present, otherwise start a fresh one.
	inner := fmt.Sprintf("export HOME=/home/agent; cd /workspace && (claude -c -p %s --dangerously-skip-permissions || claude -p %s --dangerously-skip-permissions)", quoted, quoted)
	innerQuoted := "'" + strings.ReplaceAll(inner, "'", `'\''`) + "'"
	cmdStr := fmt.Sprintf("chown -R agent:agent /workspace 2>/dev/null || true; su -m -s /bin/bash agent -c %s", innerQuoted)

	fmt.Printf("→ Prompting %s (%s)...\n", sb.Name, sb.ID)
	res, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
		Command:        cmdStr,
		TimeoutSeconds: 600,
	})
	if err != nil {
		return err
	}
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
	}
	if res.ExitCode != 0 {
		os.Exit(res.ExitCode)
	}
	return nil
}

func cmdInterrupt(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass interrupt <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	_, err = tc.Exec(ctx, args[0], protocol.ExecRequest{
		Command: "pkill -INT -f 'claude|codex' 2>/dev/null || true",
	})
	if err != nil {
		return err
	}
	fmt.Printf("✓ Sent SIGINT to agent inside %s\n", args[0])
	return nil
}

func openBrowserURL(u string) {
	switch goruntime.GOOS {
	case "darwin":
		_ = exec.Command("open", u).Start()
	case "linux":
		if _, err := exec.LookPath("wslview"); err == nil {
			_ = exec.Command("wslview", u).Start()
			return
		}
		if bootstrap.IsWSL() {
			if _, err := exec.LookPath("cmd.exe"); err == nil {
				escaped := strings.ReplaceAll(u, "&", "^&")
				_ = exec.Command("cmd.exe", "/c", "start", "", escaped).Start()
				return
			}
			if _, err := exec.LookPath("explorer.exe"); err == nil {
				_ = exec.Command("explorer.exe", u).Start()
				return
			}
		}
		if _, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command("xdg-open", u).Start()
		}
	}
}

func cmdDesktop(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass desktop <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.GetSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	chk, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
		Command:        `python3 -c "import socket,sys; s=socket.socket(); s.settimeout(1); sys.exit(0 if s.connect_ex(('127.0.0.1',6080))==0 else 1)" 2>/dev/null`,
		TimeoutSeconds: 10,
	})
	if err != nil || chk.ExitCode != 0 {
		return fmt.Errorf("desktop (noVNC :6080) is not running in %s — start the sandbox with `yass new %s --browser`", sb.Name, sb.Name)
	}

	fwdCtx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	localPort, err := tc.StartLoopbackForward(fwdCtx, sb.ID, 6080, 6080)
	if err != nil {
		localPort, err = tc.StartLoopbackForward(fwdCtx, sb.ID, 6080, 0)
		if err != nil {
			return err
		}
	}
	desktopURL := fmt.Sprintf("http://127.0.0.1:%d/vnc.html?autoconnect=true&resize=scale", localPort)
	fmt.Printf("✓ Desktop tunnel open: %s\n  Press Ctrl+C to stop.\n", desktopURL)
	openBrowserURL(desktopURL)
	<-fwdCtx.Done()
	return nil
}

func cmdCDP(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass cdp <id|name>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sb, err := tc.GetSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	chk, err := tc.Exec(ctx, sb.ID, protocol.ExecRequest{
		Command:        `python3 -c "import socket,sys; s=socket.socket(); s.settimeout(1); sys.exit(0 if s.connect_ex(('127.0.0.1',9222))==0 else 1)" 2>/dev/null`,
		TimeoutSeconds: 10,
	})
	if err != nil || chk.ExitCode != 0 {
		return fmt.Errorf("CDP (:9222) is not running in %s — start the sandbox with `yass new %s --browser`", sb.Name, sb.Name)
	}

	fwdCtx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	localPort, err := tc.StartLoopbackForward(fwdCtx, sb.ID, 9222, 9222)
	if err != nil {
		localPort, err = tc.StartLoopbackForward(fwdCtx, sb.ID, 9222, 0)
		if err != nil {
			return err
		}
	}

	wsURL := fmt.Sprintf("http://127.0.0.1:%d", localPort)
	client := &http.Client{Timeout: 3 * time.Second}
	for i := 0; i < 10; i++ {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", localPort))
		if err == nil {
			var ver struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&ver)
			resp.Body.Close()
			if ver.WebSocketDebuggerURL != "" {
				if u, perr := url.Parse(ver.WebSocketDebuggerURL); perr == nil {
					u.Host = fmt.Sprintf("127.0.0.1:%d", localPort)
					wsURL = u.String()
					break
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	fmt.Println(wsURL)
	fmt.Fprintf(os.Stderr, "✓ CDP forwarded from %s (127.0.0.1:9222 → 127.0.0.1:%d). Press Ctrl+C to stop.\n", sb.Name, localPort)
	<-fwdCtx.Done()
	return nil
}

func cmdVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	var (
		portFlag       = fs.Int("port", 3000, "sandbox localhost port to verify")
		pathFlag       = fs.String("path", "/", "URL path to verify")
		requireBrowser = fs.Bool("require-browser", false, "fail instead of falling back to HTTP check if Playwright is missing")
		screenshotPath = fs.String("screenshot", "", "save verification PNG screenshot to local path")
		jsonOut        = fs.Bool("json", false, "output JSON result")
	)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	target, rawURL := fs.Arg(0), fs.Arg(1)
	if target == "" {
		return fmt.Errorf("usage: yass verify <id|name> [--port 3000] [--path /] [--require-browser] [--screenshot ./shot.png] [--json]")
	}
	port := *portFlag
	reqPath := *pathFlag
	if rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil {
			if p, perr := strconv.Atoi(u.Port()); perr == nil && p > 0 {
				port = p
			}
			if u.Path != "" {
				reqPath = u.Path
			}
		}
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	res, err := tc.VerifySandbox(ctx, target, protocol.VerifyRequest{
		Port:              port,
		Path:              reqPath,
		RequireBrowser:    *requireBrowser,
		IncludeScreenshot: *screenshotPath != "",
	})
	if err != nil {
		return err
	}
	if *screenshotPath != "" && res.ScreenshotBase64 != "" {
		pngBytes, derr := base64.StdEncoding.DecodeString(res.ScreenshotBase64)
		if derr != nil {
			return fmt.Errorf("decode screenshot: %w", derr)
		}
		if err := os.WriteFile(*screenshotPath, pngBytes, 0o644); err != nil {
			return fmt.Errorf("write screenshot %s: %w", *screenshotPath, err)
		}
		res.Screenshot = *screenshotPath
	}

	if *jsonOut {
		out := struct {
			Mode          string   `json:"mode"`
			Status        int      `json:"status"`
			ConsoleErrors []string `json:"console_errors"`
			Screenshot    string   `json:"screenshot"`
		}{
			Mode:          res.Mode,
			Status:        res.Status,
			ConsoleErrors: res.ConsoleErrors,
			Screenshot:    res.Screenshot,
		}
		if out.ConsoleErrors == nil {
			out.ConsoleErrors = []string{}
		}
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
	}

	if res.Error != "" {
		return fmt.Errorf("%s", res.Error)
	}
	if res.Status == 0 || res.Status >= 400 {
		return fmt.Errorf("%s check failed: HTTP %d", res.Mode, res.Status)
	}
	if len(res.ConsoleErrors) > 0 {
		if !*jsonOut {
			fmt.Fprintf(os.Stderr, "✗ Browser check failed: HTTP %d, %d console error(s):\n", res.Status, len(res.ConsoleErrors))
			for _, e := range res.ConsoleErrors {
				fmt.Fprintf(os.Stderr, "  - %s\n", e)
			}
		}
		return fmt.Errorf("console errors: %s", strings.Join(res.ConsoleErrors, "; "))
	}

	if !*jsonOut {
		if res.Mode == "browser" {
			shotNote := ""
			if res.Screenshot != "" {
				shotNote = ", screenshot saved to " + res.Screenshot
			}
			fmt.Printf("✓ Browser check: HTTP %d, 0 console errors%s\n", res.Status, shotNote)
		} else {
			fmt.Printf("✓ HTTP check only (no browser in this sandbox): HTTP %d\n", res.Status)
		}
	}
	return nil
}

func cmdBench(ctx context.Context, args []string) error {
	if len(args) < 1 || args[0] != "start" {
		return fmt.Errorf("usage: yass bench start [--n 10] [--image ubuntu:24.04] [--from <snap>] [--browser]")
	}
	fs := flag.NewFlagSet("bench start", flag.ExitOnError)
	var (
		n       = fs.Int("n", 10, "number of create+destroy iterations")
		image   = fs.String("image", "ubuntu:24.04", "base image")
		from    = fs.String("from", "", "optional saved snapshot name")
		browser = fs.Bool("browser", false, "benchmark --browser sandboxes")
	)
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	if *n <= 0 {
		return fmt.Errorf("--n must be positive")
	}

	tc, srv, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	h, err := tc.Health(ctx)
	if err != nil {
		return err
	}

	memMB := 512
	if *browser {
		memMB = 1024
	}

	durations := make([]time.Duration, 0, *n)
	fmt.Printf("→ Benchmarking %d sandbox starts on %s (%s/%s, runtime=%s, browser=%v)...\n",
		*n, srv.Name, h.Host.OS, h.Host.Arch, h.RuntimeName(), *browser)

	for i := 0; i < *n; i++ {
		name := fmt.Sprintf("bench-%d-%d", i+1, time.Now().UnixNano()%100000)
		t0 := time.Now()
		sb, err := tc.CreateSandbox(ctx, protocol.CreateSandboxRequest{
			Name:     name,
			Image:    *image,
			From:     *from,
			VCPUs:    1,
			MemoryMB: memMB,
			Browser:  *browser,
		})
		if err != nil {
			return fmt.Errorf("iteration %d create failed: %w", i+1, err)
		}
		elapsed := time.Since(t0)
		durations = append(durations, elapsed)
		_ = deleteSandboxForCleanup(ctx, tc, sb.ID)
		fmt.Printf("  [%2d/%d] %d ms\n", i+1, *n, elapsed.Milliseconds())
	}

	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	pct := func(p float64) time.Duration {
		idx := int(float64(len(durations)-1) * p)
		return durations[idx]
	}

	fmt.Printf("\nResults (%d runs on %s):\n", len(durations), h.Host.Hostname)
	fmt.Printf("  min:    %d ms\n", durations[0].Milliseconds())
	fmt.Printf("  median: %d ms\n", pct(0.50).Milliseconds())
	fmt.Printf("  p90:    %d ms\n", pct(0.90).Milliseconds())
	fmt.Printf("  p99:    %d ms\n", pct(0.99).Milliseconds())
	fmt.Printf("  max:    %d ms\n", durations[len(durations)-1].Milliseconds())
	return nil
}

func cmdEvents(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("events", flag.ExitOnError)
	sandbox := fs.String("sandbox", "", "filter events to a single sandbox ID or name")
	sandboxShort := fs.String("s", "", "shorthand for --sandbox")
	replay := fs.Int("replay", 0, "replay up to N recent events before streaming live")
	replayShort := fs.Int("n", 0, "shorthand for --replay")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return err
	}
	filter := *sandbox
	if filter == "" {
		filter = *sandboxShort
	}
	replayN := *replay
	if replayN == 0 {
		replayN = *replayShort
	}

	tc, srv, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if filter != "" {
		fmt.Printf("→ Streaming live events for %s from %s (Ctrl+C to stop)...\n", filter, srv.Name)
	} else {
		fmt.Printf("→ Streaming live events from %s (Ctrl+C to stop)...\n", srv.Name)
	}
	return quietOnSignal(sigCtx, tc.StreamEventsWithOptions(sigCtx, filter, replayN, func(evType, data string) {
		fmt.Printf("[%s] %-16s %s\n", time.Now().Format("15:04:05"), evType, data)
	}))
}

func cmdMCP(ctx context.Context) error {
	return mcp.ServeStdioLazy(ctx, mcpConnect, os.Stdin, os.Stdout)
}

func mcpConnect(context.Context) (mcp.Client, error) {
	tc, srv, err := connectActive()
	if err != nil {
		if srv.Name == "" {
			return nil, err
		}
		return nil, fmt.Errorf("yass could not reach server %q: %v. Start the server and call the tool again.", srv.Name, err)
	}
	return tc, nil
}

func cmdForward(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("forward", flag.ExitOnError)
	public := fs.Bool("public", false, "also expose as a public HTTPS URL via ngrok")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	pos := fs.Args()
	if len(pos) < 2 {
		return fmt.Errorf("usage: yass forward [--public] <id|name> <remote-port> [local-port]")
	}
	target := pos[0]
	remotePort, err := strconv.Atoi(pos[1])
	if err != nil || remotePort <= 0 {
		return fmt.Errorf("invalid remote port: %s", pos[1])
	}
	localPort := remotePort
	if len(pos) >= 3 {
		localPort, err = strconv.Atoi(pos[2])
		if err != nil || localPort <= 0 {
			return fmt.Errorf("invalid local port: %s", pos[2])
		}
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	ip, name, err := tc.SandboxIP(ctx, target)
	if err != nil {
		return err
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *public {
		pubURL, cleanup, err := tunnel.StartNgrok(sigCtx, localPort)
		if err != nil {
			return err
		}
		defer cleanup()
		fmt.Printf("✓ Forwarding http://localhost:%d  |  %s  → %s (%s:%d)\n", localPort, pubURL, name, ip, remotePort)
	} else {
		fmt.Printf("✓ Forwarding http://localhost:%d → %s (%s:%d)\n", localPort, name, ip, remotePort)
	}
	fmt.Println("  Press Ctrl+C to stop.")
	return tc.ForwardPort(sigCtx, ip, remotePort, localPort)
}

func cmdSecrets(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass secrets <add|ls|rm>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	switch args[0] {
	case "add", "set":
		fs := flag.NewFlagSet("secrets add", flag.ExitOnError)
		valFlag := fs.String("value", "", "secret value (or omit to read from stdin)")
		allowFlag := fs.String("allow-hosts", "", "comma-separated host allowlist (e.g. api.github.com,github.com)")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		name := fs.Arg(0)
		if name == "" {
			return fmt.Errorf("usage: yass secrets add <ENV_NAME> --value <secret> --allow-hosts <host1,host2>")
		}
		val := strings.TrimSpace(*valFlag)
		if val == "" {
			val, err = readHiddenSecret(fmt.Sprintf("Paste value for %s (encrypted on your server, never enters sandboxes): ", name))
			if err != nil {
				return err
			}
		}
		if val == "" {
			return fmt.Errorf("secret value is required")
		}
		if strings.TrimSpace(*allowFlag) == "" {
			return fmt.Errorf("--allow-hosts is required (e.g. --allow-hosts api.github.com)")
		}
		sec, err := tc.AddSecret(ctx, protocol.AddSecretRequest{
			Name:         name,
			Value:        val,
			AllowedHosts: strings.Split(*allowFlag, ","),
		})
		if err != nil {
			return err
		}
		fmt.Printf("✓ Stored encrypted secret %s (placeholder=%s, allowed_hosts=%s)\n", sec.Name, sec.Placeholder, strings.Join(sec.AllowedHosts, ","))
		fmt.Printf("  In sandboxes, route HTTP requests via $YASS_SECRET_PROXY/<host>/... using $%s\n", sec.Name)
		return nil

	case "ls", "list":
		secs, err := tc.ListSecrets(ctx)
		if err != nil {
			return err
		}
		if len(secs) == 0 {
			fmt.Println("No secrets configured. Run `yass secrets add GITHUB_TOKEN --value ... --allow-hosts api.github.com`.")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tPLACEHOLDER\tALLOWED HOSTS")
		for _, s := range secs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.ID, s.Name, s.Placeholder, strings.Join(s.AllowedHosts, ","))
		}
		return tw.Flush()

	case "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: yass secrets rm <name|id>")
		}
		del, err := tc.DeleteSecret(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("✓ Deleted secret %s\n", del)
		return nil

	default:
		return fmt.Errorf("unknown secrets subcommand %q (expected add, ls, rm)", args[0])
	}
}

func cmdAccounts(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass accounts <login|add|ls|rm>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	switch args[0] {
	case "login":
		provider := "claude"
		if len(args) >= 2 && !strings.HasPrefix(args[1], "-") {
			provider = strings.ToLower(args[1])
		}
		switch provider {
		case "claude", "anthropic":
			if _, err := exec.LookPath("claude"); err != nil {
				return fmt.Errorf("claude CLI not found on %s — install it first or run `yass accounts add anthropic --key <key>`", hostLabel(goruntime.GOOS))
			}
			fmt.Println("→ Opening Claude sign-in in your browser...")
			cmd := exec.CommandContext(ctx, "claude", "setup-token")
			cmd.Stdin = os.Stdin
			cmd.Stderr = os.Stderr
			out, err := cmd.Output()
			if err != nil {
				return fmt.Errorf("claude setup-token failed: %w", err)
			}
			cleanOut := strings.Join(strings.Fields(string(out)), "")
			m := regexp.MustCompile(`sk-ant-oat[A-Za-z0-9_-]+`).FindString(cleanOut)
			if m == "" {
				return fmt.Errorf("could not extract sk-ant-oat token from claude setup-token output")
			}
			acc, err := tc.AddAIAccount(ctx, protocol.AddAIAccountRequest{
				Provider: "anthropic",
				Label:    "claude-sub",
				Secret:   m,
			})
			if err != nil {
				return err
			}
			fmt.Printf("✓ Signed in! Saved %s account %s (%s) encrypted on your server\n", acc.Provider, acc.ID, acc.Label)
			return nil

		case "codex", "openai", "chatgpt":
			home, _ := os.UserHomeDir()
			authPath := filepath.Join(home, ".codex", "auth.json")
			if _, err := os.Stat(authPath); err != nil {
				if _, lookErr := exec.LookPath("codex"); lookErr != nil {
					return fmt.Errorf("codex CLI not found on %s — install it (`npm i -g @openai/codex`) or run `yass accounts add openai`", hostLabel(goruntime.GOOS))
				}
				fmt.Println("→ Opening ChatGPT / Codex sign-in in your browser...")
				loginCmd := exec.CommandContext(ctx, "codex", "login")
				loginCmd.Stdin = os.Stdin
				loginCmd.Stdout = os.Stdout
				loginCmd.Stderr = os.Stderr
				if err := loginCmd.Run(); err != nil {
					return fmt.Errorf("codex login failed: %w", err)
				}
			}
			b, err := os.ReadFile(authPath)
			if err != nil {
				return fmt.Errorf("read %s: %w", authPath, err)
			}
			var auth struct {
				OpenAIAPIKey string `json:"OPENAI_API_KEY"`
				Tokens       struct {
					AccessToken  string `json:"access_token"`
					RefreshToken string `json:"refresh_token"`
				} `json:"tokens"`
			}
			if err := json.Unmarshal(b, &auth); err != nil {
				return fmt.Errorf("parse %s: %w", authPath, err)
			}
			secretPayload := strings.TrimSpace(auth.OpenAIAPIKey)
			if secretPayload == "" && strings.TrimSpace(auth.Tokens.AccessToken) != "" {
				accessTok := strings.TrimSpace(auth.Tokens.AccessToken)
				refreshTok := strings.TrimSpace(auth.Tokens.RefreshToken)
				if refreshTok != "" {
					credObj := map[string]any{
						"type":          "codex_oauth",
						"access_token":  accessTok,
						"refresh_token": refreshTok,
						"expires_at":    extractJWTExp(accessTok),
					}
					raw, _ := json.Marshal(credObj)
					secretPayload = string(raw)
				} else {
					secretPayload = accessTok
				}
			}
			if secretPayload == "" {
				return fmt.Errorf("no token found in %s — run `codex login` or `yass accounts add openai`", authPath)
			}
			acc, err := tc.AddAIAccount(ctx, protocol.AddAIAccountRequest{
				Provider: "openai",
				Label:    "codex-sub",
				Secret:   secretPayload,
			})
			if err != nil {
				return err
			}
			fmt.Printf("✓ Signed in! Saved %s account %s (%s) encrypted on your server\n", acc.Provider, acc.ID, acc.Label)
			return nil

		default:
			return fmt.Errorf("browser login supports `claude` and `codex`; for other providers (xai, gemini, openrouter, deepseek, mistral, moonshot) use `yass accounts add %s --key <key>`", provider)
		}

	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: yass accounts add <anthropic|openai|gemini> --label <name> --key <key>")
		}
		provider := ""
		flagArgs := args[1:]
		if !strings.HasPrefix(args[1], "-") {
			provider = args[1]
			flagArgs = args[2:]
		}

		fs := flag.NewFlagSet("accounts add", flag.ExitOnError)
		var (
			label = fs.String("label", "", "friendly label")
			key   = fs.String("key", "", "API key")
		)
		if err := fs.Parse(flagArgs); err != nil {
			return err
		}
		if provider == "" {
			if fs.NArg() < 1 {
				return fmt.Errorf("usage: yass accounts add <provider> --key <key>")
			}
			provider = fs.Arg(0)
		}
		secret := strings.TrimSpace(*key)
		if secret == "" {
			secret, err = readHiddenSecret(fmt.Sprintf("Enter API key for %s (hidden, encrypted on your server): ", provider))
			if err != nil {
				return err
			}
		}
		if secret == "" {
			return fmt.Errorf("API key is required")
		}
		acc, err := tc.AddAIAccount(ctx, protocol.AddAIAccountRequest{
			Provider: provider,
			Label:    *label,
			Secret:   secret,
		})
		if err != nil {
			return err
		}
		fmt.Printf("✓ Set %s credential %s (%s) — encrypted on your server\n", acc.Provider, acc.ID, acc.Label)
		return nil

	case "ls", "list":
		accs, err := tc.ListAIAccounts(ctx)
		if err != nil {
			return err
		}
		if len(accs) == 0 {
			fmt.Println("No AI credentials configured. Run `yass accounts add anthropic --key ...`")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tPROVIDER\tLABEL\tSTATUS")
		for _, a := range accs {
			fmt.Fprintf(tw, "%s\t%s\t%s\tactive\n", a.ID, a.Provider, a.Label)
		}
		return tw.Flush()

	case "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: yass accounts rm <id|label>")
		}
		deleted, err := tc.DeleteAIAccount(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("✓ Removed AI account %s\n", deleted)
		return nil

	default:
		return fmt.Errorf("unknown accounts subcommand: %s", args[0])
	}
}

func readHiddenSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 64*1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func extractJWTExp(jwt string) int64 {
	parts := strings.Split(jwt, ".")
	if len(parts) < 2 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

func cmdDelete(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: yass rm <id|name|--all>")
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	if args[0] == "--all" || args[0] == "-a" {
		sbs, err := tc.ListSandboxes(ctx)
		if err != nil {
			return err
		}
		if len(sbs) == 0 {
			fmt.Println("No sandboxes to delete.")
			return nil
		}
		for _, sb := range sbs {
			if _, err := tc.DeleteSandbox(ctx, sb.ID); err != nil {
				fmt.Fprintf(os.Stderr, "✗ failed to delete %s (%s): %v\n", sb.ID, sb.Name, err)
			} else {
				fmt.Printf("✓ Deleted %s (%s)\n", sb.ID, sb.Name)
			}
		}
		return nil
	}

	deleted, err := tc.DeleteSandbox(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Printf("✓ Deleted sandbox %s\n", deleted)
	return nil
}

func connectActive() (*tunnel.Client, config.ServerConfig, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, config.ServerConfig{}, err
	}
	srv, err := cfg.Active()
	if err != nil {
		return nil, config.ServerConfig{}, err
	}
	tc, err := connectServer(srv)
	if err != nil {
		return recoverLima(cfg.ActiveServer, srv, err)
	}
	return tc, srv, nil
}
