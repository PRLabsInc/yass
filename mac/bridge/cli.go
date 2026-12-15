//go:build darwin

package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/appupdate"
	"github.com/PRLabsInc/yass/internal/clisetup"
	"github.com/PRLabsInc/yass/internal/version"
)

type cliState struct {
	mu     sync.Mutex
	status *clisetup.Status
	err    string
}

type cliReport struct {
	clisetup.Status
	Error string `json:"error,omitempty"`
}

func loginShell() string {
	if sh := strings.TrimSpace(os.Getenv("YASS_CLI_SHELL")); sh != "" {
		return sh
	}
	if u, err := user.Current(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "dscl", ".", "-read", "/Users/"+u.Username, "UserShell").Output(); err == nil {
			if f := strings.Fields(string(out)); len(f) == 2 && filepath.IsAbs(f[1]) {
				return f[1]
			}
		}
	}
	if sh := strings.TrimSpace(os.Getenv("SHELL")); filepath.IsAbs(sh) {
		return sh
	}
	return "/bin/zsh"
}

func cliSetup() clisetup.Setup {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	bin := filepath.Dir(exe)
	known := []string{"/usr/local/bin/yass", "/opt/homebrew/bin/yass"}
	if v, ok := os.LookupEnv("YASS_CLI_KNOWN"); ok {
		known = filepath.SplitList(v)
	}
	return clisetup.Setup{
		Home:    home,
		Data:    appupdate.DataDir(),
		Shell:   loginShell(),
		Bundled: version.Version,
		Sources: map[string]string{
			"yass":              filepath.Join(filepath.Dir(bin), "Resources", "bin", "yass"),
			"yassd-linux-amd64": filepath.Join(bin, "yassd-linux-amd64"),
			"yassd-linux-arm64": filepath.Join(bin, "yassd-linux-arm64"),
		},
		Known: known,
		Env:   os.Environ(),
	}
}

func (c *cliState) report(fresh bool) cliReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status == nil || fresh {
		st := cliSetup().Status()
		c.status = &st
	}
	return cliReport{Status: *c.status, Error: c.err}
}

func (c *cliState) run(do func(clisetup.Setup) (clisetup.Status, error)) cliReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := do(cliSetup())
	c.status = &st
	c.err = ""
	if err != nil {
		c.err = err.Error()
	}
	return cliReport{Status: st, Error: c.err}
}

func (c *cliState) ensure() {
	st := c.report(true)
	if !st.Carried {
		return
	}
	missing := !st.Installed
	stale := st.Outdated && st.Managed
	offPath := st.Managed && !st.OnPath && st.Profile == "" && st.Line != ""
	if missing || stale || offPath {
		c.run(clisetup.Setup.Install)
	}
}

func (b *bridge) handleCLI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, b.app.cli.report(r.URL.Query().Get("fresh") == "1"))
}

func (b *bridge) handleCLIInstall(w http.ResponseWriter, r *http.Request) {
	s := b.app.loadSettings()
	s.InstallCLI = true
	_ = b.app.saveSettings(s)
	writeJSON(w, http.StatusOK, b.app.cli.run(clisetup.Setup.Install))
}

func (b *bridge) handleCLIRemove(w http.ResponseWriter, r *http.Request) {
	s := b.app.loadSettings()
	s.InstallCLI = false
	_ = b.app.saveSettings(s)
	writeJSON(w, http.StatusOK, b.app.cli.run(clisetup.Setup.Remove))
}
