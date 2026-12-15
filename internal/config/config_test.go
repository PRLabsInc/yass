package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/PRLabsInc/yass/internal/config"
)

func TestConfigSaveLoadActive(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	cfg := &config.Config{
		ActiveServer: "prod",
		Servers: map[string]config.ServerConfig{
			"prod": {Name: "prod", Host: "1.2.3.4", Port: 22, User: "ubuntu", Provider: "aws", InstanceID: "i-123"},
		},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	p := filepath.Join(tmpHome, ".config", "yass", "config.json")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("expected config file at %s: %v", p, err)
	}

	loaded, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	srv, err := loaded.Active()
	if err != nil || srv.InstanceID != "i-123" || srv.Host != "1.2.3.4" {
		t.Fatalf("unexpected active server: %+v (err=%v)", srv, err)
	}
}
