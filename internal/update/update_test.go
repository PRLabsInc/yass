package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func releaseServer(t *testing.T, latest string, tarball []byte, sum string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/latest.txt", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, latest) })
	mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s  %s\n", sum, Tarball("linux", "amd64"))
	})
	mux.HandleFunc("/"+Tarball("linux", "amd64"), func(w http.ResponseWriter, r *http.Request) { w.Write(tarball) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func fullRelease(t *testing.T) []byte {
	return makeTarball(t, map[string]string{"yass": "cli", "yassd-linux-amd64": "d-amd64", "yassd-linux-arm64": "d-arm64", "README": "x"})
}

func sumOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestLatest(t *testing.T) {
	srv := releaseServer(t, "v0.2.0", nil, "")
	got, err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Latest(context.Background())
	if err != nil || got != "v0.2.0" {
		t.Fatalf("Latest = %q, %v", got, err)
	}
}

func TestLatestRejectsGarbage(t *testing.T) {
	srv := releaseServer(t, "<html>oops</html>", nil, "")
	if _, err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Latest(context.Background()); err == nil {
		t.Fatal("expected an error for a non-version latest.txt")
	}
}

func TestDownloadVerifiesAndExtracts(t *testing.T) {
	tb := fullRelease(t)
	srv := releaseServer(t, "v0.2.0", tb, sumOf(tb))
	dir := t.TempDir()
	if err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Download(context.Background(), "linux", "amd64", dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"yass": "cli", "yassd-linux-amd64": "d-amd64", "yassd-linux-arm64": "d-arm64"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != want {
			t.Fatalf("%s = %q, %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "README")); !os.IsNotExist(err) {
		t.Fatal("extracted a file that is not part of the release set")
	}
}

func TestDownloadRejectsChecksumMismatch(t *testing.T) {
	tb := fullRelease(t)
	srv := releaseServer(t, "v0.2.0", tb, strings.Repeat("0", 64))
	dir := t.TempDir()
	err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Download(context.Background(), "linux", "amd64", dir)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "yass")); !os.IsNotExist(err) {
		t.Fatal("wrote files from an archive that failed verification")
	}
}

func TestDownloadRejectsIncompleteRelease(t *testing.T) {
	tb := makeTarball(t, map[string]string{"yass": "cli"})
	srv := releaseServer(t, "v0.2.0", tb, sumOf(tb))
	err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Download(context.Background(), "linux", "amd64", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected missing-file error, got %v", err)
	}
}

func TestDownloadIgnoresPathTraversal(t *testing.T) {
	tb := makeTarball(t, map[string]string{"../../yass": "cli", "yassd-linux-amd64": "a", "yassd-linux-arm64": "b"})
	srv := releaseServer(t, "v0.2.0", tb, sumOf(tb))
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).Download(context.Background(), "linux", "amd64", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "yass")); !os.IsNotExist(err) {
		t.Fatal("archive entry escaped the destination folder")
	}
	if _, err := os.Stat(filepath.Join(dir, "yass")); err != nil {
		t.Fatal(err)
	}
}

func TestInstallReplacesFiles(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	for _, f := range Files {
		os.WriteFile(filepath.Join(src, f), []byte("new-"+f), 0o644)
		os.WriteFile(filepath.Join(dst, f), []byte("old-"+f), 0o755)
	}
	usedSudo, err := Install(src, dst)
	if err != nil || usedSudo {
		t.Fatalf("Install = %v, %v", usedSudo, err)
	}
	for _, f := range Files {
		b, _ := os.ReadFile(filepath.Join(dst, f))
		if string(b) != "new-"+f {
			t.Fatalf("%s = %q", f, b)
		}
		st, _ := os.Stat(filepath.Join(dst, f))
		if st.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is not executable", f)
		}
		if _, err := os.Stat(filepath.Join(dst, "."+f+".new")); !os.IsNotExist(err) {
			t.Fatalf("left a staging file for %s", f)
		}
	}
}

func TestVersionRules(t *testing.T) {
	cases := []struct {
		latest, current string
		newer           bool
	}{
		{"v0.1.4", "v0.1.3", true},
		{"v0.1.3", "v0.1.3", false},
		{"v0.1.3", "v0.1.10", false},
		{"v0.2.0", "dev", true},
		{"garbage", "v0.1.3", false},
	}
	for _, c := range cases {
		if got := Newer(c.latest, c.current); got != c.newer {
			t.Errorf("Newer(%q, %q) = %v", c.latest, c.current, got)
		}
	}
	for v, want := range map[string]bool{"v0.1.3": true, "dev": false, "v0.1.3-5-gabc1234": false, "v0.1.3-dirty": false} {
		if IsRelease(v) != want {
			t.Errorf("IsRelease(%q) = %v", v, !want)
		}
	}
	if !Same("v0.1.3", "v0.1.3") || Same("v0.1.3", "v0.1.4") || !Same("dev", "dev") {
		t.Error("Same is wrong")
	}
}

func TestBaseURLOverride(t *testing.T) {
	t.Setenv("YASS_DOWNLOAD_URL", "http://example.test/dl/")
	if BaseURL() != "http://example.test/dl" {
		t.Fatal(BaseURL())
	}
	t.Setenv("YASS_DOWNLOAD_URL", "")
	if BaseURL() != DefaultBaseURL {
		t.Fatal(BaseURL())
	}
}
