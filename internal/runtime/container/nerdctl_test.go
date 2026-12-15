package container

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestAddLoopbackPluginAppendsOnceAndKeepsFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nerdctl-yass-net.conflist")
	orig := `{"cniVersion":"1.0.0","name":"yass-net","nerdctlID":"abc","plugins":[{"type":"bridge","bridge":"br-1","ipam":{"type":"host-local"}},{"type":"firewall"}]}`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := addLoopbackPlugin(path); err != nil {
			t.Fatalf("addLoopbackPlugin run %d: %v", i+1, err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var conf struct {
		Name      string           `json:"name"`
		NerdctlID string           `json:"nerdctlID"`
		Plugins   []map[string]any `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		t.Fatal(err)
	}
	if conf.Name != "yass-net" || conf.NerdctlID != "abc" {
		t.Fatalf("top-level fields changed: %s", raw)
	}
	var types []string
	for _, p := range conf.Plugins {
		types = append(types, p["type"].(string))
	}
	if got := strings.Join(types, ","); got != "bridge,firewall,loopback" {
		t.Fatalf("plugins = %s, want bridge,firewall,loopback", got)
	}
	if conf.Plugins[0]["bridge"] != "br-1" {
		t.Fatalf("bridge plugin fields lost: %s", raw)
	}
}

func TestBuildCreateArgsUsesNerdctlRuntimeAndNetwork(t *testing.T) {
	b := &Backend{cli: "/usr/local/bin/nerdctl", useGVisor: true, runtime: "/var/lib/yass/bin/runsc-yass", defaultNetwork: nerdctlNetName}
	sb := &protocol.Sandbox{ID: "yx_n1", Name: "n1", Image: "ubuntu:24.04", VCPUs: 1, MemoryMB: 512, NetworkPolicy: "allow"}
	joined := strings.Join(b.BuildCreateArgs(sb), " ")
	for _, want := range []string{"--runtime /var/lib/yass/bin/runsc-yass", "--network yass-net", "--add-host host.yass.internal:host-gateway"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in: %s", want, joined)
		}
	}

	sb.NetworkPolicy = "deny"
	joined = strings.Join(b.BuildCreateArgs(sb), " ")
	if !strings.Contains(joined, "--network yass-isolated") || strings.Contains(joined, "--network yass-net") {
		t.Fatalf("deny sandbox must use only the isolated network: %s", joined)
	}
}

func TestRunscWrapperDisablesOverlay(t *testing.T) {
	got := runscWrapperScript("/usr/local/bin/runsc")
	if !strings.HasPrefix(got, "#!/bin/sh\n") || !strings.Contains(got, `exec /usr/local/bin/runsc --overlay2=none "$@"`) {
		t.Fatalf("unexpected wrapper:\n%s", got)
	}
}
