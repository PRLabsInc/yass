package clisetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/PRLabsInc/yass/internal/update"
)

const marker = "# Added by yass"

var versionPattern = regexp.MustCompile(`v\d+\.\d+\.\d+[0-9A-Za-z.+-]*`)

type Status struct {
	Installed bool   `json:"installed"`
	Path      string `json:"path"`
	Version   string `json:"version"`
	Bundled   string `json:"bundled"`
	Carried   bool   `json:"carried"`
	Managed   bool   `json:"managed"`
	Outdated  bool   `json:"outdated"`
	Shell     string `json:"shell"`
	OnPath    bool   `json:"on_path"`
	Profile   string `json:"profile"`
	Line      string `json:"line"`
	Dir       string `json:"dir"`
}

type Setup struct {
	Home    string
	Data    string
	Shell   string
	Bundled string
	Sources map[string]string
	Command string
	Known   []string
	Env     []string
	Timeout time.Duration
}

type record struct {
	Dir     string `json:"dir"`
	Profile string `json:"profile"`
}

func (s Setup) command() string {
	if s.Command != "" {
		return s.Command
	}
	return "yass"
}

func (s Setup) files() []string {
	names := make([]string, 0, len(s.Sources))
	for name := range s.Sources {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s Setup) dir() string {
	return filepath.Join(s.Home, ".local", "bin")
}

func (s Setup) kind() string {
	return strings.TrimPrefix(filepath.Base(s.Shell), "-")
}

func (s Setup) recordPath() string {
	return filepath.Join(s.Data, "cli.json")
}

func (s Setup) loadRecord() record {
	var r record
	if text, err := os.ReadFile(s.recordPath()); err == nil {
		_ = json.Unmarshal(text, &r)
	}
	return r
}

func (s Setup) saveRecord(r record) error {
	if err := os.MkdirAll(s.Data, 0o700); err != nil {
		return err
	}
	text, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.recordPath(), text, 0o600)
}

