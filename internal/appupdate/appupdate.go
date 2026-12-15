//go:build darwin

package appupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PRLabsInc/yass/internal/update/mirror"
)

const (
	signContext = "yass-mac-release-v1\n"
	BundleID    = "si.prlabs.yass"
	AppName     = "yass.app"
	releaseFile = "release.json"
	outcomeFile = "last-install.json"
	maxArchive  = 512 << 20

	DefaultSource  = "https://yass-2rn.pages.dev/mac"
	FallbackSource = "https://yass.prlabs.si/mac"
)

func Sources(override string) []string {
	if v := strings.TrimSpace(override); v != "" {
		return []string{v}
	}
	return []string{DefaultSource, FallbackSource}
}

type Release struct {
	Version string `json:"version"`
	Build   uint64 `json:"build"`
	Notes   string `json:"notes"`
	Archive string `json:"archive"`
	Size    uint64 `json:"size"`
	SHA256  string `json:"sha256"`
}

type signedRelease struct {
	Release   string `json:"release"`
	Signature string `json:"signature"`
}

type Outcome struct {
	Build uint64 `json:"build"`
	OK    bool   `json:"ok"`
	Why   string `json:"why"`
}

type State struct {
	Kind    string   `json:"kind"`
	Why     string   `json:"why,omitempty"`
	Release *Release `json:"release,omitempty"`
}

type Updater struct {
	Source  string
	Sources []string
	Key     ed25519.PublicKey
	Held    string
	Build   uint64
	Arch    string
	Bundle  string
	HTTP    *http.Client
	stall   time.Duration
}

var (
	errUnreachable = errors.New("yass could not reach the prlabs server. Check your internet connection and try again.")
	errStopped     = errors.New("The download stopped part way. yass asks again later.")
	errTooLarge    = errors.New("The update is larger than it says, so yass ignored it.")
)

type refused struct {
	why error
}

func (r refused) Error() string {
	return r.why.Error()
}

func (u *Updater) sources() []string {
	if len(u.Sources) > 0 {
		return u.Sources
	}
	if u.Source == "" {
		return nil
	}
	return []string{u.Source}
}

func (u *Updater) safe() bool {
	all := u.sources()
	for _, s := range all {
		if !safeSource(s) {
			return false
		}
	}
	return len(all) > 0
}

var ErrNothing = errors.New("The prlabs server has no update for this Mac right now. yass asks again later.")

func DataDir() string {
	if d := os.Getenv("YASS_DATA"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "yass")
	}
	return filepath.Join(home, "Library", "Application Support", "yass")
}

func BundleOf(exe string) string {
	app := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if filepath.Ext(app) != ".app" {
		return ""
	}
	return app
}

func (u *Updater) Off() string {
	switch {
	case u.Build == 0:
		return "This is a development build, so it does not update itself."
	case len(u.Key) != ed25519.PublicKeySize || !u.safe():
		return "This copy was built without an update address, so it does not update itself."
	case u.Bundle == "":
		return "yass is not running from its app, so it does not update itself."
	case strings.Contains(u.Bundle, "/AppTranslocation/"):
		return "Move yass into your Applications folder and open it from there. After that it updates itself."
	}
	return ""
}

func safeSource(source string) bool {
	return strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "http://127.0.0.1:")
}

func (u *Updater) Check() State {
	if why := u.Off(); why != "" {
		return State{Kind: "off", Why: why}
	}
	if _, err := os.Stat(filepath.Join(u.Held, releaseFile)); err != nil {
		return State{Kind: "latest"}
	}
	r, err := Read(u.Held, u.Key)
	if err != nil {
		return State{Kind: "broken", Why: err.Error()}
	}
	if r.Build > u.Build {
		return State{Kind: "ready", Release: &r}
	}
	return State{Kind: "latest"}
}

