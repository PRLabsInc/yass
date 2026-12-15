package container

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
)

// Stats queries live CPU, memory, PID, and network counters for a container.
// Works with both Docker and nerdctl `stats --no-stream --format "{{json .}}"`.
func (b *Backend) Stats(ctx context.Context, id string) (*protocol.SandboxStats, error) {
	out, err := b.run(ctx, "stats", "--no-stream", "--format", "{{json .}}", containerName(id))
	if err != nil {
		return nil, fmt.Errorf("stats for %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	st, err := parseStatsJSON(id, out)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// Logs returns the last `tail` lines of combined stdout/stderr for a container.
func (b *Backend) Logs(ctx context.Context, id string, tail int) (string, error) {
	if tail <= 0 {
		tail = 100
	}
	out, err := b.run(ctx, "logs", "--tail", strconv.Itoa(tail), containerName(id))
	if err != nil {
		return "", fmt.Errorf("logs for %s: %w (%s)", id, err, strings.TrimSpace(out))
	}
	return out, nil
}

// RuntimeInfo returns a human-readable description of the container CLI + OCI
// runtime and the network(s) currently attached to the sandbox container.
func (b *Backend) RuntimeInfo(ctx context.Context, id string) (runtimeDetail string, network string) {
	cliName := filepath.Base(b.cli)
	if b.useGVisor {
		runtimeDetail = fmt.Sprintf("%s (%s)", cliName, b.runtime)
	} else {
		runtimeDetail = fmt.Sprintf("%s (runc)", cliName)
	}

	if out, err := b.run(ctx, "inspect", "-f", "{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}", containerName(id)); err == nil {
		nets := strings.Fields(out)
		if len(nets) > 0 {
			network = strings.Join(nets, ", ")
		}
	}
	return runtimeDetail, network
}

// Diagnose checks the container runtime, gVisor configuration, and nerdctl CNI
// loopback setup so `yass doctor` can pinpoint misconfigurations immediately.
func (b *Backend) Diagnose(ctx context.Context, dataDir string) []protocol.DoctorCheck {
	cliName := filepath.Base(b.cli)
	var checks []protocol.DoctorCheck

	if out, err := b.run(ctx, "info"); err != nil {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "container_cli",
			Status: "fail",
			Detail: fmt.Sprintf("%s info failed: %s", cliName, strings.TrimSpace(out)),
			Hint:   fmt.Sprintf("Ensure the %s daemon is running and accessible to yassd.", cliName),
		})
	} else {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "container_cli",
			Status: "ok",
			Detail: fmt.Sprintf("%s reachable (%s)", cliName, b.cli),
		})
	}

	checks = append(checks, b.checkIsolation())
	if c, ok := b.checkLegacySandboxes(ctx); ok {
		checks = append(checks, c)
	}

	if !b.useGVisor {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "gvisor",
			Status: "warn",
			Detail: "gVisor (runsc) not active; sandboxes run under default runc",
			Hint:   "Install runsc and restart yassd for stronger kernel isolation.",
		})
		return checks
	}

	if isNerdctl(b.cli) {
		wrapperPath := filepath.Join(dataDir, "bin", "runsc-yass")
		checks = append(checks, checkRunscWrapper(wrapperPath, b.runtime))
		checks = append(checks, checkNerdctlLoopback(cniConfDir, nerdctlNetName))
	} else {
		checks = append(checks, checkDockerGVisorConfig("/etc/docker/daemon.json"))
	}

	return checks
}

