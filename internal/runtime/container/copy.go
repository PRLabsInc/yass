package container

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strings"

	"github.com/PRLabsInc/yass/internal/runtime"
)

func cleanSandboxPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\n\x00") {
		return "", errors.New("the sandbox path must be absolute")
	}
	return path.Clean(p), nil
}

func (b *Backend) execOutput(ctx context.Context, id string, argv ...string) (string, error) {
	args := append([]string{"exec", containerName(id)}, argv...)
	cmd := exec.CommandContext(ctx, b.cli, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (b *Backend) pathOwner(ctx context.Context, id string, dir string) (string, error) {
	for p := dir; ; p = path.Dir(p) {
		owner, err := b.execOutput(ctx, id, "stat", "-c", "%u:%g", "--", p)
		if err == nil && owner != "" {
			return owner, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if p == "/" {
			return "", fmt.Errorf("could not read the owner of %s: %w", dir, err)
		}
	}
}

func (b *Backend) CopyIn(ctx context.Context, id string, dir string, archive io.Reader) error {
	dir, err := cleanSandboxPath(dir)
	if err != nil {
		return err
	}
	owner, err := b.pathOwner(ctx, id, dir)
	if err != nil {
		return err
	}
	mk := exec.CommandContext(ctx, b.cli, "exec", "-u", owner, containerName(id), "mkdir", "-p", "--", dir)
	if out, err := mk.CombinedOutput(); err != nil {
		return fmt.Errorf("create %s: %w: %s", dir, err, strings.TrimSpace(string(out)))
	}
	cmd := exec.CommandContext(ctx, b.cli, "exec", "-i", "-u", owner, containerName(id), "tar", "-xz", "--no-same-owner", "-C", dir, "-f", "-")
	cmd.Stdin = archive
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("unpack into %s: %w: %s", dir, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

func (b *Backend) CopyOut(ctx context.Context, id string, p string, archive io.Writer) error {
	p, err := cleanSandboxPath(p)
	if err != nil {
		return err
	}
	kind, err := b.execOutput(ctx, id, "stat", "-c", "%F", "--", p)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %s", runtime.ErrPathNotFound, p)
	}
	dir, name := p, "."
	if kind != "directory" {
		dir, name = path.Dir(p), path.Base(p)
	}
	cmd := exec.CommandContext(ctx, b.cli, "exec", containerName(id), "tar", "-cz", "-C", dir, "-f", "-", "--", name)
	cmd.Stdout = archive
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pack %s: %w: %s", p, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}
