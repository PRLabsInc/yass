package tunnel

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

var knownHostsMu sync.Mutex

type knownHostPin struct {
	keyType string
	keyB64  string
}

// TOFUHostKeyCallback implements Trust-On-First-Use SSH host key pinning
// stored at knownHostsPath (defaults to ~/.config/yass/known_hosts).
func TOFUHostKeyCallback(knownHostsPath string) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		knownHostsMu.Lock()
		defer knownHostsMu.Unlock()

		path, err := resolveKnownHostsPath(knownHostsPath)
		if err != nil {
			return err
		}

		hostKey := strings.ToLower(hostname)
		keyType := key.Type()
		keyB64 := base64.StdEncoding.EncodeToString(key.Marshal())

		pins, err := loadKnownHostPins(path, hostKey)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read known_hosts: %w", err)
		}

		var pinnedTypes []string
		sameType := false
		for _, pin := range pins {
			if pin.keyType == keyType && pin.keyB64 == keyB64 {
				return nil
			}
			if pin.keyType == keyType {
				sameType = true
			}
			pinnedTypes = append(pinnedTypes, pin.keyType)
		}
		if sameType {
			return fmt.Errorf("SSH HOST KEY MISMATCH for %s (%s) — possible MITM or rebuilt server; remove the old entry from %s if expected", hostKey, keyType, path)
		}
		if len(pinnedTypes) > 0 {
			return fmt.Errorf("SSH HOST KEY TYPE CHANGED for %s: pinned as %s but the server presented %s — possible MITM or rebuilt server; remove the old entry from %s if expected", hostKey, strings.Join(pinnedTypes, ", "), keyType, path)
		}

		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintf(f, "%s %s %s\n", hostKey, keyType, keyB64)
		return err
	}
}

func resolveKnownHostsPath(knownHostsPath string) (string, error) {
	if knownHostsPath != "" {
		return knownHostsPath, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "yass", "known_hosts"), nil
}

func loadKnownHostPins(path, hostKey string) ([]knownHostPin, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var pins []knownHostPin
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 3 && fields[0] == hostKey {
			pins = append(pins, knownHostPin{keyType: fields[1], keyB64: fields[2]})
		}
	}
	return pins, sc.Err()
}

func preferredHostKeyAlgorithms(knownHostsPath, hostname string) []string {
	knownHostsMu.Lock()
	defer knownHostsMu.Unlock()

	path, err := resolveKnownHostsPath(knownHostsPath)
	if err != nil {
		return nil
	}
	pins, err := loadKnownHostPins(path, strings.ToLower(hostname))
	if err != nil {
		return nil
	}
	supported := ssh.SupportedAlgorithms().HostKeys
	var algos []string
	for _, pin := range pins {
		for _, algo := range hostKeyAlgorithmsForType(pin.keyType) {
			if slices.Contains(supported, algo) && !slices.Contains(algos, algo) {
				algos = append(algos, algo)
			}
		}
	}
	if len(algos) == 0 {
		return nil
	}
	for _, algo := range supported {
		if !slices.Contains(algos, algo) {
			algos = append(algos, algo)
		}
	}
	return algos
}

func hostKeyAlgorithmsForType(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}
