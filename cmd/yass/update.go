package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	goruntime "runtime"
	"time"

	"github.com/PRLabsInc/yass/internal/bootstrap"
	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/tunnel"
	"github.com/PRLabsInc/yass/internal/update"
	"github.com/PRLabsInc/yass/internal/version"
)

func cmdVersion(ctx context.Context) {
	fmt.Printf("yass %s\n", version.Version)
	if !update.IsRelease(version.Version) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	latest, err := update.New().Latest(cctx)
	if err == nil && update.Newer(latest, version.Version) {
		fmt.Printf("yass %s is out. Run `yass update` to get it.\n", latest)
	}
}

func versionMismatch(cli, server string) string {
	if server == "" || update.Same(cli, server) {
		return ""
	}
	if update.IsRelease(cli) && update.IsRelease(server) && update.Newer(server, cli) {
		return fmt.Sprintf("! Your server runs yassd %s but this CLI is %s. Run `yass update` to catch up.", server, cli)
	}
	return fmt.Sprintf("! Your server runs yassd %s but this CLI is %s. Run `yass update --server` to match them.", server, cli)
}

func cmdUpdate(ctx context.Context, args []string) error {
	serverName := ""
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	var (
		server = fs.Bool("server", false, "update yassd on your server to match this CLI")
		check  = fs.Bool("check", false, "only say whether a newer release is out")
		force  = fs.Bool("force", false, "reinstall even if already up to date, or replace a development build")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		serverName = fs.Arg(0)
		if !*server {
			return fmt.Errorf("unexpected argument %q (to update a server, run `yass update --server %s`)", serverName, serverName)
		}
	}
	if *server {
		return updateServer(ctx, serverName)
	}
	return updateCLI(ctx, *check, *force)
}

func updateCLI(ctx context.Context, check, force bool) error {
	client := update.New()
	latest, err := client.Latest(ctx)
	if err != nil {
		return fmt.Errorf("could not check for a new release: %w", err)
	}
	current := version.Version
	if !update.IsRelease(current) && !force && !check {
		return fmt.Errorf("this is a development build (%s); run `yass update --force` to replace it with release %s", current, latest)
	}
	newer := update.Newer(latest, current)
	if check {
		if newer {
			fmt.Printf("yass %s is out (you have %s). Run `yass update` to get it.\n", latest, current)
		} else {
			fmt.Printf("yass %s is up to date.\n", current)
		}
		return nil
	}
	if !newer && !force {
		fmt.Printf("✓ yass %s is up to date.\n", current)
		return printServerHint(ctx, current)
	}

	dir, err := update.InstallDir()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "yass-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	fmt.Printf("→ Downloading yass %s for %s/%s...\n", latest, goruntime.GOOS, goruntime.GOARCH)
	if err := client.Download(ctx, goruntime.GOOS, goruntime.GOARCH, tmp); err != nil {
		return err
	}
	fmt.Println("→ Checksum verified")
	usedSudo, err := update.Install(tmp, dir)
	if err != nil {
		return err
	}
	how := ""
	if usedSudo {
		how = " with sudo"
	}
	fmt.Printf("✓ Updated yass %s → %s in %s%s\n", current, latest, dir, how)
	return printServerHint(ctx, latest)
}

func printServerHint(ctx context.Context, cli string) error {
	cfg, err := config.Load()
	if err != nil || len(cfg.Servers) == 0 {
		return nil
	}
	srv, err := cfg.Active()
	if err != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tc, err := tunnel.Connect(srv)
	if err != nil {
		fmt.Printf("Next: run `yass update --server` to update yassd on %s.\n", srv.Name)
		return nil
	}
	defer tc.Close()
	h, err := tc.Health(cctx)
	if err != nil {
		fmt.Printf("Next: run `yass update --server` to update yassd on %s.\n", srv.Name)
		return nil
	}
	if update.Same(cli, h.Version) {
		fmt.Printf("✓ Server %s already runs yassd %s.\n", srv.Name, h.Version)
		return nil
	}
	fmt.Printf("Next: server %s runs yassd %s. Run `yass update --server` to update it to %s (sandboxes keep running).\n", srv.Name, h.Version, cli)
	return nil
}

func updateServer(ctx context.Context, name string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var srv config.ServerConfig
	if name != "" {
		s, ok := cfg.Servers[name]
		if !ok {
			return fmt.Errorf("no server named %q (see `yass server ls`)", name)
		}
		srv = s
	} else {
		srv, err = cfg.Active()
		if err != nil {
			return err
		}
	}
	dir, err := update.InstallDir()
	if err != nil {
		return err
	}

	before := ""
	if tc, err := tunnel.Connect(srv); err == nil {
		if h, herr := tc.Health(ctx); herr == nil {
			before = h.Version
		}
		tc.Close()
	}
	if before != "" && update.Same(before, version.Version) {
		fmt.Printf("✓ Server %s already runs yassd %s.\n", srv.Name, before)
		return nil
	}

	var got string
	if srv.Provider == "local" {
		if _, err := bootstrap.InitLocal(ctx, bootstrap.Options{Name: srv.Name, BinaryDir: dir}); err != nil {
			return err
		}
		tc, err := tunnel.Connect(srv)
		if err != nil {
			return err
		}
		defer tc.Close()
		h, err := tc.Health(ctx)
		if err != nil {
			return err
		}
		got = h.Version
	} else {
		got, err = bootstrap.UpdateRemote(ctx, srv, dir)
		if err != nil {
			return err
		}
	}
	if !update.Same(got, version.Version) {
		return fmt.Errorf("server %s reports yassd %s after the update, expected %s", srv.Name, got, version.Version)
	}
	if before == "" {
		fmt.Printf("✓ Server %s now runs yassd %s\n", srv.Name, got)
		return nil
	}
	fmt.Printf("✓ Server %s updated: yassd %s → %s\n", srv.Name, before, got)
	return nil
}
