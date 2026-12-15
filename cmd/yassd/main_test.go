package main

import (
	"slices"
	"testing"
)

func TestIsBridgeInterface(t *testing.T) {
	allowed := []string{"docker0", "nerdctl0", "cni0", "yassbr0", "yassbr-deny", "br-a1b2c3d4"}
	for _, name := range allowed {
		if !isBridgeInterface(name) {
			t.Errorf("expected bridge interface %q to be allowed", name)
		}
	}
	rejected := []string{"eth0", "ens3", "en0", "wlan0", "tailscale0", "wg0"}
	for _, name := range rejected {
		if isBridgeInterface(name) {
			t.Errorf("expected non-bridge interface %q to be rejected", name)
		}
	}
}

func TestResolveProxyAddrs(t *testing.T) {
	explicit := resolveProxyAddrs("127.0.0.1:9999")
	if len(explicit) != 1 || explicit[0] != "127.0.0.1:9999" {
		t.Fatalf("explicit = %v, want [127.0.0.1:9999]", explicit)
	}
	auto := resolveProxyAddrs("auto")
	for _, want := range []string{"127.0.0.1:7743", "10.96.0.1:7743", "10.98.0.1:7743"} {
		if !slices.Contains(auto, want) {
			t.Fatalf("auto = %v, expected %s", auto, want)
		}
	}
	for _, addr := range auto {
		if addr == "0.0.0.0:7743" || addr == ":7743" {
			t.Fatalf("auto must never bind wildcard address, got %v", auto)
		}
	}
}

func TestListenProxy(t *testing.T) {
	ln, err := listenProxy(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	if _, err := listenProxy(t.Context(), "127.0.0.1:bad"); err == nil {
		t.Fatal("expected error for a bad port")
	}
}