func checkRunscWrapper(wrapperPath, activeRuntime string) protocol.DoctorCheck {
	raw, err := os.ReadFile(wrapperPath)
	if err != nil {
		return protocol.DoctorCheck{
			Name:   "gvisor_overlay",
			Status: "fail",
			Detail: fmt.Sprintf("runsc wrapper missing at %s", wrapperPath),
			Hint:   "Restart yassd so EnsureHostSetup creates the runsc-yass wrapper with --overlay2=none.",
		}
	}
	if !strings.Contains(string(raw), "--overlay2=none") {
		return protocol.DoctorCheck{
			Name:   "gvisor_overlay",
			Status: "warn",
			Detail: fmt.Sprintf("runsc wrapper %s does not pass --overlay2=none", wrapperPath),
			Hint:   "Snapshots may come out empty without --overlay2=none; restart yassd to regenerate the wrapper.",
		}
	}
	if activeRuntime != wrapperPath {
		return protocol.DoctorCheck{
			Name:   "gvisor_overlay",
			Status: "warn",
			Detail: fmt.Sprintf("active runtime is %q instead of %s", activeRuntime, wrapperPath),
			Hint:   "Restart yassd so sandboxes use the runsc-yass wrapper.",
		}
	}
	return protocol.DoctorCheck{
		Name:   "gvisor_overlay",
		Status: "ok",
		Detail: fmt.Sprintf("runsc-yass wrapper active (--overlay2=none) at %s", wrapperPath),
	}
}

func checkNerdctlLoopback(confDir, netName string) protocol.DoctorCheck {
	file := "nerdctl-" + netName + ".conflist"
	var found string
	for _, pattern := range []string{filepath.Join(confDir, file), filepath.Join(confDir, "*", file)} {
		matches, _ := filepath.Glob(pattern)
		if len(matches) > 0 {
			found = matches[0]
			break
		}
	}
	if found == "" {
		return protocol.DoctorCheck{
			Name:   "nerdctl_loopback",
			Status: "fail",
			Detail: fmt.Sprintf("CNI conflist for %s not found under %s", netName, confDir),
			Hint:   "Restart yassd so EnsureHostSetup creates yass-net with the loopback CNI plugin.",
		}
	}
	if !conflistHasLoopback(found) {
		return protocol.DoctorCheck{
			Name:   "nerdctl_loopback",
			Status: "fail",
			Detail: fmt.Sprintf("%s is missing the CNI loopback plugin", found),
			Hint:   "Restart yassd to patch {\"type\":\"loopback\"} into the conflist so 127.0.0.1 works inside sandboxes.",
		}
	}
	return protocol.DoctorCheck{
		Name:   "nerdctl_loopback",
		Status: "ok",
		Detail: fmt.Sprintf("%s has CNI loopback plugin (%s)", netName, found),
	}
}

func conflistHasLoopback(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var conf map[string]any
	if err := json.Unmarshal(raw, &conf); err != nil {
		return false
	}
	plugins, _ := conf["plugins"].([]any)
	for _, p := range plugins {
		if m, ok := p.(map[string]any); ok && m["type"] == "loopback" {
			return true
		}
	}
	return false
}

func checkDockerGVisorConfig(daemonJSONPath string) protocol.DoctorCheck {
	raw, err := os.ReadFile(daemonJSONPath)
	if err != nil {
		return protocol.DoctorCheck{
			Name:   "gvisor_overlay",
			Status: "warn",
			Detail: fmt.Sprintf("gVisor active, but %s could not be read", daemonJSONPath),
			Hint:   "Ensure runsc is configured with --overlay2=none in Docker's daemon.json so snapshots capture rootfs changes.",
		}
	}
	if !strings.Contains(string(raw), "overlay2=none") {
		return protocol.DoctorCheck{
			Name:   "gvisor_overlay",
			Status: "warn",
			Detail: fmt.Sprintf("gVisor active, but %s does not mention overlay2=none", daemonJSONPath),
			Hint:   "Run `sudo runsc install -- --overlay2=none && sudo systemctl restart docker` so snapshots capture rootfs changes.",
		}
	}
	return protocol.DoctorCheck{
		Name:   "gvisor_overlay",
		Status: "ok",
		Detail: fmt.Sprintf("Docker gVisor runtime configured with --overlay2=none (%s)", daemonJSONPath),
	}
}

type rawContainerStats struct {
	CPUPerc  string `json:"CPUPerc"`
	MemUsage string `json:"MemUsage"`
	MemPerc  string `json:"MemPerc"`
	NetIO    string `json:"NetIO"`
	PIDs     string `json:"PIDs"`
}

