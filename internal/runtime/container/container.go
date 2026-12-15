package container

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	isolatedNetName    = "yass-isolated"
	isolatedNetSubnet  = "10.98.0.0/16"
	isolatedNetGateway = "10.98.0.1"
)

type Backend struct {
	cli       string
	useGVisor bool
	// runtime is the --runtime value for gVisor sandboxes; EnsureHostSetup
	// replaces it with a wrapper on nerdctl hosts.
	runtime string
	// defaultNetwork, when set, is the network for sandboxes that may reach
	// the internet; empty means the CLI's default bridge.
	defaultNetwork string
	defaultGateway string
	resolvConf     string
	iptables       iptablesFunc
	ip6tables      iptablesFunc
	isolated       bool
	outputCap      int
}

func New() (*Backend, error) {
	if p, err := exec.LookPath("docker"); err == nil {
		if exec.Command(p, "info").Run() == nil {
			return &Backend{cli: p, useGVisor: detectGVisor(p), runtime: "runsc"}, nil
		}
	}
	if p, err := exec.LookPath("nerdctl"); err == nil {
		return &Backend{cli: p, useGVisor: detectRunscBinary(), runtime: "runsc"}, nil
	}
	if p, err := exec.LookPath("docker"); err == nil {
		return &Backend{cli: p, useGVisor: detectGVisor(p), runtime: "runsc"}, nil
	}
	return nil, errors.New("no container runtime found (need nerdctl/containerd or docker)")
}

func NewWithOptions(cli string, useGVisor bool) *Backend {
	return &Backend{cli: cli, useGVisor: useGVisor, runtime: "runsc"}
}

func detectGVisor(dockerBin string) bool {
	if !detectRunscBinary() {
		return false
	}
	out, err := exec.Command(dockerBin, "info", "--format", "{{json .Runtimes}}").CombinedOutput()
	return err == nil && strings.Contains(string(out), "runsc")
}

func detectRunscBinary() bool {
	_, err := exec.LookPath("runsc")
	return err == nil
}

func (b *Backend) Name() string {
	if b.useGVisor {
		return "gVisor"
	}
	return "container"
}

func containerName(id string) string { return "yass-" + id }

