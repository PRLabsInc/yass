//go:build darwin

package appupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type counted struct {
	*httptest.Server
	hits atomic.Int64
}

func count(t *testing.T, next http.Handler) *counted {
	t.Helper()
	c := &counted{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(c.Close)
	return c
}

func down() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
}

func copyFeed(t *testing.T, r room, name string) room {
	t.Helper()
	c := r
	c.feed = filepath.Join(r.dir, name)
	if err := os.MkdirAll(c.feed, 0o755); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(r.feed, "*"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.feed, filepath.Base(f)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func signedByAnother(t *testing.T, r room, name string) room {
	t.Helper()
	c := copyFeed(t, r, name)
	c.keyFile = filepath.Join(r.dir, name+"-key")
	if _, err := NewKey(c.keyFile); err != nil {
		t.Fatal(err)
	}
	resign(t, c, func(*Release) {})
	return c
}

func unsigned(t *testing.T, r room, name string) room {
	t.Helper()
	c := copyFeed(t, r, name)
	path := filepath.Join(c.feed, "release-"+hostArch()+".json")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s signedRelease
	if err := json.Unmarshal(text, &s); err != nil {
		t.Fatal(err)
	}
	s.Signature = ""
	whole, _ := json.Marshal(s)
	if err := os.WriteFile(path, whole, 0o644); err != nil {
		t.Fatal(err)
	}
	return c
}

func (r room) from(sources ...string) *Updater {
	return &Updater{Sources: sources, Key: r.key, Held: r.held, Build: 5, Arch: hostArch(), Bundle: r.installed}
}

func assertHeldIsTheSignedBuild(t *testing.T, r room, u *Updater) {
	t.Helper()
	st := u.Check()
	if st.Kind != "ready" || st.Release.Build != 9 {
		t.Fatalf("state = %+v", st)
	}
	data, err := os.ReadFile(filepath.Join(r.held, st.Release.Archive))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != st.Release.SHA256 {
		t.Fatal("the held archive is not the one the signature names")
	}
}

func assertNothingHeld(t *testing.T, r room, u *Updater) {
	t.Helper()
	if st := u.Check(); st.Kind != "latest" {
		t.Fatalf("state = %+v", st)
	}
	if left, _ := filepath.Glob(filepath.Join(r.held, "*")); len(left) != 0 {
		t.Fatalf("a refused update left files behind: %v", left)
	}
}

func TestSecondSourceIsUsedWhenTheFirstAnswers500(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	first := count(t, down())
	second := count(t, http.FileServer(http.Dir(r.feed)))
	u := r.from(first.URL, second.URL)
	got, err := u.Fetch(context.Background())
	if !got || err != nil {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	assertHeldIsTheSignedBuild(t, r, u)
	if first.hits.Load() != 2 || second.hits.Load() != 2 {
		t.Fatalf("hits = %d first, %d second, want 2 and 2", first.hits.Load(), second.hits.Load())
	}
}

func TestSecondSourceIsUsedWhenTheFirstStallsMidArchive(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	files := http.FileServer(http.Dir(r.feed))
	first := count(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, ".zip") {
			files.ServeHTTP(w, req)
			return
		}
		data, _ := os.ReadFile(filepath.Join(r.feed, filepath.Base(req.URL.Path)))
		w.Write(data[:len(data)/2])
		w.(http.Flusher).Flush()
		started <- struct{}{}
		select {
		case <-release:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release) })
	var archives atomic.Int64
	second := count(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, ".zip") {
			archives.Add(1)
		}
		files.ServeHTTP(w, req)
	}))
	u := r.from(first.URL, second.URL)
	u.stall = 150 * time.Millisecond
	got, err := u.Fetch(context.Background())
	if !got || err != nil {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	select {
	case <-started:
	default:
		t.Fatal("the first source never served the stalling archive")
	}
	if archives.Load() != 1 {
		t.Fatalf("second source served the archive %d times, want 1", archives.Load())
	}
	assertHeldIsTheSignedBuild(t, r, u)
}

func TestStallOnEverySourceKeepsNothing(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	release := make(chan struct{})
	stuck := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte("{"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-req.Context().Done():
		}
	})
	first := count(t, stuck)
	second := count(t, stuck)
	t.Cleanup(func() { close(release) })
	u := r.from(first.URL, second.URL)
	u.stall = 150 * time.Millisecond
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "stopped part way") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits = %d first, %d second, want 1 and 1", first.hits.Load(), second.hits.Load())
	}
	assertNothingHeld(t, r, u)
}

func TestFeedOverrideIsTheOnlySource(t *testing.T) {
	got := Sources("")
	if len(got) != 2 || got[0] != "https://yass-2rn.pages.dev/mac" || got[1] != "https://yass.prlabs.si/mac" {
		t.Fatalf("built-in sources = %v", got)
	}
	r := newRoom(t, 9, BundleID)
	only := count(t, down())
	one := Sources(" " + only.URL + " ")
	if len(one) != 1 || one[0] != only.URL {
		t.Fatalf("override sources = %v, want only %s", one, only.URL)
	}
	u := r.from(one...)
	fetched, err := u.Fetch(context.Background())
	if fetched || err == nil || !strings.Contains(err.Error(), "answered 500") {
		t.Fatalf("fetch = %v, %v", fetched, err)
	}
	if only.hits.Load() != 1 {
		t.Fatalf("override source got %d requests, want 1", only.hits.Load())
	}
	assertNothingHeld(t, r, u)
}

