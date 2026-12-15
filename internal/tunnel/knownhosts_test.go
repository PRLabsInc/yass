package tunnel_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/tunnel"
	"golang.org/x/crypto/ssh"
)

func genPubKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh pub: %v", err)
	}
	return sshPub
}

func TestTOFUHostKeyPinningAndMismatchRejection(t *testing.T) {
	khPath := filepath.Join(t.TempDir(), "known_hosts")
	cb := tunnel.TOFUHostKeyCallback(khPath)

	key1 := genPubKey(t)
	key2 := genPubKey(t)
	addr := &net.TCPAddr{IP: net.ParseIP("203.0.113.74"), Port: 22}

	// 1. First connection pins key1
	if err := cb("203.0.113.74:22", addr, key1); err != nil {
		t.Fatalf("first TOFU connect failed: %v", err)
	}
	// 2. Subsequent connection with same key succeeds
	if err := cb("203.0.113.74:22", addr, key1); err != nil {
		t.Fatalf("repeat connect with pinned key failed: %v", err)
	}
	// 3. Connection with a different key is rejected!
	if err := cb("203.0.113.74:22", addr, key2); err == nil {
		t.Fatalf("expected MITM/mismatch error for different host key, got nil")
	}
}

func genECDSAPubKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen ecdsa key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("ssh pub: %v", err)
	}
	return sshPub
}

func TestTOFURejectsDifferentKeyTypeForPinnedHost(t *testing.T) {
	khPath := filepath.Join(t.TempDir(), "known_hosts")
	cb := tunnel.TOFUHostKeyCallback(khPath)
	addr := &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 22}

	pinned := genPubKey(t)
	if err := cb("203.0.113.7:22", addr, pinned); err != nil {
		t.Fatalf("first TOFU connect failed: %v", err)
	}
	before, err := os.ReadFile(khPath)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}

	err = cb("203.0.113.7:22", addr, genECDSAPubKey(t))
	if err == nil {
		t.Fatalf("a different key type for a pinned host was trusted")
	}
	for _, want := range []string{"KEY TYPE CHANGED", "ssh-ed25519", "ecdsa-sha2-nistp256", khPath} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}

	after, err := os.ReadFile(khPath)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("known_hosts changed after a rejected key:\n%s", after)
	}
	if err := cb("203.0.113.7:22", addr, pinned); err != nil {
		t.Fatalf("pinned key rejected after a downgrade attempt: %v", err)
	}
	if err := cb("203.0.113.8:22", addr, genECDSAPubKey(t)); err != nil {
		t.Fatalf("first use of another host failed: %v", err)
	}
}
