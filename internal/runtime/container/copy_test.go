package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/runtime"
)

const fakeCLI = `#!/bin/sh
shift
while :; do
  case "$1" in
    -i) shift ;;
    -u) echo "$2" >> "$FAKE_CLI_LOG"; shift 2 ;;
    *) break ;;
  esac
done
shift
if [ "$1" = stat ]; then
  [ -e "$5" ] || { echo "stat: cannot stat" >&2; exit 1; }
  if [ "$3" = "%F" ]; then
    if [ -d "$5" ]; then echo directory; else echo "regular file"; fi
  else
    echo "1001:1001"
  fi
  exit 0
fi
exec "$@"
`

func fakeBackend(t *testing.T) (*Backend, string) {
	t.Helper()
	dir := t.TempDir()
	cli := filepath.Join(dir, "cli")
	if err := os.WriteFile(cli, []byte(fakeCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "users.log")
	t.Setenv("FAKE_CLI_LOG", log)
	t.Setenv("COPYFILE_DISABLE", "1")
	return &Backend{cli: cli}, log
}

func archiveOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func namesIn(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		body, _ := io.ReadAll(tr)
		out[strings.TrimPrefix(strings.TrimSuffix(h.Name, "/"), "./")] = string(body)
	}
}

func TestCopyInUnpacksAsTheOwnerOfTheNearestExistingFolder(t *testing.T) {
	b, log := fakeBackend(t)
	root := t.TempDir()
	dest := filepath.Join(root, "workspace", "app")
	if err := b.CopyIn(context.Background(), "yx_1", dest, bytes.NewReader(archiveOf(t, map[string]string{"a.txt": "alpha", "src/main.go": "package main"}))); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.txt": "alpha", "src/main.go": "package main"} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q %v", name, got, err)
		}
	}
	users, _ := os.ReadFile(log)
	if strings.TrimSpace(string(users)) != "1001:1001\n1001:1001" {
		t.Fatalf("ran as %q", users)
	}
}

func TestCopyInReportsABrokenArchive(t *testing.T) {
	b, _ := fakeBackend(t)
	err := b.CopyIn(context.Background(), "yx_1", t.TempDir(), strings.NewReader("this is not an archive"))
	if err == nil || !strings.Contains(err.Error(), "unpack into") {
		t.Fatalf("err = %v", err)
	}
}

func TestCopyOutPacksAFolderOrASingleFile(t *testing.T) {
	b, _ := fakeBackend(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "out", "report.txt"), []byte("done"), 0o644); err != nil {
		t.Fatal(err)
	}
	var dir bytes.Buffer
	if err := b.CopyOut(context.Background(), "yx_1", root+"/", &dir); err != nil {
		t.Fatal(err)
	}
	if got := namesIn(t, dir.Bytes()); got["out/report.txt"] != "done" {
		t.Fatalf("folder archive = %v", got)
	}
	var file bytes.Buffer
	if err := b.CopyOut(context.Background(), "yx_1", filepath.Join(root, "out", "report.txt"), &file); err != nil {
		t.Fatal(err)
	}
	if got := namesIn(t, file.Bytes()); len(got) != 1 || got["report.txt"] != "done" {
		t.Fatalf("file archive = %v", got)
	}
}

func TestCopyOutSaysWhenThePathIsMissing(t *testing.T) {
	b, _ := fakeBackend(t)
	var out bytes.Buffer
	err := b.CopyOut(context.Background(), "yx_1", filepath.Join(t.TempDir(), "nope"), &out)
	if !errors.Is(err, runtime.ErrPathNotFound) || out.Len() != 0 {
		t.Fatalf("err = %v, wrote %d bytes", err, out.Len())
	}
}

func TestCopyRejectsPathsThatAreNotAbsolute(t *testing.T) {
	b, _ := fakeBackend(t)
	for _, p := range []string{"", "relative", "/has\nnewline"} {
		if err := b.CopyIn(context.Background(), "yx_1", p, strings.NewReader("")); err == nil {
			t.Fatalf("copy in to %q was accepted", p)
		}
		if err := b.CopyOut(context.Background(), "yx_1", p, io.Discard); err == nil {
			t.Fatalf("copy out of %q was accepted", p)
		}
	}
}
