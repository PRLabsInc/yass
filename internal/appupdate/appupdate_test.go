//go:build darwin

package appupdate

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fakeApp(t *testing.T, at string, build uint64, id string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(at, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, "Contents", "MacOS", "yass"), self, 0o755); err != nil {
		t.Fatal(err)
	}
	info := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + id + `</string><key>CFBundleExecutable</key><string>yass</string><key>CFBundleShortVersionString</key><string>9.9.9</string><key>CFBundleVersion</key><string>` + strconv.FormatUint(build, 10) + `</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(at, "Contents", "Info.plist"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", at).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v %s", err, out)
	}
}

type room struct {
	dir, feed, held, installed string
	key                        ed25519.PublicKey
	keyFile                    string
}

func newRoom(t *testing.T, published uint64, id string) room {
	t.Helper()
	dir := t.TempDir()
	r := room{dir: dir, feed: filepath.Join(dir, "feed"), held: filepath.Join(dir, "held"), installed: filepath.Join(dir, "Applications", AppName), keyFile: filepath.Join(dir, "key")}
	pub, err := NewKey(r.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	r.key = ParseKey(pub)
	fakeApp(t, r.installed, 5, BundleID)
	if published > 0 {
		made := filepath.Join(dir, "made", AppName)
		fakeApp(t, made, published, BundleID)
		if id != BundleID {
			fakeApp(t, made, published, id)
			publishForeign(t, made, r)
		} else if _, err := Publish(made, r.feed, r.keyFile, "Better"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(r.held, 0o700); err != nil {
		t.Fatal(err)
	}
	return r
}

func publishForeign(t *testing.T, made string, r room) {
	t.Helper()
	if err := os.MkdirAll(r.feed, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := "yass-9.9.9-9-" + hostArch() + ".zip"
	if out, err := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", made, filepath.Join(r.feed, archive)).CombinedOutput(); err != nil {
		t.Fatalf("ditto: %v %s", err, out)
	}
	resign(t, r, func(rel *Release) {
		data, _ := os.ReadFile(filepath.Join(r.feed, archive))
		*rel = releaseFor(archive, 9, data)
	})
}

func releaseFor(archive string, build uint64, data []byte) Release {
	tmp, _ := os.CreateTemp("", "rel")
	defer os.Remove(tmp.Name())
	tmp.Write(data)
	tmp.Close()
	sum, _ := exec.Command("/usr/bin/shasum", "-a", "256", tmp.Name()).Output()
	return Release{Version: "9.9.9", Build: build, Notes: "Better", Archive: archive, Size: uint64(len(data)), SHA256: strings.Fields(string(sum))[0]}
}

func resign(t *testing.T, r room, change func(*Release)) {
	t.Helper()
	var rel Release
	path := filepath.Join(r.feed, "release-"+arch(t)+".json")
	if text, err := os.ReadFile(path); err == nil {
		var s signedRelease
		if err := json.Unmarshal(text, &s); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(s.Release), &rel); err != nil {
			t.Fatal(err)
		}
	}
	change(&rel)
	seedText, _ := os.ReadFile(r.keyFile)
	seed, _ := base64.StdEncoding.DecodeString(string(seedText))
	text, _ := json.Marshal(rel)
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(signContext+string(text)))
	whole, _ := json.Marshal(signedRelease{Release: string(text), Signature: base64.StdEncoding.EncodeToString(sig)})
	if err := os.WriteFile(path, whole, 0o644); err != nil {
		t.Fatal(err)
	}
}

func arch(t *testing.T) string {
	t.Helper()
	return hostArch()
}

func hostArch() string {
	if runtime.GOARCH == "amd64" {
		return "x86_64"
	}
	return runtime.GOARCH
}

func serve(t *testing.T, feed string) string {
	t.Helper()
	srv := httptest.NewServer(http.FileServer(http.Dir(feed)))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (r room) updater(t *testing.T, source string, build uint64) *Updater {
	return &Updater{Source: source, Key: r.key, Held: r.held, Build: build, Arch: hostArch(), Bundle: r.installed}
}

func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.Pid()
}

func buildOf(t *testing.T, app string) string {
	t.Helper()
	b, err := plist(app, "CFBundleVersion")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNewerSignedBuildIsFetchedStagedAndPutInPlace(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	u := r.updater(t, serve(t, r.feed), 5)
	got, err := u.Fetch(context.Background())
	if err != nil || !got {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	st := u.Check()
	if st.Kind != "ready" || st.Release == nil || st.Release.Build != 9 || st.Release.Notes != "Better" {
		t.Fatalf("state = %+v", st)
	}
	staged, err := u.Stage()
	if err != nil {
		t.Fatal(err)
	}
	if code := Finish([]string{strconv.Itoa(deadPid(t)), staged, r.installed, "quiet", r.held}, time.Second); code != 0 {
		t.Fatalf("finish = %d", code)
	}
	if b := buildOf(t, r.installed); b != "9" {
		t.Fatalf("installed build = %s", b)
	}
	o := LastOutcome(r.held)
	if o == nil || !o.OK || o.Build != 9 {
		t.Fatalf("outcome = %+v", o)
	}
	if _, err := os.Stat(filepath.Dir(staged)); !os.IsNotExist(err) {
		t.Fatalf("staging room was left behind: %v", err)
	}
	again, err := u.Fetch(context.Background())
	if err != nil || again {
		t.Fatalf("second fetch = %v, %v", again, err)
	}
	ForgetOutcome(r.held)
	if LastOutcome(r.held) != nil {
		t.Fatal("outcome was not forgotten")
	}
}

func TestSameOrOlderBuildIsNotOffered(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	for _, mine := range []uint64{9, 12} {
		u := r.updater(t, serve(t, r.feed), mine)
		got, err := u.Fetch(context.Background())
		if err != nil || got {
			t.Fatalf("build %d: fetch = %v, %v", mine, got, err)
		}
		if st := u.Check(); st.Kind != "latest" {
			t.Fatalf("build %d: state = %+v", mine, st)
		}
	}
}

func TestUpdateFromAnotherSignerIsRefused(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	other, err := NewKey(filepath.Join(r.dir, "other"))
	if err != nil {
		t.Fatal(err)
	}
	u := r.updater(t, serve(t, r.feed), 5)
	u.Key = ParseKey(other)
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "not signed by prlabs") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if st := u.Check(); st.Kind != "latest" {
		t.Fatalf("state = %+v", st)
	}
}

func TestTamperedArchiveIsRefused(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	zips, _ := filepath.Glob(filepath.Join(r.feed, "*.zip"))
	data, _ := os.ReadFile(zips[0])
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(zips[0], data, 0o644); err != nil {
		t.Fatal(err)
	}
	u := r.updater(t, serve(t, r.feed), 5)
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "does not match its signature") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if held, _ := filepath.Glob(filepath.Join(r.held, "*.zip")); len(held) != 0 {
		t.Fatalf("tampered archive was kept: %v", held)
	}
}

func TestArchiveLargerThanSignedIsRefused(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	zips, _ := filepath.Glob(filepath.Join(r.feed, "*.zip"))
	f, _ := os.OpenFile(zips[0], os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("extra")
	f.Close()
	u := r.updater(t, serve(t, r.feed), 5)
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "larger than it says") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
}

func TestArchiveNameWithAPathIsRefused(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	resign(t, r, func(rel *Release) { rel.Archive = "../evil.zip" })
	u := r.updater(t, serve(t, r.feed), 5)
	got, err := u.Fetch(context.Background())
	if got || err == nil || !strings.Contains(err.Error(), "outside its folder") {
		t.Fatalf("fetch = %v, %v", got, err)
	}
}

func TestAppWithAnotherBundleIDIsRefused(t *testing.T) {
	r := newRoom(t, 9, "com.example.other")
	u := r.updater(t, serve(t, r.feed), 5)
	if got, err := u.Fetch(context.Background()); err != nil || !got {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	staged, err := u.Stage()
	if err == nil || !strings.Contains(err.Error(), "not the app it says it is") {
		t.Fatalf("stage = %q, %v", staged, err)
	}
	rooms, _ := filepath.Glob(filepath.Join(filepath.Dir(r.installed), ".yass-update-*"))
	if len(rooms) != 0 {
		t.Fatalf("staging room was left behind: %v", rooms)
	}
}

func TestBuildNumberMustMatchTheSignedOne(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	resign(t, r, func(rel *Release) { rel.Build = 11 })
	u := r.updater(t, serve(t, r.feed), 5)
	if got, err := u.Fetch(context.Background()); err != nil || !got {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if _, err := u.Stage(); err == nil || !strings.Contains(err.Error(), "not the app it says it is") {
		t.Fatalf("stage err = %v", err)
	}
}

func TestFailedSwapPutsTheOldAppBack(t *testing.T) {
	r := newRoom(t, 0, BundleID)
	staged := filepath.Join(filepath.Dir(r.installed), ".yass-update-9", AppName)
	if err := os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if code := Finish([]string{strconv.Itoa(deadPid(t)), staged, r.installed, "quiet", r.held}, time.Second); code != 1 {
		t.Fatalf("finish = %d", code)
	}
	if b := buildOf(t, r.installed); b != "5" {
		t.Fatalf("installed build = %s", b)
	}
	o := LastOutcome(r.held)
	if o == nil || o.OK || !strings.Contains(o.Why, "did not let yass replace") {
		t.Fatalf("outcome = %+v", o)
	}
}

func TestAppThatDoesNotCloseIsNotReplaced(t *testing.T) {
	r := newRoom(t, 9, BundleID)
	u := r.updater(t, serve(t, r.feed), 5)
	if _, err := u.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	staged, err := u.Stage()
	if err != nil {
		t.Fatal(err)
	}
	if code := Finish([]string{strconv.Itoa(os.Getpid()), staged, r.installed, "quiet", r.held}, 300*time.Millisecond); code != 1 {
		t.Fatalf("finish = %d", code)
	}
	if b := buildOf(t, r.installed); b != "5" {
		t.Fatalf("installed build = %s", b)
	}
	o := LastOutcome(r.held)
	if o == nil || o.OK || !strings.Contains(o.Why, "did not close") {
		t.Fatalf("outcome = %+v", o)
	}
}

func TestEmptyFeedReadsAsNothingNew(t *testing.T) {
	r := newRoom(t, 0, BundleID)
	if err := os.MkdirAll(r.feed, 0o755); err != nil {
		t.Fatal(err)
	}
	u := r.updater(t, serve(t, r.feed), 5)
	got, err := u.Fetch(context.Background())
	if got || !errors.Is(err, ErrNothing) {
		t.Fatalf("fetch = %v, %v", got, err)
	}
	if st := u.Check(); st.Kind != "latest" {
		t.Fatalf("state = %+v", st)
	}
}

func TestCopiesThatCannotUpdateSayWhy(t *testing.T) {
	r := newRoom(t, 0, BundleID)
	cases := []struct {
		change func(*Updater)
		want   string
	}{
		{func(u *Updater) { u.Build = 0 }, "development build"},
		{func(u *Updater) { u.Key = nil }, "without an update address"},
		{func(u *Updater) { u.Source = "http://updates.example.test/mac" }, "without an update address"},
		{func(u *Updater) { u.Source = "" }, "without an update address"},
		{func(u *Updater) { u.Bundle = "" }, "not running from its app"},
		{func(u *Updater) { u.Bundle = "/private/var/folders/x/AppTranslocation/y/yass.app" }, "Applications folder"},
	}
	for _, c := range cases {
		u := r.updater(t, "http://127.0.0.1:1", 5)
		c.change(u)
		st := u.Check()
		if st.Kind != "off" || !strings.Contains(st.Why, c.want) {
			t.Fatalf("want %q, got %+v", c.want, st)
		}
		if got, err := u.Fetch(context.Background()); got || err != nil {
			t.Fatalf("fetch on an off copy = %v, %v", got, err)
		}
	}
}

func TestBundleOf(t *testing.T) {
	if got := BundleOf("/Applications/yass.app/Contents/MacOS/yass-bridge"); got != "/Applications/yass.app" {
		t.Fatalf("got %q", got)
	}
	if got := BundleOf("/usr/local/bin/yass-bridge"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestReopenKeepsTestSettingsOnlyWhenDataIsRedirected(t *testing.T) {
	t.Setenv("YASS_DATA", "")
	if got := reopenArgs("/A/yass.app", []string{"YASS_PEEK=1"}); len(got) != 1 || got[0] != "/A/yass.app" {
		t.Fatalf("got %v", got)
	}
	t.Setenv("YASS_DATA", "/tmp/d")
	got := strings.Join(reopenArgs("/A/yass.app", []string{"HOME=/x", "PATH=/bin", "YASS_PEEK=1"}), " ")
	if got != "-g --env HOME=/x --env YASS_PEEK=1 /A/yass.app" {
		t.Fatalf("got %q", got)
	}
}