func parseStatsJSON(sandboxID, raw string) (*protocol.SandboxStats, error) {
	// Some CLIs print warnings before the JSON line; pick the last line that looks like JSON.
	var line string
	for _, l := range strings.Split(strings.TrimSpace(raw), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
			line = t
		}
	}
	if line == "" {
		return nil, fmt.Errorf("no JSON stats payload in output: %q", strings.TrimSpace(raw))
	}
	var parsed rawContainerStats
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		return nil, fmt.Errorf("parse stats json: %w", err)
	}
	memUsedBytes, memLimitBytes := parseSlashBytes(parsed.MemUsage)
	netRx, netTx := parseSlashBytes(parsed.NetIO)
	pids, _ := strconv.Atoi(strings.TrimSpace(parsed.PIDs))

	const mib = 1024.0 * 1024.0
	return &protocol.SandboxStats{
		SandboxID:     sandboxID,
		CPUPercent:    parsePercent(parsed.CPUPerc),
		MemoryUsageMB: float64(memUsedBytes) / mib,
		MemoryLimitMB: float64(memLimitBytes) / mib,
		MemoryPercent: parsePercent(parsed.MemPerc),
		PIDs:          pids,
		NetRxBytes:    netRx,
		NetTxBytes:    netTx,
	}, nil
}

func parsePercent(s string) float64 {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func parseSlashBytes(s string) (uint64, uint64) {
	left, right, ok := strings.Cut(s, "/")
	if !ok {
		return parseHumanBytes(s), 0
	}
	return parseHumanBytes(left), parseHumanBytes(right)
}

func parseHumanBytes(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "--" {
		return 0
	}
	// Split numeric prefix from unit suffix.
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
		i++
	}
	val, err := strconv.ParseFloat(s[:i], 64)
	if err != nil || val < 0 {
		return 0
	}
	unit := strings.ToLower(strings.TrimSpace(s[i:]))
	var mult float64
	switch unit {
	case "", "b":
		mult = 1
	case "kb", "k":
		mult = 1000
	case "kib":
		mult = 1024
	case "mb", "m":
		mult = 1000 * 1000
	case "mib":
		mult = 1024 * 1024
	case "gb", "g":
		mult = 1000 * 1000 * 1000
	case "gib":
		mult = 1024 * 1024 * 1024
	case "tb", "t":
		mult = 1000 * 1000 * 1000 * 1000
	case "tib":
		mult = 1024 * 1024 * 1024 * 1024
	default:
		mult = 1
	}
	return uint64(val * mult)
}

func (b *Backend) checkIsolation() protocol.DoctorCheck {
	if b.isolated {
		return protocol.DoctorCheck{
			Name:   "sandbox_isolation",
			Status: "ok",
			Detail: "sandboxes can't reach each other or host services other than the yass proxy",
		}
	}
	return protocol.DoctorCheck{
		Name:   "sandbox_isolation",
		Status: "fail",
		Detail: "sandbox network isolation is not active: sandboxes may reach each other and services on the host",
		Hint:   "Check yassd's log for the host setup error (journalctl -u yassd), fix it, then restart yassd.",
	}
}

func (b *Backend) checkLegacySandboxes(ctx context.Context) (protocol.DoctorCheck, bool) {
	out, err := b.run(ctx, "ps", "--filter", "label=yass.managed=true", "--format", `{{.Label "yass.name"}} {{.Networks}}`)
	if err != nil {
		return protocol.DoctorCheck{}, false
	}
	names := legacySandboxNames(out)
	if len(names) == 0 {
		return protocol.DoctorCheck{}, false
	}
	return protocol.DoctorCheck{
		Name:   "legacy_network",
		Status: "warn",
		Detail: fmt.Sprintf("%d sandbox(es) still on the shared default network and not isolated from each other: %s", len(names), strings.Join(names, ", ")),
		Hint:   "Fork each one (yass fork <name> <new-name>) and remove the old one; the fork joins the isolated network.",
	}, true
}

func legacySandboxNames(psOutput string) []string {
	var names []string
	for _, line := range strings.Split(psOutput, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		isolated := false
		for _, n := range strings.Split(fields[len(fields)-1], ",") {
			if n == dockerNetName || n == isolatedNetName {
				isolated = true
			}
		}
		if !isolated {
			names = append(names, strings.Join(fields[:len(fields)-1], " "))
		}
	}
	return names
}
