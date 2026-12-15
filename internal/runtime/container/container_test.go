package container_test

import (
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime/container"
)

func TestBuildCreateArgsHardeningAndProviders(t *testing.T) {
	b := container.NewWithOptions("docker", true)
	if b.Name() != "gVisor" {
		t.Fatalf("expected gVisor name, got %s", b.Name())
	}

	sb := &protocol.Sandbox{
		ID:            "yx_123",
		Name:          "box-1",
		Image:         "ubuntu:24.04",
		VCPUs:         2,
		MemoryMB:      2048,
		NetworkPolicy: "deny",
		ProxyToken:    "yass_sbx_tok",
		SecretEnv:     map[string]string{"GITHUB_TOKEN": "yass_sec_0123456789abcdef01234567"},
	}
	args := b.BuildCreateArgs(sb)
	joined := strings.Join(args, " ")

	required := []string{
		"--runtime runsc",
		"--cap-drop ALL",
		"--security-opt no-new-privileges:true",
		"--pids-limit 256",
		"--network yass-isolated",
		"--add-host host.yass.internal:10.98.0.1",
		"YASS_SECRET_PROXY=http://host.yass.internal:7743/secret/yass_sbx_tok",
		"GITHUB_TOKEN=yass_sec_0123456789abcdef01234567",
		"ANTHROPIC_BASE_URL=http://host.yass.internal:7743/anthropic",
		"OPENAI_BASE_URL=http://host.yass.internal:7743/openai/v1",
		"GOOGLE_GEMINI_BASE_URL=http://host.yass.internal:7743/gemini",
		"XAI_BASE_URL=http://host.yass.internal:7743/xai/v1",
		"OPENROUTER_BASE_URL=http://host.yass.internal:7743/openrouter/v1",
		"DEEPSEEK_BASE_URL=http://host.yass.internal:7743/deepseek/v1",
		"MISTRAL_BASE_URL=http://host.yass.internal:7743/mistral/v1",
		"MOONSHOT_BASE_URL=http://host.yass.internal:7743/moonshot/v1",
	}
	for _, want := range required {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected arg %q in: %s", want, joined)
		}
	}
}

func TestBuildCreateArgsAllowNetworkUsesHostGateway(t *testing.T) {
	b := container.NewWithOptions("docker", false)
	if b.Name() != "container" {
		t.Fatalf("expected container name, got %s", b.Name())
	}
	args := b.BuildCreateArgs(&protocol.Sandbox{
		ID:            "yx_456",
		Name:          "box-2",
		Image:         "ubuntu:24.04",
		VCPUs:         1,
		MemoryMB:      512,
		NetworkPolicy: "allow",
	})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--runtime runsc") {
		t.Fatalf("did not expect --runtime runsc when disabled")
	}
	if !strings.Contains(joined, "--add-host host.yass.internal:host-gateway") {
		t.Fatalf("expected host-gateway for allow network, got: %s", joined)
	}
	if strings.Contains(joined, "--shm-size") {
		t.Fatalf("default sandbox must not set --shm-size, got: %s", joined)
	}
}

func TestBuildCreateArgsBrowserProfile(t *testing.T) {
	b := container.NewWithOptions("docker", true)
	args := b.BuildCreateArgs(&protocol.Sandbox{
		ID:            "yx_br1",
		Name:          "browser-1",
		Image:         "yass-snap/yass-browser:latest",
		VCPUs:         2,
		MemoryMB:      2048,
		NetworkPolicy: "deny",
		Browser:       true,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--runtime runsc",
		"--pids-limit 1024",
		"--shm-size 1g",
		"DISPLAY=:99",
		"NODE_PATH=/usr/lib/node_modules:/usr/local/lib/node_modules",
		"PLAYWRIGHT_BROWSERS_PATH=/ms-playwright",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in browser args: %s", want, joined)
		}
	}
}
