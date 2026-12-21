package protocol

import (
	"errors"
	"strings"
)

const (
	NetworkAllow = "allow"
	NetworkDeny  = "deny"
)

var ErrNetworkPolicy = errors.New("network_policy must be allow or deny")

func ParseNetworkPolicy(value string) (string, error) {
	switch v := strings.TrimSpace(value); v {
	case "", NetworkAllow, NetworkDeny:
		return v, nil
	default:
		return "", ErrNetworkPolicy
	}
}

func InheritNetworkPolicy(stored string) string {
	switch stored {
	case "", NetworkAllow:
		return NetworkAllow
	default:
		return NetworkDeny
	}
}