func (s Setup) carried() bool {
	if _, ok := s.Sources[s.command()]; !ok {
		return false
	}
	for _, name := range s.files() {
		if info, err := os.Stat(s.Sources[name]); err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

func (s Setup) probe(posix, fish string) (string, bool) {
	kind := s.kind()
	var attempts [][]string
	switch kind {
	case "zsh", "bash":
		attempts = [][]string{{"-l", "-i", "-c", posix}, {"-l", "-c", posix}}
	case "fish":
		attempts = [][]string{{"-l", "-c", fish}}
	case "sh", "dash", "ksh":
		attempts = [][]string{{"-l", "-c", posix}}
	default:
		return "", false
	}
	if _, err := os.Stat(s.Shell); err != nil {
		return "", false
	}
	wait := s.Timeout
	if wait <= 0 {
		wait = 6 * time.Second
	}
	for _, args := range attempts {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		cmd := exec.CommandContext(ctx, s.Shell, args...)
		cmd.Env = append(append([]string{}, s.Env...), "HOME="+s.Home, "TERM=dumb")
		cmd.Dir = s.Home
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = time.Second
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		_ = cmd.Run()
		cancel()
		text := out.String()
		a := strings.LastIndex(text, "__yass_a__")
		b := strings.LastIndex(text, "__yass_b__")
		if a >= 0 && b > a {
			return strings.TrimSpace(text[a+len("__yass_a__") : b]), true
		}
	}
	return "", false
}

func (s Setup) resolve() (string, bool) {
	got, ok := s.probe(
		`printf '\n__yass_a__%s__yass_b__\n' "$(command -v `+s.command()+` 2>/dev/null)"`,
		`printf '\n__yass_a__%s__yass_b__\n' (command -v `+s.command()+` 2>/dev/null)`,
	)
	if !ok || !filepath.IsAbs(got) {
		return "", ok
	}
	return got, true
}

func (s Setup) versionOf(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = append(append([]string{}, s.Env...), "HOME="+s.Home)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return versionPattern.FindString(string(out))
}

func real(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func (s Setup) tilde(path string) string {
	if path == s.Home {
		return "~"
	}
	if strings.HasPrefix(path, s.Home+string(filepath.Separator)) {
		return "~" + path[len(s.Home):]
	}
	return path
}

func (s Setup) pathLine(dir string) string {
	shown := dir
	if strings.HasPrefix(dir, s.Home+string(filepath.Separator)) {
		shown = "$HOME" + dir[len(s.Home):]
	}
	switch s.kind() {
	case "fish":
		return fmt.Sprintf(`fish_add_path -g "%s"`, shown)
	case "zsh", "bash", "sh", "dash", "ksh":
		return fmt.Sprintf(`export PATH="%s:$PATH"`, shown)
	}
	return ""
}

func (s Setup) profile() string {
	switch s.kind() {
	case "zsh":
		base := s.Home
		for _, kv := range s.Env {
			if strings.HasPrefix(kv, "ZDOTDIR=") && len(kv) > len("ZDOTDIR=") {
				base = kv[len("ZDOTDIR="):]
			}
		}
		return filepath.Join(base, ".zshrc")
	case "bash":
		for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
			p := filepath.Join(s.Home, name)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return filepath.Join(s.Home, ".bash_profile")
	case "fish":
		return filepath.Join(s.Home, ".config", "fish", "conf.d", "yass.fish")
	case "sh", "dash", "ksh":
		return filepath.Join(s.Home, ".profile")
	}
	return ""
}

func (s Setup) find() string {
	if got, _ := s.resolve(); got != "" {
		return got
	}
	for _, p := range append([]string{filepath.Join(s.dir(), s.command())}, s.Known...) {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func (s Setup) Status() Status {
	st := Status{Bundled: s.Bundled, Carried: s.carried(), Shell: s.kind()}
	rec := s.loadRecord()
	resolved, asked := s.resolve()
	path := resolved
	if path == "" {
		path = s.find()
	}
	target := s.dir()
	if path != "" {
		st.Installed = true
		st.Path = path
		st.Version = s.versionOf(path)
		target = filepath.Dir(real(path))
		st.OnPath = resolved != ""
		st.Managed = rec.Dir != "" && real(rec.Dir) == target
		st.Outdated = st.Carried && !update.Same(st.Version, s.Bundled) && !update.Newer(st.Version, s.Bundled)
		st.Dir = s.tilde(filepath.Dir(path))
	}
	if rec.Profile != "" {
		st.Profile = s.tilde(rec.Profile)
	}
	if st.Installed && !st.OnPath {
		st.Line = s.pathLine(filepath.Dir(path))
		if !asked && s.onPathEnv(filepath.Dir(path)) {
			st.OnPath = true
			st.Line = ""
		}
	}
	return st
}

func (s Setup) onPathEnv(dir string) bool {
	for _, kv := range s.Env {
		if strings.HasPrefix(kv, "PATH=") {
			for _, p := range filepath.SplitList(kv[len("PATH="):]) {
				if p == dir {
					return true
				}
			}
		}
	}
	return false
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), ".yass-new-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o755); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, to); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func (s Setup) addToProfile(dir string) (string, error) {
	file := s.profile()
	line := s.pathLine(dir)
	if file == "" || line == "" {
		return "", nil
	}
	existing, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.Contains(string(existing), marker) {
		return file, nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	block := marker + "\n" + line + "\n"
	if len(existing) > 0 {
		block = "\n" + block
		if !bytes.HasSuffix(existing, []byte("\n")) {
			block = "\n" + block
		}
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(block); err != nil {
		f.Close()
		return "", err
	}
	return file, f.Close()
}

func (s Setup) dropFromProfile(file string) error {
	if file == "" {
		return nil
	}
	text, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(string(text), "\n")
	kept := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == marker {
			if n := len(kept); n > 0 && kept[n-1] == "" {
				kept = kept[:n-1]
			}
			i++
			continue
		}
		kept = append(kept, lines[i])
	}
	out := strings.Join(kept, "\n")
	if strings.TrimSpace(out) == "" && filepath.Base(file) == "yass.fish" {
		return os.Remove(file)
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(out), info.Mode().Perm())
}

func (s Setup) Install() (Status, error) {
	if !s.carried() {
		return s.Status(), errors.New("this copy of the app does not carry the yass command")
	}
	rec := s.loadRecord()
	path := s.find()
	target := s.dir()
	copyIn := path == ""
	if path != "" {
		target = filepath.Dir(real(path))
		if rec.Dir == "" || real(rec.Dir) != target {
			return s.Status(), nil
		}
		have := s.versionOf(path)
		copyIn = !update.Same(have, s.Bundled) && !update.Newer(have, s.Bundled)
	}
	if copyIn {
		if err := os.MkdirAll(target, 0o755); err != nil {
			return s.Status(), err
		}
		for _, name := range s.files() {
			if err := copyFile(s.Sources[name], filepath.Join(target, name)); err != nil {
				return s.Status(), err
			}
		}
		rec.Dir = target
	}
	if got, _ := s.resolve(); got == "" || filepath.Dir(real(got)) != real(target) {
		file, err := s.addToProfile(target)
		if err != nil {
			_ = s.saveRecord(rec)
			return s.Status(), err
		}
		if file != "" {
			rec.Profile = file
		}
	}
	if err := s.saveRecord(rec); err != nil {
		return s.Status(), err
	}
	return s.Status(), nil
}

func (s Setup) Remove() (Status, error) {
	rec := s.loadRecord()
	if rec.Dir != "" {
		for _, name := range s.files() {
			if err := os.Remove(filepath.Join(rec.Dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return s.Status(), err
			}
		}
	}
	if err := s.dropFromProfile(rec.Profile); err != nil {
		return s.Status(), err
	}
	if err := os.Remove(s.recordPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return s.Status(), err
	}
	return s.Status(), nil
}