func (b *Backend) BuildCreateArgs(sb *protocol.Sandbox) []string {
	pidsLimit := "256"
	if sb.Browser {
		pidsLimit = "1024"
	}
	args := []string{
		"run", "-d",
		"--name", containerName(sb.ID),
		"--hostname", sb.Name,
		"--cpus", fmt.Sprintf("%d", sb.VCPUs),
		"--memory", fmt.Sprintf("%dm", sb.MemoryMB),
		"--pids-limit", pidsLimit,
		"--cap-drop", "ALL",
		"--cap-add", "CHOWN",
		"--cap-add", "SETUID",
		"--cap-add", "SETGID",
		"--cap-add", "DAC_OVERRIDE",
		"--cap-add", "FOWNER",
		"--security-opt", "no-new-privileges:true",
		"--workdir", "/workspace",
		"--label", "yass.managed=true",
		"--label", "yass.id=" + sb.ID,
		"--label", "yass.name=" + sb.Name,
	}
	if sb.Browser {
		args = append(args,
			"--shm-size", "1g",
			"-e", "DISPLAY=:99",
			"-e", "NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules",
			"-e", "PLAYWRIGHT_BROWSERS_PATH=/ms-playwright",
		)
	}

	if b.useGVisor {
		args = append(args, "--runtime", b.runtime)
	}

	proxyHost := "host-gateway"
	if sb.NetworkPolicy == "deny" {
		args = append(args, "--network", isolatedNetName)
		proxyHost = isolatedNetGateway
	} else if b.defaultNetwork != "" {
		args = append(args, "--network", b.defaultNetwork)
		if b.defaultGateway != "" {
			proxyHost = b.defaultGateway
		}
		if b.resolvConf != "" {
			args = append(args, "-v", b.resolvConf+":/etc/resolv.conf:ro")
		}
	}
	args = append(args, "--add-host", "host.yass.internal:"+proxyHost)

	if sb.ProxyToken != "" {
		args = append(args,
			"-e", "ANTHROPIC_BASE_URL=http://host.yass.internal:7743/anthropic",
			"-e", "ANTHROPIC_API_KEY="+sb.ProxyToken,
			"-e", "OPENAI_BASE_URL=http://host.yass.internal:7743/openai/v1",
			"-e", "OPENAI_API_KEY="+sb.ProxyToken,
			"-e", "GOOGLE_GEMINI_BASE_URL=http://host.yass.internal:7743/gemini",
			"-e", "GEMINI_API_KEY="+sb.ProxyToken,
			"-e", "XAI_BASE_URL=http://host.yass.internal:7743/xai/v1",
			"-e", "XAI_API_KEY="+sb.ProxyToken,
			"-e", "OPENROUTER_BASE_URL=http://host.yass.internal:7743/openrouter/v1",
			"-e", "OPENROUTER_API_KEY="+sb.ProxyToken,
			"-e", "DEEPSEEK_BASE_URL=http://host.yass.internal:7743/deepseek/v1",
			"-e", "DEEPSEEK_API_KEY="+sb.ProxyToken,
			"-e", "MISTRAL_BASE_URL=http://host.yass.internal:7743/mistral/v1",
			"-e", "MISTRAL_API_KEY="+sb.ProxyToken,
			"-e", "MOONSHOT_BASE_URL=http://host.yass.internal:7743/moonshot/v1",
			"-e", "MOONSHOT_API_KEY="+sb.ProxyToken,
		)
	}

	if len(sb.SecretEnv) > 0 {
		args = append(args, "-e", "YASS_SECRET_PROXY=http://host.yass.internal:7743/secret/"+sb.ProxyToken)
		keys := make([]string, 0, len(sb.SecretEnv))
		for k := range sb.SecretEnv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "-e", k+"="+sb.SecretEnv[k])
		}
	}

	args = append(args,
		sb.Image,
		"/bin/sh", "-c", "mkdir -p /workspace && exec sleep infinity",
	)
	return args
}

func (b *Backend) Create(ctx context.Context, sb *protocol.Sandbox) error {
	if sb.NetworkPolicy == "deny" && !isNerdctl(b.cli) {
		_, _ = b.run(ctx, dockerNetworkCreateArgs(isolatedNetName, isolatedNetSubnet, isolatedNetGateway, isolatedBridge, true)...)
	} else if sb.NetworkPolicy == "deny" {
		_, _ = b.run(ctx, "network", "create", "--internal", "--subnet", isolatedNetSubnet, "--gateway", isolatedNetGateway, isolatedNetName)
	}
	args := b.BuildCreateArgs(sb)
	if out, err := b.run(ctx, args...); err != nil {
		return fmt.Errorf("create container %s: %w (%s)", sb.ID, err, strings.TrimSpace(out))
	}
	if b.isolated && isNerdctl(b.cli) {
		if err := b.pinForward(ctx); err != nil {
			return fmt.Errorf("isolate sandbox %s: %w", sb.ID, err)
		}
	}
	return nil
}