func Read(feed string, key ed25519.PublicKey) (Release, error) {
	var r Release
	text, err := os.ReadFile(filepath.Join(feed, releaseFile))
	if err != nil {
		return r, err
	}
	var s signedRelease
	if json.Unmarshal(text, &s) != nil {
		return r, errors.New("The update file cannot be read.")
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(sig) == 0 {
		return r, errors.New("The update is not signed.")
	}
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(signContext+s.Release), sig) {
		return r, errors.New("The update was not signed by prlabs, so yass ignored it.")
	}
	if json.Unmarshal([]byte(s.Release), &r) != nil {
		return r, errors.New("The update file cannot be read.")
	}
	if r.Archive == "" || filepath.Base(r.Archive) != r.Archive || r.Archive == "." || r.Archive == ".." {
		return Release{}, errors.New("The update names a file outside its folder.")
	}
	return r, nil
}

func (u *Updater) get(ctx context.Context, name, to string, limit int64, check func() error) error {
	client := u.HTTP
	if client == nil {
		client = defaultClient
	}
	var wrong, last error
	nothing := false
	for _, source := range u.sources() {
		err := u.getFrom(ctx, client, source, name, to, limit)
		if err == nil {
			if err = check(); err == nil {
				return nil
			}
			err = refused{err}
		}
		last = err
		if errors.As(err, &refused{}) && wrong == nil {
			wrong = err
		}
		if errors.Is(err, ErrNothing) {
			nothing = true
		}
		if ctx.Err() != nil {
			break
		}
	}
	_ = os.Remove(to)
	switch {
	case wrong != nil:
		return wrong.(refused).why
	case nothing:
		return ErrNothing
	}
	return last
}

var defaultClient = mirror.NewClient()

func (u *Updater) getFrom(ctx context.Context, client *http.Client, source, name, to string, limit int64) error {
	var n int64
	var local error
	err := mirror.Get(ctx, client, source, name, u.stall, func(body io.Reader) error {
		f, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			local = err
			return err
		}
		n, err = io.Copy(f, io.LimitReader(body, limit+1))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
	var status *mirror.StatusError
	switch {
	case local != nil:
		return local
	case errors.As(err, &status) && status.Code == http.StatusNotFound:
		return ErrNothing
	case errors.As(err, &status):
		return fmt.Errorf("The prlabs server answered %d. yass asks again later.", status.Code)
	case err != nil && n == 0 && !errors.Is(err, mirror.ErrStalled):
		return errUnreachable
	case err != nil:
		return errStopped
	case n > limit:
		return refused{errTooLarge}
	}
	return nil
}

func matches(path string, r Release) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if uint64(n) != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		return errors.New("The update does not match its signature, so yass ignored it.")
	}
	return nil
}

func (u *Updater) Fetch(ctx context.Context) (bool, error) {
	if why := u.Off(); why != "" {
		return false, nil
	}
	incoming := filepath.Join(u.Held, "incoming")
	_ = os.RemoveAll(incoming)
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return false, err
	}
	defer os.RemoveAll(incoming)
	var r Release
	err := u.get(ctx, "release-"+u.Arch+".json", filepath.Join(incoming, releaseFile), 1<<20, func() error {
		var err error
		r, err = Read(incoming, u.Key)
		return err
	})
	if err != nil {
		return false, err
	}
	have := uint64(0)
	if held, err := Read(u.Held, u.Key); err == nil {
		if _, err := os.Stat(filepath.Join(u.Held, held.Archive)); err == nil {
			have = held.Build
		}
	}
	if r.Build <= u.Build || r.Build <= have {
		return false, nil
	}
	if r.Size == 0 || r.Size > maxArchive {
		return false, errors.New("The update has a size yass does not accept.")
	}
	file := filepath.Join(incoming, r.Archive)
	if err := u.get(ctx, r.Archive, file, int64(r.Size), func() error { return matches(file, r) }); err != nil {
		return false, err
	}
	old, _ := filepath.Glob(filepath.Join(u.Held, "*.zip"))
	for _, o := range old {
		_ = os.Remove(o)
	}
	if err := os.Rename(file, filepath.Join(u.Held, r.Archive)); err != nil {
		return false, err
	}
	if err := os.Rename(filepath.Join(incoming, releaseFile), filepath.Join(u.Held, releaseFile)); err != nil {
		return false, err
	}
	return true, nil
}

