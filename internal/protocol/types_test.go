package protocol

import "testing"

func TestHealthRuntimeName(t *testing.T) {
	h := HealthResponse{Runtime: "gVisor", Host: HostCapabilities{PreferredRuntime: "kvm"}}
	if h.RuntimeName() != "gVisor" {
		t.Fatalf("got %q", h.RuntimeName())
	}
	h.Runtime = ""
	if h.RuntimeName() != "kvm" {
		t.Fatalf("older servers must fall back to the preferred runtime, got %q", h.RuntimeName())
	}
}
