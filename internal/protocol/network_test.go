package protocol_test

import (
	"errors"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func TestParseNetworkPolicy(t *testing.T) {
	for in, want := range map[string]string{"": "", "allow": "allow", "deny": "deny", " deny ": "deny"} {
		got, err := protocol.ParseNetworkPolicy(in)
		if err != nil || got != want {
			t.Fatalf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"denied", "none", "Deny", "off", "allow,deny"} {
		if _, err := protocol.ParseNetworkPolicy(in); !errors.Is(err, protocol.ErrNetworkPolicy) {
			t.Fatalf("%q was accepted: %v", in, err)
		}
	}
}

func TestInheritNetworkPolicyClosesUnknownValues(t *testing.T) {
	for in, want := range map[string]string{"": "allow", "allow": "allow", "deny": "deny", "denied": "deny", "none": "deny"} {
		if got := protocol.InheritNetworkPolicy(in); got != want {
			t.Fatalf("%q = %q, want %q", in, got, want)
		}
	}
}
