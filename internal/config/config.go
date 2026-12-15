package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ServerConfig stores connection details for a remote yassd host.
type ServerConfig struct {
	Name       string `json:"name"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	Identity   string `json:"identity,omitempty"`
	DaemonPort int    `json:"daemon_port"`
	Token      string `json:"token"`

	// Optional cloud lifecycle metadata for `yass server down` and `--ephemeral`.
	Provider   string `json:"provider,omitempty"`    // "aws", "lima", "ssh"
	Region     string `json:"region,omitempty"`      // e.g. "ap-south-1"
	InstanceID string `json:"instance_id,omitempty"` // e.g. "i-0123456789abcdef0"
	AWSProfile string `json:"aws_profile,omitempty"`
}

// Config is persisted at ~/.config/yass/config.json.
type Config struct {
	ActiveServer string                  `json:"active_server"`
	Servers      map[string]ServerConfig `json:"servers"`
}

func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "yass", "config.json"), nil
}

func Load() (*Config, error) {
	p, err := DefaultPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{Servers: make(map[string]ServerConfig)}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if cfg.Servers == nil {
		cfg.Servers = make(map[string]ServerConfig)
	}
	return &cfg, nil
}

func Save(cfg *Config) error {
	p, err := DefaultPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

func (c *Config) Active() (ServerConfig, error) {
	if c.ActiveServer == "" {
		return ServerConfig{}, errors.New("no server configured — run `yass init` first")
	}
	srv, ok := c.Servers[c.ActiveServer]
	if !ok {
		return ServerConfig{}, fmt.Errorf("active server %q not found in config", c.ActiveServer)
	}
	return srv, nil
}