func (b *Backend) Start(ctx context.Context, id string) error {
	if out, err := b.run(ctx, "start", containerName(id)); err != nil {
		return fmt.Errorf("start container %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	return nil
}

func (b *Backend) Stop(ctx context.Context, id string) error {
	if out, err := b.run(ctx, "stop", "-t", "5", containerName(id)); err != nil {
		return fmt.Errorf("stop container %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	return nil
}

func (b *Backend) Delete(ctx context.Context, id string) error {
	out, err := b.run(ctx, "rm", "-f", containerName(id))
	if err != nil {
		lower := strings.ToLower(out)
		if strings.Contains(lower, "no such container") || strings.Contains(lower, "not found") {
			return nil
		}
		return fmt.Errorf("delete container %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	return nil
}

func (b *Backend) Exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"exec"}
	if req.WorkDir != "" {
		args = append(args, "-w", req.WorkDir)
	}
	for k, v := range req.Env {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	args = append(args, containerName(id), "/bin/sh", "-c", req.Command)

	start := time.Now()
	cmd := exec.CommandContext(execCtx, b.cli, args...)
	stdout := &cappedOutput{limit: b.execOutputCap()}
	stderr := &cappedOutput{limit: b.execOutputCap()}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	elapsed := time.Since(start).Milliseconds()

	if ctx.Err() != nil {
		return nil, fmt.Errorf("exec in %s was cut off before the command finished: %w", id, ctx.Err())
	}

	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return &protocol.ExecResponse{
				ExitCode:   124,
				Stdout:     stdout.String(),
				Stderr:     stderr.String() + "\ncommand timed out",
				DurationMS: elapsed,
			}, nil
		} else if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
			if exitCode < 0 {
				return nil, fmt.Errorf("exec in %s was cut off before the command finished: the runtime client stopped (%v)", id, err)
			}
		} else {
			return nil, fmt.Errorf("exec in %s: %w", id, err)
		}
	}

	return &protocol.ExecResponse{
		ExitCode:   exitCode,
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		DurationMS: elapsed,
	}, nil
}

const (
	defaultExecOutputCap = 16 << 20
	execOutputMarker     = "\n[... %d bytes cut by yass: output limit reached ...]\n"
)

type cappedOutput struct {
	buf     bytes.Buffer
	limit   int
	dropped int64
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	room := c.limit - c.buf.Len()
	if room >= len(p) {
		return c.buf.Write(p)
	}
	if room > 0 {
		c.buf.Write(p[:room])
	}
	c.dropped += int64(len(p) - max(room, 0))
	return len(p), nil
}

func (c *cappedOutput) String() string {
	if c.dropped == 0 {
		return c.buf.String()
	}
	kept := c.buf.Bytes()
	for i := 0; i < utf8.UTFMax && len(kept) > 0; i++ {
		if r, size := utf8.DecodeLastRune(kept); r != utf8.RuneError || size != 1 {
			break
		}
		kept = kept[:len(kept)-1]
	}
	return string(kept) + fmt.Sprintf(execOutputMarker, c.dropped)
}

func (b *Backend) execOutputCap() int {
	if b.outputCap > 0 {
		return b.outputCap
	}
	return defaultExecOutputCap
}

func (b *Backend) Snapshot(ctx context.Context, sandboxID string, imageRef string) error {
	out, err := b.run(ctx, "commit", containerName(sandboxID), imageRef)
	if err != nil {
		return fmt.Errorf("commit snapshot %s -> %s: %w (%s)", sandboxID, imageRef, err, strings.TrimSpace(out))
	}
	return nil
}

// RemoveImage deletes a snapshot image.
func (b *Backend) RemoveImage(ctx context.Context, imageRef string) error {
	if out, err := b.run(ctx, "rmi", imageRef); err != nil {
		return fmt.Errorf("remove image %s: %w (%s)", imageRef, err, strings.TrimSpace(out))
	}
	return nil
}

func (b *Backend) IP(ctx context.Context, id string) (string, error) {
	out, err := b.run(ctx, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", containerName(id))
	if err != nil {
		return "", fmt.Errorf("inspect IP for %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	ip := strings.TrimSpace(out)
	if ip == "" {
		return "", fmt.Errorf("sandbox %s has no IP address", id)
	}
	return ip, nil
}

func (b *Backend) ListeningPorts(ctx context.Context, id string) ([]int, error) {
	out, err := b.run(ctx, "exec", containerName(id), "/bin/sh", "-c", "cat /proc/net/tcp /proc/net/tcp6 2>/dev/null || true")
	if err != nil {
		return nil, err
	}
	seen := make(map[int]struct{})
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}
		_, hexPort, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		p, err := strconv.ParseInt(hexPort, 16, 32)
		if err != nil || p <= 0 || p > 65535 {
			continue
		}
		seen[int(p)] = struct{}{}
	}
	ports := make([]int, 0, len(seen))
	for p := range seen {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return ports, nil
}

func (b *Backend) IsRunning(ctx context.Context, id string) bool {
	out, err := b.run(ctx, "inspect", "-f", "{{.State.Running}}", containerName(id))
	if err != nil {
		return false
	}
	return strings.TrimSpace(out) == "true"
}

func (b *Backend) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, b.cli, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