func run(program string, args ...string) (string, error) {
	out, err := exec.Command(program, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return "", errors.New(text)
	}
	return text, nil
}

func plist(app, name string) (string, error) {
	return run("/usr/bin/plutil", "-extract", name, "raw", filepath.Join(app, "Contents", "Info.plist"))
}

func (u *Updater) Stage() (string, error) {
	if why := u.Off(); why != "" {
		return "", errors.New(why)
	}
	r, err := Read(u.Held, u.Key)
	if err != nil {
		return "", err
	}
	if r.Build <= u.Build {
		return "", errors.New("That version is not newer than this one.")
	}
	room := filepath.Join(filepath.Dir(u.Bundle), ".yass-update-"+strconv.FormatUint(r.Build, 10))
	_ = os.RemoveAll(room)
	if err := os.Mkdir(room, 0o700); err != nil {
		return "", fmt.Errorf("yass cannot write next to itself. %v", err)
	}
	app, err := unpack(u.Held, r, room)
	if err != nil {
		_ = os.RemoveAll(room)
		return "", err
	}
	return app, nil
}

func unpack(feed string, r Release, room string) (string, error) {
	src := filepath.Join(feed, r.Archive)
	if err := matches(src, r); err != nil {
		return "", err
	}
	archive := filepath.Join(room, "update.zip")
	in, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(archive, in, 0o600); err != nil {
		return "", fmt.Errorf("The update could not be copied. %v", err)
	}
	if err := matches(archive, r); err != nil {
		return "", err
	}
	if _, err := run("/usr/bin/ditto", "-x", "-k", archive, room); err != nil {
		return "", err
	}
	_ = os.Remove(archive)
	app := filepath.Join(room, AppName)
	if info, err := os.Lstat(app); err != nil || !info.IsDir() {
		return "", errors.New("The update is not the app it says it is.")
	}
	if _, err := run("/usr/bin/codesign", "--verify", "--deep", "--strict", app); err != nil {
		return "", errors.New("The update is damaged, so yass ignored it.")
	}
	id, err1 := plist(app, "CFBundleIdentifier")
	build, err2 := plist(app, "CFBundleVersion")
	if err1 != nil || err2 != nil || id != BundleID || build != strconv.FormatUint(r.Build, 10) {
		return "", errors.New("The update is not the app it says it is.")
	}
	return app, nil
}

func HandOver(exe, staged, target, held string, pid int, reopen bool) error {
	mode := "quiet"
	if reopen {
		mode = "reopen"
	}
	cmd := exec.Command(exe, "--finish-update", strconv.Itoa(pid), staged, target, mode, held)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = "/"
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func gone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func Finish(args []string, wait time.Duration) int {
	if len(args) < 5 {
		return 2
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 1 {
		return 2
	}
	staged, target, reopen, held := args[1], args[2], args[3] == "reopen", args[4]
	left := false
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if gone(pid) {
			left = true
			break
		}
	}
	out := settle(staged, target, left)
	keepOutcome(held, out)
	if left && reopen {
		open := exec.Command("/usr/bin/open", reopenArgs(target, os.Environ())...)
		_ = open.Run()
	}
	_ = os.RemoveAll(filepath.Dir(staged))
	if out.OK {
		return 0
	}
	return 1
}

func reopenArgs(target string, env []string) []string {
	if os.Getenv("YASS_DATA") == "" {
		return []string{target}
	}
	args := []string{"-g"}
	for _, kv := range env {
		if strings.HasPrefix(kv, "YASS_") || strings.HasPrefix(kv, "HOME=") {
			args = append(args, "--env", kv)
		}
	}
	return append(args, target)
}

func settle(staged, target string, left bool) Outcome {
	build := uint64(0)
	if b, err := plist(staged, "CFBundleVersion"); err == nil {
		build, _ = strconv.ParseUint(b, 10, 64)
	}
	if !left {
		return Outcome{Build: build, Why: "yass did not close, so the new version was not put in place."}
	}
	if err := swap(staged, target); err != nil {
		return Outcome{Build: build, Why: fmt.Sprintf("macOS did not let yass replace the old version (%v). Download yass again from where you got it.", err)}
	}
	return Outcome{Build: build, OK: true}
}

func swap(staged, target string) error {
	old := filepath.Join(filepath.Dir(staged), "previous.app")
	if err := os.Rename(target, old); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		_ = os.Rename(old, target)
		return err
	}
	return nil
}

