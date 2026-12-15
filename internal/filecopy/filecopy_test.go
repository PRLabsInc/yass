package filecopy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
)

type fakeTransfer struct {
	sandbox string
	dir     string
	in      []byte
	out     []byte
	inErr   error
	outErr  error
}

func (f *fakeTransfer) CopyIn(ctx context.Context, id, dir string, r io.Reader) (*protocol.CopyResult, error) {
	f.sandbox, f.dir = id, dir
	if f.inErr != nil {
		return nil, f.inErr
	}
	b, err := io.ReadAll(r)
	f.in = b
	return &protocol.CopyResult{Path: dir, Bytes: int64(len(b))}, err
}

func (f *fakeTransfer) CopyOut(ctx context.Context, id, p string) (io.ReadCloser, error) {
	f.sandbox, f.dir = id, p
	if f.outErr != nil {
		return nil, f.outErr
	}
	return io.NopCloser(bytes.NewReader(f.out)), nil
}

type entry struct {
	name string
	kind byte
	body string
	link string
	mode int64
}

func readArchive(t *testing.T, b []byte) []entry {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	tr := tar.NewReader(zr)
	var out []entry
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		body, _ := io.ReadAll(tr)
		out = append(out, entry{name: h.Name, kind: h.Typeflag, body: string(body), link: h.Linkname, mode: h.Mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func makeArchive(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.kind, Mode: e.mode, Linkname: e.link, Size: int64(len(e.body))}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func write(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCopyInPacksAFolderToExactlyTheTargetPath(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), "alpha", 0o644)
	write(t, filepath.Join(src, "bin", "run.sh"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(src, "odd name ü'.txt"), "odd", 0o600)
	write(t, filepath.Join(src, ".env"), "SECRET=1", 0o600)
	write(t, filepath.Join(src, "node_modules", "x", "index.js"), "x", 0o644)
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTransfer{}
	sum, err := Copy(context.Background(), ft, src, "box:/workspace/app/", Options{Excludes: []string{".env", "node_modules/"}})
	if err != nil {
		t.Fatal(err)
	}
	if ft.sandbox != "box" || ft.dir != "/workspace/app" {
		t.Fatalf("sent to %q %q", ft.sandbox, ft.dir)
	}
	if sum.Files != 4 || sum.Target != "box:/workspace/app" {
		t.Fatalf("summary = %+v", sum)
	}
	got := readArchive(t, ft.in)
	var names []string
	for _, e := range got {
		names = append(names, e.name)
	}
	want := []string{"a.txt", "bin/", "bin/run.sh", "link", "odd name ü'.txt"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("names = %q", names)
	}
	for _, e := range got {
		switch e.name {
		case "bin/run.sh":
			if e.mode != 0o755 {
				t.Fatalf("run.sh mode = %o", e.mode)
			}
		case "link":
			if e.kind != tar.TypeSymlink || e.link != "a.txt" {
				t.Fatalf("link = %+v", e)
			}
		case "a.txt":
			if e.body != "alpha" {
				t.Fatalf("a.txt = %q", e.body)
			}
		}
	}
}

func TestCopyInNamesASingleFileFromTheTarget(t *testing.T) {
	src := filepath.Join(t.TempDir(), "notes.md")
	write(t, src, "hello", 0o644)
	for _, tc := range []struct{ dst, dir, name string }{
		{"box:/workspace/renamed.md", "/workspace", "renamed.md"},
		{"box:/workspace/docs/", "/workspace/docs", "notes.md"},
	} {
		ft := &fakeTransfer{}
		sum, err := Copy(context.Background(), ft, src, tc.dst, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := readArchive(t, ft.in)
		if ft.dir != tc.dir || len(got) != 1 || got[0].name != tc.name || got[0].body != "hello" {
			t.Fatalf("%s: dir %q entries %+v", tc.dst, ft.dir, got)
		}
		if sum.Files != 1 || sum.Target != "box:"+tc.dir+"/"+tc.name {
			t.Fatalf("%s: summary %+v", tc.dst, sum)
		}
	}
}

func TestCopyInStreamsAFileLargerThanOneMebibyte(t *testing.T) {
	src := filepath.Join(t.TempDir(), "big.bin")
	payload := make([]byte, 3<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTransfer{}
	if _, err := Copy(context.Background(), ft, src, "box:/workspace/big.bin", Options{}); err != nil {
		t.Fatal(err)
	}
	got := readArchive(t, ft.in)
	if len(got) != 1 || got[0].body != string(payload) {
		t.Fatalf("large file did not survive: %d entries", len(got))
	}
}

func TestCopyInGzipsAPlainTarFromStdin(t *testing.T) {
	var plain bytes.Buffer
	tw := tar.NewWriter(&plain)
	tw.WriteHeader(&tar.Header{Name: "x.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.Close()
	ft := &fakeTransfer{}
	if _, err := Copy(context.Background(), ft, "-", "box:/workspace/repo", Options{Stdin: &plain}); err != nil {
		t.Fatal(err)
	}
	got := readArchive(t, ft.in)
	if ft.dir != "/workspace/repo" || len(got) != 1 || got[0].name != "x.txt" {
		t.Fatalf("dir %q entries %+v", ft.dir, got)
	}
}

func TestCopyInReportsTheServerError(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), strings.Repeat("a", 1<<20), 0o644)
	ft := &fakeTransfer{inErr: errors.New("sandbox box is stopped (must be running)")}
	_, err := Copy(context.Background(), ft, src, "box:/workspace", Options{})
	if err == nil || !strings.Contains(err.Error(), "must be running") {
		t.Fatalf("err = %v", err)
	}
}

func TestCopyOutUnpacksAFolder(t *testing.T) {
	ft := &fakeTransfer{out: makeArchive(t, []entry{
		{name: "./", kind: tar.TypeDir, mode: 0o755},
		{name: "./out/", kind: tar.TypeDir, mode: 0o755},
		{name: "./out/report.txt", kind: tar.TypeReg, body: "done", mode: 0o640},
		{name: "./run.sh", kind: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o4755},
		{name: "./latest", kind: tar.TypeSymlink, link: "out/report.txt"},
		{name: "./pipe", kind: tar.TypeFifo},
	})}
	dst := filepath.Join(t.TempDir(), "results")
	sum, err := Copy(context.Background(), ft, "box:/workspace/", dst, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ft.dir != "/workspace" || sum.Files != 3 || sum.Skipped != 1 {
		t.Fatalf("path %q summary %+v", ft.dir, sum)
	}
	b, err := os.ReadFile(filepath.Join(dst, "out", "report.txt"))
	if err != nil || string(b) != "done" {
		t.Fatalf("report = %q %v", b, err)
	}
	info, err := os.Stat(filepath.Join(dst, "run.sh"))
	if err != nil || info.Mode() != 0o755 {
		t.Fatalf("run.sh mode = %v %v", info.Mode(), err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "latest")); err != nil || target != "out/report.txt" {
		t.Fatalf("link = %q %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "pipe")); !os.IsNotExist(err) {
		t.Fatalf("a fifo was created: %v", err)
	}
}

func TestCopyOutWritesASingleFile(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ dst, want string }{
		{filepath.Join(dir, "renamed.log"), filepath.Join(dir, "renamed.log")},
		{dir + string(filepath.Separator), filepath.Join(dir, "build.log")},
	} {
		ft := &fakeTransfer{out: makeArchive(t, []entry{{name: "build.log", kind: tar.TypeReg, body: "ok"}})}
		sum, err := Copy(context.Background(), ft, "box:/workspace/build.log", tc.dst, Options{})
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(tc.want)
		if err != nil || string(b) != "ok" || sum.Target != tc.want || sum.Files != 1 {
			t.Fatalf("%s: %q %v %+v", tc.dst, b, err, sum)
		}
	}
}

func TestCopyOutRefusesToWriteOutsideTheTarget(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]entry{
		"dot dot":   {{name: "./", kind: tar.TypeDir}, {name: "../escaped.txt", kind: tar.TypeReg, body: "x"}},
		"absolute":  {{name: "./", kind: tar.TypeDir}, {name: filepath.Join(outside, "abs.txt"), kind: tar.TypeReg, body: "x"}},
		"hard link": {{name: "./", kind: tar.TypeDir}, {name: "./h", kind: tar.TypeLink, link: "../../etc/hosts"}},
	}
	for name, entries := range cases {
		dst := filepath.Join(t.TempDir(), "target")
		ft := &fakeTransfer{out: makeArchive(t, entries)}
		if _, err := Copy(context.Background(), ft, "box:/workspace", dst, Options{}); err == nil {
			t.Fatalf("%s: the copy was accepted", name)
		}
		left, _ := os.ReadDir(outside)
		if len(left) != 0 {
			t.Fatalf("%s: wrote outside the target: %v", name, left)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dst), "escaped.txt")); err == nil {
			t.Fatalf("%s: wrote beside the target", name)
		}
	}
}

func TestCopyOutLeavesOutLinksThatPointOutsideTheTarget(t *testing.T) {
	ft := &fakeTransfer{out: makeArchive(t, []entry{
		{name: "./", kind: tar.TypeDir, mode: 0o755},
		{name: "./abs", kind: tar.TypeSymlink, link: "/etc"},
		{name: "./up", kind: tar.TypeSymlink, link: "../../elsewhere"},
		{name: "./sub/", kind: tar.TypeDir, mode: 0o755},
		{name: "./sub/sneaky", kind: tar.TypeSymlink, link: "../../elsewhere"},
		{name: "./sub/fine", kind: tar.TypeSymlink, link: "../kept.txt"},
		{name: "./kept.txt", kind: tar.TypeReg, body: "kept"},
	})}
	dst := filepath.Join(t.TempDir(), "target")
	sum, err := Copy(context.Background(), ft, "box:/workspace", dst, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Files != 2 || sum.Skipped != 3 {
		t.Fatalf("summary = %+v", sum)
	}
	for _, name := range []string{"abs", "up", filepath.Join("sub", "sneaky")} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was created: %v", name, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(dst, "sub", "fine")); err != nil || target != "../kept.txt" {
		t.Fatalf("inside link = %q %v", target, err)
	}
}

type closingTransfer struct{ err error }

func (c closingTransfer) CopyIn(ctx context.Context, id, dir string, r io.Reader) (*protocol.CopyResult, error) {
	buf := make([]byte, 1024)
	_, _ = r.Read(buf)
	if closer, ok := r.(io.Closer); ok {
		closer.Close()
	}
	return nil, c.err
}

func (c closingTransfer) CopyOut(ctx context.Context, id, p string) (io.ReadCloser, error) {
	return nil, c.err
}

func TestCopyInReportsTheServerErrorWhenTheUploadIsCutShort(t *testing.T) {
	src := t.TempDir()
	payload := make([]byte, 4<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "big.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Copy(context.Background(), closingTransfer{err: errors.New("yassd (404): sandbox not found")}, src, "box:/workspace", Options{})
	if err == nil || err.Error() != "yassd (404): sandbox not found" {
		t.Fatalf("err = %v", err)
	}
}

func TestCopyOutNeverWritesThroughALink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "target")
	ft := &fakeTransfer{out: makeArchive(t, []entry{
		{name: "./", kind: tar.TypeDir},
		{name: "./door", kind: tar.TypeSymlink, link: outside},
		{name: "./door/planted.txt", kind: tar.TypeReg, body: "x"},
	})}
	if _, err := Copy(context.Background(), ft, "box:/workspace", dst, Options{}); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Fatalf("wrote outside the target: %v", left)
	}
	if info, err := os.Lstat(filepath.Join(dst, "door")); err != nil || !info.IsDir() {
		t.Fatalf("door = %v %v", info, err)
	}
}

func TestCopyNeedsExactlyOneSandboxSide(t *testing.T) {
	ft := &fakeTransfer{}
	for _, pair := range [][2]string{{"a", "b"}, {"one:/x", "two:/y"}, {"C:\\file", "relative"}, {"box:relative", "./x"}} {
		if _, err := Copy(context.Background(), ft, pair[0], pair[1], Options{}); err == nil {
			t.Fatalf("%v was accepted", pair)
		}
	}
}

func TestCopyOutWritesAPlainTarToStdout(t *testing.T) {
	ft := &fakeTransfer{out: makeArchive(t, []entry{{name: "a.txt", kind: tar.TypeReg, body: "a"}})}
	var out bytes.Buffer
	if _, err := Copy(context.Background(), ft, "box:/workspace/a.txt", "-", Options{Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&out)
	h, err := tr.Next()
	if err != nil || h.Name != "a.txt" {
		t.Fatalf("stdout is not a plain tar: %v", err)
	}
}
