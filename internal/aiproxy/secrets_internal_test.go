package aiproxy

import (
	"net"
	"testing"
)

func TestIsBlockedSecretIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254",
		"100.64.0.0", "100.64.0.1", "100.100.100.200", "100.127.255.255",
		"0.0.0.0", "0.1.2.3", "192.0.0.8", "198.18.0.1", "198.19.255.255",
		"240.0.0.1", "255.255.255.255", "224.0.0.1",
		"::", "::1", "fe80::1", "fc00::1", "fd12:3456::1", "ff02::1",
		"::ffff:100.100.100.200", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "2001:db8::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("bad test ip %q", s)
		}
		if !isBlockedSecretIP(ip) {
			t.Errorf("isBlockedSecretIP(%s) = false, want true", s)
		}
	}
	if !isBlockedSecretIP(nil) {
		t.Error("a nil ip must be blocked")
	}

	allowed := []string{
		"1.1.1.1", "8.8.8.8", "100.63.255.255", "100.128.0.0", "140.82.112.3",
		"198.17.255.255", "198.20.0.0", "2606:4700:4700::1111", "2a00:1450:4001::200e",
	}
	for _, s := range allowed {
		if isBlockedSecretIP(net.ParseIP(s)) {
			t.Errorf("isBlockedSecretIP(%s) = true, want false", s)
		}
	}
}

func TestValidateSecretTargetHost(t *testing.T) {
	valid := []string{"api.github.com", "API.GitHub.com", "api.github.com.", "a.b.c.example.io", "xn--bcher-kva.example"}
	for _, h := range valid {
		if !validateSecretTargetHost(h) {
			t.Errorf("validateSecretTargetHost(%q) = false, want true", h)
		}
	}
	invalid := []string{
		"", ".", "..", "localhost", "localhost.", "LOCALHOST.", "localhost...",
		"app.localhost.", "metadata.google.internal", "metadata.google.internal.",
		"host.yass.internal.", "printer.local.", "127.0.0.1", "127.0.0.1.",
		"169.254.169.254.", "::1", "127.1", "10.1", "0x7f.1", "2130706433",
		"example", "a..b.com", ".example.com", "user@example.com", "example.com:443",
		"example.com/path", "exa mple.com",
	}
	for _, h := range invalid {
		if validateSecretTargetHost(h) {
			t.Errorf("validateSecretTargetHost(%q) = true, want false", h)
		}
	}
}

func TestSplitSecretPath(t *testing.T) {
	cases := []struct {
		path  string
		token string
		host  string
		rest  string
		ok    bool
	}{
		{"/secret/api.github.com/user", "", "api.github.com", "/user", true},
		{"/secret/api.github.com", "", "api.github.com", "/", true},
		{"/secret/api.github.com./user", "", "api.github.com", "/user", true},
		{"/secret/yass_sbx_abc/api.github.com/user/repos", "yass_sbx_abc", "api.github.com", "/user/repos", true},
		{"/secret/yass_sbx_abc/api.github.com", "yass_sbx_abc", "api.github.com", "/", true},
		{"/secret/yass_sbx_abc/API.GitHub.com./", "yass_sbx_abc", "api.github.com", "/", true},
		{"/secret/yass_sbx_abc/localhost./x", "yass_sbx_abc", "", "", false},
		{"/secret/yass_sbx_abc", "yass_sbx_abc", "", "", false},
		{"/secret/yass_sbx_abc/", "yass_sbx_abc", "", "", false},
		{"/secret/yass_sbx_abc/yass_sbx_def/api.github.com", "yass_sbx_abc", "", "", false},
		{"/secret/", "", "", "", false},
		{"/other/api.github.com", "", "", "", false},
	}
	for _, c := range cases {
		token, host, rest, ok := splitSecretPath(c.path)
		if token != c.token || host != c.host || rest != c.rest || ok != c.ok {
			t.Errorf("splitSecretPath(%q) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				c.path, token, host, rest, ok, c.token, c.host, c.rest, c.ok)
		}
	}
}

func TestSplitSecretPathKeepsAHostThatLooksLikeATokenPrefix(t *testing.T) {
	token, host, rest, ok := splitSecretPath("/secret/yass_sbx_api.example.com/x")
	if token != "" || host != "yass_sbx_api.example.com" || rest != "/x" || !ok {
		t.Fatalf("got (%q, %q, %q, %v)", token, host, rest, ok)
	}
}