func keepOutcome(held string, o Outcome) {
	_ = os.MkdirAll(held, 0o700)
	if text, err := json.Marshal(o); err == nil {
		_ = os.WriteFile(filepath.Join(held, outcomeFile), text, 0o600)
	}
}

func LastOutcome(held string) *Outcome {
	text, err := os.ReadFile(filepath.Join(held, outcomeFile))
	if err != nil {
		return nil
	}
	var o Outcome
	if json.Unmarshal(text, &o) != nil {
		return nil
	}
	return &o
}

func ForgetOutcome(held string) {
	_ = os.Remove(filepath.Join(held, outcomeFile))
}

func NewKey(file string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(priv.Seed()))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(pub), nil
}

func ParseKey(text string) ed25519.PublicKey {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(raw)
}

func Publish(app, feed, keyFile, notes string) (Release, error) {
	var r Release
	version, err := plist(app, "CFBundleShortVersionString")
	if err != nil {
		return r, err
	}
	buildText, err := plist(app, "CFBundleVersion")
	if err != nil {
		return r, err
	}
	build, err := strconv.ParseUint(buildText, 10, 64)
	if err != nil || build == 0 {
		return r, errors.New("The app has no build number, so it cannot be published.")
	}
	id, err := plist(app, "CFBundleIdentifier")
	if err != nil || id != BundleID {
		return r, errors.New("That is not the yass app.")
	}
	exe, err := plist(app, "CFBundleExecutable")
	if err != nil {
		return r, err
	}
	arch, err := run("/usr/bin/lipo", "-archs", filepath.Join(app, "Contents", "MacOS", exe))
	if err != nil {
		return r, err
	}
	if arch != "arm64" && arch != "x86_64" {
		return r, fmt.Errorf("This app is built for %s, and updates are published per chip.", arch)
	}
	if _, err := run("/usr/bin/codesign", "--verify", "--deep", "--strict", app); err != nil {
		return r, errors.New("The app is not signed correctly, so it cannot be published.")
	}
	seedText, err := os.ReadFile(keyFile)
	if err != nil {
		return r, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(seedText)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return r, errors.New("The release key cannot be read.")
	}
	if err := os.MkdirAll(feed, 0o755); err != nil {
		return r, err
	}
	archive := fmt.Sprintf("yass-%s-%d-%s.zip", version, build, arch)
	path := filepath.Join(feed, archive)
	_ = os.Remove(path)
	if _, err := run("/usr/bin/ditto", "-c", "-k", "--keepParent", app, path); err != nil {
		return r, err
	}
	bytes, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	sum := sha256.Sum256(bytes)
	r = Release{Version: version, Build: build, Notes: notes, Archive: archive, Size: uint64(len(bytes)), SHA256: hex.EncodeToString(sum[:])}
	text, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(signContext+string(text)))
	whole, err := json.MarshalIndent(signedRelease{Release: string(text), Signature: base64.StdEncoding.EncodeToString(sig)}, "", "  ")
	if err != nil {
		return r, err
	}
	if err := os.WriteFile(filepath.Join(feed, "release-"+arch+".json"), whole, 0o644); err != nil {
		return r, err
	}
	return r, nil
}
