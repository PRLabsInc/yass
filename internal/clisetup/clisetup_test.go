package clisetup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testCommand = "yass-clisetup-probe"

func script(t *testing.T, path, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho \"yass "+version+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, shell, bundled string) Setup {
	t.Helper()
	if strings.HasPrefix(shell, "/bin/") {
		if _, err := os.Stat(shell); err != nil {
			t.Skipf("%s is not on this machine", shell)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	src := filepath.Join(root, "bundle")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, name := range []string{testCommand, "yassd-linux-amd64", "yassd-linux-arm64"} {
		script(t, filepath.Join(src, name), bundled)
		sources[name] = filepath.Join(src, name)
	}
	return Setup{
		Home:    home,
		Data:    filepath.Join(root, "data"),
		Shell:   shell,
		Bundled: bundled,
		Sources: sources,
		Command: testCommand,
		Env:     []string{"PATH=/usr/bin:/bin"},
		Timeout: 20 * time.Second,
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestInstallOnZshAddsThePathLineOnceAndTheShellFindsTheCommand(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	rc := filepath.Join(s.Home, ".zshrc")
	if err := os.WriteFile(rc, []byte("alias ll='ls -l'"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(s.Home, ".local", "bin", testCommand)
	if !st.Installed || st.Path != want || st.Version != "v0.1.8" || !st.OnPath || !st.Managed || st.Outdated || st.Shell != "zsh" || st.Profile != "~/.zshrc" || st.Line != "" {
		t.Fatalf("unexpected status %+v", st)
	}
	for _, name := range s.files() {
		info, err := os.Stat(filepath.Join(s.Home, ".local", "bin", name))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s not installed as an executable: %v", name, err)
		}
	}
	got := read(t, rc)
	if got != "alias ll='ls -l'\n\n"+marker+"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n" {
		t.Fatalf("unexpected .zshrc:\n%q", got)
	}
	info, _ := os.Stat(rc)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf(".zshrc mode changed to %v", info.Mode().Perm())
	}
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if read(t, rc) != got {
		t.Fatalf("a second install changed .zshrc:\n%q", read(t, rc))
	}
}

func TestInstallLeavesTheProfileAloneWhenTheFolderIsAlreadyOnThePath(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	rc := filepath.Join(s.Home, ".zshrc")
	before := "export PATH=\"$HOME/.local/bin:$PATH\"\n"
	if err := os.WriteFile(rc, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !st.OnPath || st.Profile != "" || read(t, rc) != before {
		t.Fatalf("profile was touched: %+v\n%q", st, read(t, rc))
	}
}

func TestInstallOnBashUsesTheProfileBashReads(t *testing.T) {
	s := fixture(t, "/bin/bash", "v0.1.8")
	profile := filepath.Join(s.Home, ".profile")
	if err := os.WriteFile(profile, []byte("export EDITOR=vi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !st.OnPath || st.Profile != "~/.profile" || st.Shell != "bash" {
		t.Fatalf("unexpected status %+v", st)
	}
	if read(t, profile) != "export EDITOR=vi\n\n"+marker+"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n" {
		t.Fatalf("unexpected .profile:\n%q", read(t, profile))
	}
	if _, err := os.Stat(filepath.Join(s.Home, ".bash_profile")); err == nil {
		t.Fatal(".bash_profile was created although .profile exists")
	}
}

func TestInstallOnBashCreatesBashProfileWhenThereIsNone(t *testing.T) {
	s := fixture(t, "/bin/bash", "v0.1.8")
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !st.OnPath || st.Profile != "~/.bash_profile" {
		t.Fatalf("unexpected status %+v", st)
	}
	if read(t, filepath.Join(s.Home, ".bash_profile")) != marker+"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n" {
		t.Fatalf("unexpected .bash_profile:\n%q", read(t, filepath.Join(s.Home, ".bash_profile")))
	}
}

func TestInstallOnFishWritesItsOwnConfigFile(t *testing.T) {
	s := fixture(t, "/nonexistent/fish", "v0.1.8")
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(s.Home, ".config", "fish", "conf.d", "yass.fish")
	if read(t, file) != marker+"\nfish_add_path -g \"$HOME/.local/bin\"\n" {
		t.Fatalf("unexpected yass.fish:\n%q", read(t, file))
	}
	if !st.Installed || st.OnPath || st.Shell != "fish" || st.Profile != "~/.config/fish/conf.d/yass.fish" || st.Line != "fish_add_path -g \"$HOME/.local/bin\"" {
		t.Fatalf("unexpected status %+v", st)
	}
	if _, err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("yass.fish is still there after removal")
	}
}

func TestInstallOnAShellItDoesNotKnowEditsNothingAndNamesTheFolder(t *testing.T) {
	s := fixture(t, "/nonexistent/nu", "v0.1.8")
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Installed || st.OnPath || st.Shell != "nu" || st.Profile != "" || st.Line != "" || st.Dir != "~/.local/bin" {
		t.Fatalf("unexpected status %+v", st)
	}
	entries, err := os.ReadDir(s.Home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".local" {
		t.Fatalf("unexpected files in home: %v", entries)
	}
}

func TestInstallReplacesItsOwnOlderCommandAndKeepsANewerOne(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(s.Home, ".local", "bin", testCommand)
	script(t, installed, "v0.1.0")
	if st := s.Status(); !st.Managed || !st.Outdated || st.Version != "v0.1.0" {
		t.Fatalf("older command not seen as outdated: %+v", st)
	}
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "v0.1.8" || st.Outdated || !st.Managed {
		t.Fatalf("its own older command was not replaced: %+v", st)
	}
	script(t, installed, "v9.0.0")
	st, err = s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "v9.0.0" || st.Outdated {
		t.Fatalf("newer command was replaced: %+v", st)
	}
}

func TestInstallNeverTouchesACommandItDidNotInstall(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	elsewhere := filepath.Join(filepath.Dir(s.Home), "elsewhere")
	theirs := filepath.Join(elsewhere, testCommand)
	script(t, theirs, "v0.1.0")
	before := read(t, theirs)
	s.Known = []string{theirs}
	st, err := s.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Installed || st.Managed || !st.Outdated || st.Version != "v0.1.0" || st.Path != theirs {
		t.Fatalf("unexpected status %+v", st)
	}
	if read(t, theirs) != before {
		t.Fatal("a command the app did not install was overwritten")
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the other folder was written to: %v %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(s.Home, ".local")); err == nil {
		t.Fatal("a second copy was installed beside an existing command")
	}
	if _, err := os.Stat(filepath.Join(s.Home, ".zshrc")); err == nil {
		t.Fatal(".zshrc was written although nothing was installed")
	}
}

func TestRemovePutsTheProfileBackAndDeletesOnlyWhatTheAppInstalled(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	rc := filepath.Join(s.Home, ".zshrc")
	before := "alias ll='ls -l'\nexport EDITOR=vi\n"
	if err := os.WriteFile(rc, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(s.Home, ".local", "bin", "other-tool")
	script(t, other, "v1.0.0")
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	st, err := s.Remove()
	if err != nil {
		t.Fatal(err)
	}
	if st.Installed || st.OnPath || st.Profile != "" || st.Managed {
		t.Fatalf("unexpected status after removal %+v", st)
	}
	if read(t, rc) != before {
		t.Fatalf(".zshrc not restored:\n%q", read(t, rc))
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("another tool in the same folder was deleted")
	}
	if _, err := os.Stat(s.recordPath()); err == nil {
		t.Fatal("the install record is still there")
	}
}

func TestRemoveKeepsACommandTheAppDidNotInstall(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	installed := filepath.Join(s.Home, ".local", "bin", testCommand)
	script(t, installed, "v0.1.0")
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(installed); err != nil {
		t.Fatal("a command the app did not install was deleted")
	}
}

func TestStatusWithoutABundledCommand(t *testing.T) {
	s := fixture(t, "/bin/zsh", "v0.1.8")
	s.Sources = nil
	st := s.Status()
	if st.Carried || st.Installed {
		t.Fatalf("unexpected status %+v", st)
	}
	if _, err := s.Install(); err == nil {
		t.Fatal("install worked without a bundled command")
	}
}
