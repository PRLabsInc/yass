package update

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/update/mirror"
)

type countingServer struct {
	*httptest.Server
	hits atomic.Int64
}

func countHits(t *testing.T, next http.Handler) *countingServer {
	t.Helper()
	c := &countingServer{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(c.Close)
	return c
}

func goodRelease(latest string, tarball []byte, sum string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/latest.txt", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, latest) })
	mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s  %s\n", sum, Tarball("linux", "amd64"))
	})
	mux.HandleFunc("/"+Tarball("linux", "amd64"), func(w http.ResponseWriter, r *http.Request) { w.Write(tarball) })
	return mux
}

func broken() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
}

func assertInstalled(t *testing.T, dir string) {
	t.Helper()
	for _, f := range Files {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s was not extracted: %v", f, err)
		}
	}
}

func TestSecondAddressIsUsedWhenTheFirstAnswers500(t *testing.T) {
	tb := fullRelease(t)
	first := countHits(t, broken())
	second := countHits(t, goodRelease("v0.2.0", tb, sumOf(tb)))
	c := &Client{BaseURLs: []string{first.URL, second.URL}}
	got, err := c.Latest(context.Background())
	if err != nil || got != "v0.2.0" {
		t.Fatalf("Latest = %q, %v", got, err)
	}
	dir := t.TempDir()
	if err := c.Download(context.Background(), "linux", "amd64", dir); err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, dir)
	if first.hits.Load() != 3 || second.hits.Load() != 3 {
		t.Fatalf("hits = %d first, %d second, want 3 and 3", first.hits.Load(), second.hits.Load())
	}
}

func TestSecondAddressIsUsedWhenTheFirstStallsMidBody(t *testing.T) {
	tb := fullRelease(t)
	sum := sumOf(tb)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.Handle("/", goodRelease("v0.2.0", tb, sum))
	mux.HandleFunc("/"+Tarball("linux", "amd64"), func(w http.ResponseWriter, r *http.Request) {
		w.Write(tb[:len(tb)/2])
		w.(http.Flusher).Flush()
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	first := countHits(t, mux)
	t.Cleanup(func() { close(release) })
	var archives atomic.Int64
	second := countHits(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+Tarball("linux", "amd64") {
			archives.Add(1)
		}
		goodRelease("v0.2.0", tb, sum).ServeHTTP(w, r)
	}))
	c := &Client{BaseURLs: []string{first.URL, second.URL}, stall: 150 * time.Millisecond}
	dir := t.TempDir()
	if err := c.Download(context.Background(), "linux", "amd64", dir); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	default:
		t.Fatal("the first address never served the stalling download")
	}
	assertInstalled(t, dir)
	if archives.Load() != 1 {
		t.Fatalf("second address served the archive %d times, want 1", archives.Load())
	}
}

func TestStallOnEveryAddressFails(t *testing.T) {
	release := make(chan struct{})
	stuck := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("v0."))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	first := countHits(t, stuck)
	second := countHits(t, stuck)
	t.Cleanup(func() { close(release) })
	c := &Client{BaseURLs: []string{first.URL, second.URL}, stall: 150 * time.Millisecond}
	_, err := c.Latest(context.Background())
	if err == nil || strings.Count(err.Error(), mirror.ErrStalled.Error()) != 2 {
		t.Fatalf("Latest error = %v, want a stall named for both addresses", err)
	}
}

func TestCancelledCallerDoesNotTryTheNextAddress(t *testing.T) {
	second := countHits(t, goodRelease("v0.2.0", nil, ""))
	ctx, cancel := context.WithCancel(context.Background())
	first := countHits(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	c := &Client{BaseURLs: []string{first.URL, second.URL}}
	if _, err := c.Latest(ctx); err == nil {
		t.Fatal("expected an error after the caller cancelled")
	}
	if second.hits.Load() != 0 {
		t.Fatalf("second address got %d requests after a cancel", second.hits.Load())
	}
}

func TestDownloadURLOverrideIsTheOnlyAddress(t *testing.T) {
	only := countHits(t, broken())
	t.Setenv("YASS_DOWNLOAD_URL", only.URL+"/")
	c := New()
	if len(c.BaseURLs) != 1 || c.BaseURLs[0] != only.URL {
		t.Fatalf("addresses = %v, want only %s", c.BaseURLs, only.URL)
	}
	_, err := c.Latest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("Latest error = %v", err)
	}
	if strings.Contains(err.Error(), "pages.dev") || strings.Contains(err.Error(), "prlabs.si") {
		t.Fatalf("the override fell back to a built-in address: %v", err)
	}
	if only.hits.Load() != 1 {
		t.Fatalf("override address got %d requests, want 1", only.hits.Load())
	}
}

func TestDefaultAddressesAreOrdered(t *testing.T) {
	t.Setenv("YASS_DOWNLOAD_URL", "")
	got := BaseURLs()
	if len(got) != 2 || got[0] != "https://yass-2rn.pages.dev/dl" || got[1] != "https://yass.prlabs.si/dl" {
		t.Fatalf("addresses = %v", got)
	}
	if c := New(); len(c.BaseURLs) != 2 || c.HTTP.Timeout != 0 {
		t.Fatalf("client = %v, timeout %v", c.BaseURLs, c.HTTP.Timeout)
	}
}

func TestChecksumMismatchFailsWithoutTryingAnotherAddress(t *testing.T) {
	good := fullRelease(t)
	bad := append([]byte{}, good...)
	bad[len(bad)-1] ^= 0xff
	first := countHits(t, goodRelease("v0.2.0", bad, sumOf(good)))
	second := countHits(t, goodRelease("v0.2.0", good, sumOf(good)))
	c := &Client{BaseURLs: []string{first.URL, second.URL}}
	dir := t.TempDir()
	err := c.Download(context.Background(), "linux", "amd64", dir)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Download error = %v, want a checksum mismatch", err)
	}
	if second.hits.Load() != 0 {
		t.Fatalf("second address got %d requests after a checksum mismatch", second.hits.Load())
	}
	for _, f := range Files {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was extracted from a download that failed its checksum", f)
		}
	}
}

func TestChecksumMismatchAfterFallbackStillFails(t *testing.T) {
	good := fullRelease(t)
	first := countHits(t, broken())
	second := countHits(t, goodRelease("v0.2.0", good, strings.Repeat("0", 64)))
	c := &Client{BaseURLs: []string{first.URL, second.URL}}
	err := c.Download(context.Background(), "linux", "amd64", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Download error = %v, want a checksum mismatch", err)
	}
}

func TestTenIsNewerThanNine(t *testing.T) {
	if !Newer("v0.1.10", "v0.1.9") {
		t.Fatal("v0.1.10 must be newer than v0.1.9")
	}
	if Newer("v0.1.9", "v0.1.10") {
		t.Fatal("v0.1.9 must not be newer than v0.1.10")
	}
	if Same("v0.1.10", "v0.1.9") {
		t.Fatal("v0.1.10 and v0.1.9 are different versions")
	}
}
