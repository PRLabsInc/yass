package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/update/mirror"
	"golang.org/x/mod/semver"
)

const (
	DefaultBaseURL  = "https://yass-2rn.pages.dev/dl"
	FallbackBaseURL = "https://yass.prlabs.si/dl"
)

var Files = []string{"yass", "yassd-linux-amd64", "yassd-linux-arm64"}

const maxFileSize = 256 << 20

func BaseURLs() []string {
	if v := strings.TrimSpace(os.Getenv("YASS_DOWNLOAD_URL")); v != "" {
		return []string{strings.TrimRight(v, "/")}
	}
	return []string{DefaultBaseURL, FallbackBaseURL}
}

func BaseURL() string {
	return BaseURLs()[0]
}

type Client struct {
	BaseURL  string
	BaseURLs []string
	HTTP     *http.Client
	stall    time.Duration
}

func New() *Client {
	return &Client{BaseURLs: BaseURLs(), HTTP: mirror.NewClient()}
}

func (c *Client) bases() []string {
	if len(c.BaseURLs) > 0 {
		return c.BaseURLs
	}
	return []string{c.BaseURL}
}

func (c *Client) fetch(ctx context.Context, name string, use func(io.Reader) error) error {
	var failed []string
	for _, base := range c.bases() {
		err := mirror.Get(ctx, c.HTTP, base, name, c.stall, use)
		if err == nil {
			return nil
		}
		var sent *url.Error
		if errors.As(err, &sent) {
			err = sent.Err
		}
		failed = append(failed, fmt.Sprintf("%s: %v", strings.TrimRight(base, "/"), err))
		if ctx.Err() != nil {
			break
		}
	}
	return fmt.Errorf("download %s: %s", name, strings.Join(failed, "; "))
}

func (c *Client) Latest(ctx context.Context) (string, error) {
	var b []byte
	err := c.fetch(ctx, "latest.txt", func(body io.Reader) error {
		var err error
		b, err = io.ReadAll(io.LimitReader(body, 256))
		return err
	})
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !semver.IsValid(v) {
		return "", fmt.Errorf("the published latest version %q is not a valid version", v)
	}
	return v, nil
}

func IsRelease(v string) bool {
	return semver.IsValid(v) && semver.Prerelease(v) == "" && semver.Build(v) == ""
}

func Newer(latest, current string) bool {
	if !semver.IsValid(latest) {
		return false
	}
	if !semver.IsValid(current) {
		return true
	}
	return semver.Compare(latest, current) > 0
}

func Same(a, b string) bool {
	if semver.IsValid(a) && semver.IsValid(b) {
		return semver.Compare(a, b) == 0
	}
	return a == b
}

func Tarball(goos, goarch string) string {
	return fmt.Sprintf("yass_%s_%s.tar.gz", goos, goarch)
}

func (c *Client) expectedSum(ctx context.Context, tarball string) (string, error) {
	var list []byte
	err := c.fetch(ctx, "checksums.txt", func(body io.Reader) error {
		var err error
		list, err = io.ReadAll(io.LimitReader(body, 1<<20))
		return err
	})
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(bytes.NewReader(list))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == tarball {
			return strings.ToLower(fields[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no checksum published for %s", tarball)
}

func (c *Client) Download(ctx context.Context, goos, goarch, destDir string) error {
	tarball := Tarball(goos, goarch)
	want, err := c.expectedSum(ctx, tarball)
	if err != nil {
		return err
	}
	archive, err := os.CreateTemp(destDir, "download-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	h := sha256.New()
	err = c.fetch(ctx, tarball, func(body io.Reader) error {
		h.Reset()
		if _, err := archive.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := archive.Truncate(0); err != nil {
			return err
		}
		_, err := io.Copy(io.MultiWriter(archive, h), io.LimitReader(body, maxFileSize))
		return err
	})
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum mismatch for %s: the download does not match the published checksum", tarball)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return extract(archive, destDir)
}

func extract(r io.Reader, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer gz.Close()
	wanted := map[string]bool{}
	for _, f := range Files {
		wanted[f] = true
	}
	found := map[string]bool{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		name := filepath.Base(filepath.Clean(hdr.Name))
		if hdr.Typeflag != tar.TypeReg || !wanted[name] {
			continue
		}
		out, err := os.OpenFile(filepath.Join(destDir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, maxFileSize)); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		found[name] = true
	}
	for _, f := range Files {
		if !found[f] {
			return fmt.Errorf("the release archive is missing %s", f)
		}
	}
	return nil
}

func InstallDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe), nil
}

func Install(srcDir, targetDir string) (usedSudo bool, err error) {
	if err := installDirect(srcDir, targetDir); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrPermission) {
		return false, err
	}
	for _, f := range Files {
		cmd := exec.Command("sudo", "install", "-m", "0755", filepath.Join(srcDir, f), filepath.Join(targetDir, f))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return true, fmt.Errorf("install %s into %s with sudo: %w", f, targetDir, err)
		}
	}
	return true, nil
}

func installDirect(srcDir, targetDir string) error {
	staged := make([]string, 0, len(Files))
	cleanup := func() {
		for _, p := range staged {
			os.Remove(p)
		}
	}
	for _, f := range Files {
		data, err := os.ReadFile(filepath.Join(srcDir, f))
		if err != nil {
			cleanup()
			return err
		}
		tmp := filepath.Join(targetDir, "."+f+".new")
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			cleanup()
			return err
		}
		if err := os.Chmod(tmp, 0o755); err != nil {
			cleanup()
			return err
		}
		staged = append(staged, tmp)
	}
	for i, f := range Files {
		if err := os.Rename(staged[i], filepath.Join(targetDir, f)); err != nil {
			cleanup()
			return err
		}
	}
	return nil
}
