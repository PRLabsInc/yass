package container

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// When yassd drives containerd through nerdctl (e.g. a Lima VM with no
// Docker), nothing has configured gVisor the way `runsc install` configures
// it for Docker. Two defaults then break sandboxes:
//
//   - runsc keeps the container rootfs overlay in its own filestore, so
//     `nerdctl commit` sees no changes and every snapshot comes out empty.
//     Running runsc with --overlay2=none writes changes to the host
//     snapshotter instead, where commit can capture them.
//   - nerdctl's CNI chain has no loopback plugin, so `lo` stays DOWN in the
//     sandbox's network namespace and gVisor never creates a loopback
//     interface: nothing inside the sandbox can listen on 127.0.0.1.
//
// EnsureHostSetup installs a runsc wrapper with the right flags and
// creates yass's own CNI networks with loopback in their chain.

const (
	nerdctlNetName   = "yass-net"
	nerdctlNetSubnet = "10.96.0.0/16"
)

var cniConfDir = "/etc/cni/net.d"

func isNerdctl(cli string) bool {
	return filepath.Base(cli) == "nerdctl"
}

func runscWrapperScript(runscPath string) string {
	return fmt.Sprintf("#!/bin/sh\n# Written by yassd: run gVisor with an overlay that `nerdctl commit` can see.\nexec %s --overlay2=none \"$@\"\n", runscPath)
}

func (b *Backend) EnsureHostSetup(ctx context.Context, dataDir string) error {
	if !isNerdctl(b.cli) {
		return b.ensureDockerNetworks(ctx, dataDir)
	}
	wrapper := ""
	if b.useGVisor {
		wrapper = filepath.Join(dataDir, "bin", "runsc-yass")
		if err := ensureRunscWrapper(wrapper); err != nil {
			return err
		}
	}
	if err := b.ensureLoopbackNetwork(ctx, nerdctlNetName, nerdctlNetSubnet, false); err != nil {
		return err
	}
	if err := b.ensureLoopbackNetwork(ctx, isolatedNetName, isolatedNetSubnet, true); err != nil {
		return err
	}
	if wrapper != "" {
		b.runtime = wrapper
	}
	b.defaultNetwork = nerdctlNetName
	b.defaultGateway = dockerNetGateway
	return b.isolateNerdctlNetworks(ctx)
}

func ensureRunscWrapper(runscWrapperPath string) error {
	runscPath, err := exec.LookPath("runsc")
	if err != nil {
		return fmt.Errorf("runsc not found: %w", err)
	}
	want := runscWrapperScript(runscPath)
	if cur, err := os.ReadFile(runscWrapperPath); err != nil || string(cur) != want {
		if err := os.MkdirAll(filepath.Dir(runscWrapperPath), 0o755); err != nil {
			return fmt.Errorf("create runsc wrapper dir: %w", err)
		}
		if err := os.WriteFile(runscWrapperPath, []byte(want), 0o755); err != nil {
			return fmt.Errorf("write runsc wrapper: %w", err)
		}
	}
	return nil
}

func (b *Backend) isolateNerdctlNetworks(ctx context.Context) error {
	var bridges []string
	for _, name := range []string{nerdctlNetName, isolatedNetName} {
		path, err := findNerdctlConflist(name)
		if err != nil {
			return err
		}
		br, err := conflistBridge(path)
		if err != nil {
			return err
		}
		bridges = append(bridges, br)
	}
	if err := enableBridgeNetfilter(ctx); err != nil {
		return err
	}
	if err := b.applyFirewalls(ctx, bridges, bridges[1]); err != nil {
		return err
	}
	b.isolated = true
	return nil
}

func conflistBridge(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var conf struct {
		Plugins []struct {
			Type   string `json:"type"`
			Bridge string `json:"bridge"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	for _, p := range conf.Plugins {
		if p.Type == "bridge" && p.Bridge != "" {
			return p.Bridge, nil
		}
	}
	return "", fmt.Errorf("no bridge plugin in %s", path)
}

func (b *Backend) ensureLoopbackNetwork(ctx context.Context, name, subnet string, internal bool) error {
	if _, err := b.run(ctx, "network", "inspect", name); err != nil {
		args := []string{"network", "create", "--subnet", subnet}
		if internal {
			args = append(args, "--internal")
		}
		args = append(args, name)
		if out, err := b.run(ctx, args...); err != nil {
			return fmt.Errorf("create network %s: %w (%s)", name, err, strings.TrimSpace(out))
		}
	}
	path, err := findNerdctlConflist(name)
	if err != nil {
		return err
	}
	if err := addLoopbackPlugin(path); err != nil {
		return err
	}
	if internal {
		return enableBridgeGateway(path)
	}
	return nil
}

// findNerdctlConflist locates nerdctl's CNI config for a network. nerdctl
// writes it as nerdctl-<name>.conflist, in a per-namespace subdirectory for
// networks it creates after the default bridge.
func findNerdctlConflist(name string) (string, error) {
	file := "nerdctl-" + name + ".conflist"
	for _, pattern := range []string{filepath.Join(cniConfDir, file), filepath.Join(cniConfDir, "*", file)} {
		matches, _ := filepath.Glob(pattern)
		if len(matches) > 0 {
			return matches[0], nil
		}
	}
	return "", fmt.Errorf("CNI config for network %s not found under %s", name, cniConfDir)
}

// addLoopbackPlugin appends the CNI loopback plugin to a conflist unless it is
// already there. Unknown fields are kept as they are.
func addLoopbackPlugin(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var conf map[string]any
	if err := json.Unmarshal(raw, &conf); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	plugins, _ := conf["plugins"].([]any)
	for _, p := range plugins {
		if m, ok := p.(map[string]any); ok && m["type"] == "loopback" {
			return nil
		}
	}
	conf["plugins"] = append(plugins, map[string]any{"type": "loopback"})
	out, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

func enableBridgeGateway(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var conf map[string]any
	if err := json.Unmarshal(raw, &conf); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	plugins, _ := conf["plugins"].([]any)
	for _, p := range plugins {
		m, ok := p.(map[string]any)
		if !ok || m["type"] != "bridge" {
			continue
		}
		if m["isGateway"] == true {
			return nil
		}
		m["isGateway"] = true
		out, err := json.MarshalIndent(conf, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(path, append(out, '\n'), 0o644)
	}
	return fmt.Errorf("no bridge plugin in %s", path)
}