func TestWronglySignedFirstSourceFallsBackToTheSignedOne(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	forged := signedByAnother(t, r, "forged")
	first := count(t, http.FileServer(http.Dir(forged.feed)))
	second := count(t, http.FileServer(http.Dir(r.feed)))
	u := r.from(first.URL, second.URL)
	got, err := u.Fetch(context.Background())
	if !got || err != nil {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	assertHeldIsTheSignedBuild(t, r, u)
	if _, err := Read(r.held, r.key); err != nil {
		t.Fatalf("the held update does not verify with the compiled-in key: %v", err)
	}
}

func TestWronglySignedAndUnsignedSourcesAreNeverAccepted(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	forged := signedByAnother(t, r, "forged")
	bare := unsigned(t, r, "bare")
	for name, order := range map[string][]string{
		"forged then unsigned": {forged.feed, bare.feed},
		"unsigned then forged": {bare.feed, forged.feed},
		"forged then down":     {forged.feed, ""},
		"down then unsigned":   {"", bare.feed},
	} {
		var urls []string
		for _, feed := range order {
			if feed == "" {
				urls = append(urls, count(t, down()).URL)
				continue
			}
			urls = append(urls, count(t, http.FileServer(http.Dir(feed))).URL)
		}
		u := r.from(urls...)
		got, err := u.Fetch(context.Background())
		if got || err == nil || !strings.Contains(err.Error(), "not signed") {
			t.Fatalf("%s: fetch = %v, %v", name, got, err)
		}
		assertNothingHeld(t, r, u)
		if _, err := u.Stage(); err == nil {
			t.Fatalf("%s: a refused update was staged", name)
		}
	}
}

func TestTamperedArchiveOnFirstSourceFallsBackToTheSignedOne(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	bad := copyFeed(t, r, "tampered")
	zips, _ := filepath.Glob(filepath.Join(bad.feed, "*.zip"))
	data, _ := os.ReadFile(zips[0])
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(zips[0], data, 0o644); err != nil {
		t.Fatal(err)
	}
	first := count(t, http.FileServer(http.Dir(bad.feed)))
	second := count(t, http.FileServer(http.Dir(r.feed)))
	u := r.from(first.URL, second.URL)
	got, err := u.Fetch(context.Background())
	if !got || err != nil {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	assertHeldIsTheSignedBuild(t, r, u)
}

func TestTamperedArchiveOnEverySourceIsRefused(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	zips, _ := filepath.Glob(filepath.Join(r.feed, "*.zip"))
	data, _ := os.ReadFile(zips[0])
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(zips[0], data, 0o644); err != nil {
		t.Fatal(err)
	}
	first := count(t, http.FileServer(http.Dir(r.feed)))
	second := count(t, http.FileServer(http.Dir(r.feed)))
	u := r.from(first.URL, second.URL)
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "does not match its signature") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	assertNothingHeld(t, r, u)
}

func TestMissingFeedOnEverySourceReadsAsNothingNew(t *testing.T) {
	r := newRoom(t, 0, BundleID)
	if err := os.MkdirAll(r.feed, 0o755); err != nil {
		t.Fatal(err)
	}
	first := count(t, http.FileServer(http.Dir(r.feed)))
	second := count(t, http.FileServer(http.Dir(r.feed)))
	u := r.from(first.URL, second.URL)
	got, err := u.Fetch(context.Background())
	if got || err != ErrNothing {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits = %d first, %d second, want 1 and 1", first.hits.Load(), second.hits.Load())
	}
}

func TestOneUnsafeSourceTurnsUpdatesOff(t *testing.T) {
	r := newRoom(t, 0, BundleID)
	u := r.from("https://yass-2rn.pages.dev/mac", "http://updates.example.test/mac")
	if st := u.Check(); st.Kind != "off" || !strings.Contains(st.Why, "without an update address") {
		t.Fatalf("state = %+v", st)
	}
	if st := r.from(Sources("")...).Check(); st.Kind == "off" {
		t.Fatalf("the built-in sources turned updates off: %+v", st)
	}
	if r.from().Check().Kind != "off" {
		t.Fatal("no source must turn updates off")
	}
}

func TestDefaultClientHasNoWholeDownloadCap(t *testing.T) {
	if defaultClient.Timeout != 0 {
		t.Fatalf("timeout = %v, want none", defaultClient.Timeout)
	}
	tr := defaultClient.Transport.(*http.Transport)
	if tr.ResponseHeaderTimeout != 15*time.Second {
		t.Fatalf("header timeout = %v", tr.ResponseHeaderTimeout)
	}
}
