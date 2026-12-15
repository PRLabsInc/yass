package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/tunnel"
)

const (
	limaProvider      = "lima"
	limaRunning       = "Running"
	limaLegacyKeyPath = "/.lima/_config/user"
)

type limaInstance struct {
	Name   string
	Status string
	Port   int
}

var (
	connectServer           = tunnel.Connect
	limaAvailable           = limactlOnPath
	limaList                = limactlList
	limaStart               = limactlStart
	limaWaitReady           = waitServerReady
	limaNotice    io.Writer = os.Stderr
)

func limactlOnPath() bool {
	_, err := exec.LookPath("limactl")
	return err == nil
}

func limactlList() ([]limaInstance, error) {
	out, err := exec.Command("limactl", "list", "--format", "{{.Name}} {{.Status}} {{.SSHLocalPort}}").Output()
	if err != nil {
		return nil, err
	}
	return parseLimaList(string(out)), nil
}

func parseLimaList(out string) []limaInstance {
	var insts []limaInstance
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		port, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		insts = append(insts, limaInstance{Name: f[0], Status: f[1], Port: port})
	}
	return insts
}

func limactlStart(vm string) error {
	out, err := exec.Command("limactl", "start", "--tty=false", vm).CombinedOutput()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(bytes.ToValidUTF8(out, nil))), "\n")
		return fmt.Errorf("%w: %s", err, lines[len(lines)-1])
	}
	return nil
}

func waitServerReady(tc *tunnel.Client) {
	for range 20 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := tc.Health(ctx)
		cancel()
		if err == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func limaInstanceName(srv config.ServerConfig) string {
	if srv.InstanceID != "" {
		return srv.InstanceID
	}
	return srv.Name
}

func isLegacyLima(srv config.ServerConfig) bool {
	if srv.Provider != "" {
		return false
	}
	if srv.Host != "127.0.0.1" && srv.Host != "localhost" {
		return false
	}
	return strings.HasSuffix(srv.Identity, limaLegacyKeyPath)
}

func findLimaInstance(srv config.ServerConfig, insts []limaInstance) (limaInstance, bool) {
	if srv.Provider == limaProvider {
		name := limaInstanceName(srv)
		for _, inst := range insts {
			if inst.Name == name {
				return inst, true
			}
		}
		return limaInstance{}, false
	}
	var found []limaInstance
	for _, inst := range insts {
		if srv.Port != 0 && inst.Port == srv.Port {
			found = append(found, inst)
		}
	}
	if len(found) != 1 {
		return limaInstance{}, false
	}
	return found[0], true
}

func saveLimaServer(key string, srv config.ServerConfig) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if _, ok := cfg.Servers[key]; !ok {
		return fmt.Errorf("server %q not found", key)
	}
	cfg.Servers[key] = srv
	return config.Save(cfg)
}

func recoverLima(key string, srv config.ServerConfig, dialErr error) (*tunnel.Client, config.ServerConfig, error) {
	if srv.Provider != limaProvider && !isLegacyLima(srv) {
		return nil, srv, dialErr
	}
	if !limaAvailable() {
		return nil, srv, fmt.Errorf("%w (limactl was not found, so yass could not start the local VM)", dialErr)
	}
	insts, err := limaList()
	if err != nil {
		return nil, srv, fmt.Errorf("%w (limactl list failed: %v)", dialErr, err)
	}
	inst, ok := findLimaInstance(srv, insts)
	if !ok {
		if srv.Provider == limaProvider {
			return nil, srv, fmt.Errorf("%w (Lima has no VM named %q)", dialErr, limaInstanceName(srv))
		}
		return nil, srv, dialErr
	}

	started := false
	if inst.Status != limaRunning {
		fmt.Fprintf(limaNotice, "Starting the local VM %s…\n", inst.Name)
		if err := limaStart(inst.Name); err != nil {
			return nil, srv, fmt.Errorf("%w (could not start the local VM %q: %v)", dialErr, inst.Name, err)
		}
		started = true
		if insts, err = limaList(); err == nil {
			for _, now := range insts {
				if now.Name == inst.Name {
					inst = now
				}
			}
		}
	}

	next := srv
	next.Provider = limaProvider
	next.InstanceID = inst.Name
	if inst.Port > 0 {
		next.Port = inst.Port
	}
	if next != srv {
		_ = saveLimaServer(key, next)
	}
	if !started && next.Port == srv.Port {
		return nil, next, dialErr
	}

	tc, err := connectServer(next)
	if err != nil {
		return nil, next, err
	}
	if started {
		limaWaitReady(tc)
	}
	return tc, next, nil
}
