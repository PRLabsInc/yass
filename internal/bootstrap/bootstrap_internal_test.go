package bootstrap

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type recordedExec struct {
	cmds  []string
	stdin [][]byte
	out   string
	err   error
}

func (r *recordedExec) run(cmd string, stdin io.Reader) (string, error) {
	r.cmds = append(r.cmds, cmd)
	var data []byte
	if stdin != nil {
		data, _ = io.ReadAll(stdin)
	}
	r.stdin = append(r.stdin, data)
	return r.out, r.err
}

func TestUploadTempUsesMktempAndReturnsValidatedPath(t *testing.T) {
	rec := &recordedExec{out: "/tmp/yassd.Ab3dE9xYz0\n"}
	got, err := uploadTemp(rec.run, []byte("binary-bytes"))
	if err != nil {
		t.Fatalf("uploadTemp: %v", err)
	}
	if got != "/tmp/yassd.Ab3dE9xYz0" {
		t.Fatalf("uploadTemp path = %q", got)
	}
	if len(rec.cmds) != 1 || !strings.Contains(rec.cmds[0], "mktemp /tmp/yassd.XXXXXXXXXX") || !strings.Contains(rec.cmds[0], `cat > "$p"`) {
		t.Fatalf("upload command = %q", rec.cmds)
	}
	if strings.Contains(rec.cmds[0], "yassd.new") {
		t.Fatalf("upload command still uses the predictable path: %q", rec.cmds[0])
	}
	if string(rec.stdin[0]) != "binary-bytes" {
		t.Fatalf("uploaded bytes = %q", rec.stdin[0])
	}
}

func TestUploadTempRejectsUnexpectedRemotePath(t *testing.T) {
	for _, out := range []string{"", "/tmp/yassd.new", "/etc/passwd", "/tmp/yassd.Ab3dE9xYz0; rm -rf /", "/tmp/yassd.Ab3dE9xYz0\n/tmp/x", "/tmp/yassd.$(id)xxxx", "/tmp/../etc/yassd.Ab3dE9xYz0"} {
		rec := &recordedExec{out: out}
		if got, err := uploadTemp(rec.run, []byte("x")); err == nil {
			t.Fatalf("uploadTemp accepted remote output %q as %q", out, got)
		}
	}
	rec := &recordedExec{err: errors.New("boom")}
	if _, err := uploadTemp(rec.run, []byte("x")); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("uploadTemp error = %v, want boom", err)
	}
}

func TestUploadTempCommandCreatesPrivateRandomFile(t *testing.T) {
	dir := t.TempDir()
	shim := "mktemp() { command mktemp " + shellQuote(filepath.Join(dir, "yassd.XXXXXXXXXX")) + "; }\n"
	run := func() string {
		cmd := exec.Command("sh", "-c", shim+uploadTempCommand)
		cmd.Stdin = strings.NewReader("payload")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("upload command: %v", err)
		}
		return string(out)
	}
	first, second := run(), run()
	if first == second {
		t.Fatalf("two uploads used the same path %q", first)
	}
	for _, p := range []string{first, second} {
		if filepath.Dir(p) != dir || !uploadedPathPattern.MatchString("/tmp/"+filepath.Base(p)) {
			t.Fatalf("upload path %q does not match the expected mktemp shape", p)
		}
		b, err := os.ReadFile(p)
		if err != nil || string(b) != "payload" {
			t.Fatalf("uploaded file %q = %q, %v", p, b, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("uploaded file mode = %v, want 0600", info.Mode().Perm())
		}
	}
}

func TestUploadTempCommandFailsWhenMktempFails(t *testing.T) {
	cmd := exec.Command("sh", "-c", "mktemp() { return 1; }\n"+uploadTempCommand)
	cmd.Stdin = strings.NewReader("payload")
	out, err := cmd.Output()
	if err == nil || len(out) != 0 {
		t.Fatalf("upload command with failing mktemp: out=%q err=%v, want failure and no path", out, err)
	}
}

func TestRemoveRemoteTempOnlyRemovesValidatedPath(t *testing.T) {
	rec := &recordedExec{}
	removeRemoteTemp(rec.run, "/etc/passwd")
	removeRemoteTemp(rec.run, "")
	if len(rec.cmds) != 0 {
		t.Fatalf("removeRemoteTemp ran %q for an unvalidated path", rec.cmds)
	}
	removeRemoteTemp(rec.run, "/tmp/yassd.Ab3dE9xYz0")
	if len(rec.cmds) != 1 || rec.cmds[0] != "rm -f -- '/tmp/yassd.Ab3dE9xYz0'" {
		t.Fatalf("removeRemoteTemp ran %q", rec.cmds)
	}
}

func shellSyntaxOK(t *testing.T, name, script string) {
	t.Helper()
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s is not valid shell: %v\n%s", name, err, stderr.String())
	}
}

func TestInstallScriptsQuoteThePathsTheyInstall(t *testing.T) {
	remote := remoteInstallScript("/tmp/yassd.Ab3dE9xYz0")
	for _, want := range []string{
		"sudo install -m 0755 '/tmp/yassd.Ab3dE9xYz0' /usr/local/bin/yassd\n",
		"rm -f -- '/tmp/yassd.Ab3dE9xYz0'\n",
		"cat <<'EOF' | sudo tee /etc/systemd/system/yassd.service >/dev/null\n" + systemdUnit + "\nEOF\n",
	} {
		if !strings.Contains(remote, want) {
			t.Fatalf("remote install script is missing %q", want)
		}
	}
	update := remoteUpdateScript("/tmp/yassd.Ab3dE9xYz0")
	if update != "set -e\nsudo install -m 0755 '/tmp/yassd.Ab3dE9xYz0' /usr/local/bin/yassd\nrm -f -- '/tmp/yassd.Ab3dE9xYz0'\nsudo systemctl restart yassd" {
		t.Fatalf("remote update script = %q", update)
	}
	local := localInstallScript(false, `/opt/my "bin"/it's $(id)/yassd`)
	if want := `sudo -n install -m 0755 '/opt/my "bin"/it'\''s $(id)/yassd' /usr/local/bin/yassd` + "\n"; !strings.Contains(local, want) {
		t.Fatalf("local install script is missing %q", want)
	}
	for name, script := range map[string]string{"remote": remote, "update": update, "local": local} {
		if strings.Contains(script, "yassd.new") || strings.Contains(script, "/tmp/gvisor.tar.bz2") {
			t.Fatalf("%s script still uses a predictable temp path", name)
		}
		shellSyntaxOK(t, name, script)
	}
}

func TestShellQuoteSurvivesShell(t *testing.T) {
	for _, in := range []string{"plain", "a b", "it's", "$(id)", "`id`", "a;b|c&d", "a\nb", `back\slash`, `"dq"`} {
		out, err := exec.Command("sh", "-c", "printf %s "+shellQuote(in)).Output()
		if err != nil {
			t.Fatalf("sh for %q: %v", in, err)
		}
		if string(out) != in {
			t.Fatalf("shellQuote(%q) round-tripped as %q", in, out)
		}
	}
}

func TestRemoteAndLocalBootstrapShareIsolationAndGVisorSetup(t *testing.T) {
	remote := remoteInstallScript("/tmp/yassd.Ab3dE9xYz0")
	scripts := map[string]struct {
		script string
		sudo   string
		docker string
	}{
		"remote":    {remote, "sudo", "sudo docker"},
		"local":     {localInstallScript(false, "/usr/local/bin/yassd-src"), "sudo -n", "$DOCKER_BIN"},
		"local-wsl": {localInstallScript(true, "/usr/local/bin/yassd-src"), "sudo -n", "$DOCKER_BIN"},
	}
	for name, tc := range scripts {
		network := isolatedNetworkScript(tc.docker)
		if strings.Count(tc.script, network) != 1 {
			t.Fatalf("%s script does not contain the shared isolated network setup exactly once", name)
		}
		if strings.Count(tc.script, "network create") != 1 {
			t.Fatalf("%s script creates a network outside the shared definition", name)
		}
		gvisor := gvisorInstallScript(tc.sudo)
		if strings.Count(tc.script, gvisor) != 1 {
			t.Fatalf("%s script does not contain the shared gVisor setup exactly once", name)
		}
		if strings.Count(tc.script, "GVISOR_VERSION=") != 1 {
			t.Fatalf("%s script pins gVisor outside the shared definition", name)
		}
		shellSyntaxOK(t, name, tc.script)
	}
	if !strings.Contains(scripts["local-wsl"].script, "ON_WSL=1\n") || !strings.Contains(scripts["local"].script, "ON_WSL=0\n") {
		t.Fatalf("local script does not carry the WSL flag")
	}

	network := isolatedNetworkScript("docker")
	for _, want := range []string{
		"network create --internal --subnet 10.98.0.0/16 --gateway 10.98.0.1",
		"-o com.docker.network.bridge.name=yassbr-iso",
		"-o com.docker.network.bridge.enable_icc=false",
		" yass-isolated ",
	} {
		if !strings.Contains(network, want) {
			t.Fatalf("isolated network setup is missing %q: %s", want, network)
		}
	}

	gvisor := gvisorInstallScript("sudo")
	for _, want := range []string{
		`GVISOR_VERSION="` + gvisorVersion + `"`,
		`EXPECTED_SHA512="` + gvisorSHA512AMD64 + `"`,
		`EXPECTED_SHA512="` + gvisorSHA512ARM64 + `"`,
		"GVISOR_TMP=$(mktemp -d)",
		`sudo tar -xjf "${GVISOR_TMP}/gvisor.tar.bz2" -C /usr/local/bin`,
	} {
		if !strings.Contains(gvisor, want) {
			t.Fatalf("gVisor setup is missing %q", want)
		}
	}
	if strings.Contains(gvisor, "{{SUDO}}") || strings.Contains(gvisorInstallScript("sudo -n"), "sudo tar") {
		t.Fatalf("gVisor setup did not apply the sudo prefix")
	}
	if len(gvisorSHA512AMD64) != 128 || len(gvisorSHA512ARM64) != 128 {
		t.Fatalf("gVisor checksums are not SHA-512 hex digests")
	}
}

func TestResolveLimaRecordsTheVM(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".lima", "yass-vm")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sshConfig := "Host lima-yass-vm\n  IdentityFile \"" + home + "/.lima/_config/user\"\n  User dev\n  Hostname 127.0.0.1\n  Port 60722\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh.config"), []byte(sshConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	opts, err := ResolveLima("yass-vm")
	if err != nil {
		t.Fatal(err)
	}
	want := Options{Name: "yass-vm", Host: "127.0.0.1", Port: 60722, User: "dev", Identity: home + "/.lima/_config/user", Provider: "lima", InstanceID: "yass-vm"}
	if opts != want {
		t.Fatalf("ResolveLima = %+v, want %+v", opts, want)
	}

	opts.Name = "local"
	srv := serverConfigFromOptions(opts)
	if srv.Name != "local" || srv.Provider != "lima" || srv.InstanceID != "yass-vm" || srv.Port != 60722 || srv.DaemonPort != 7742 {
		t.Fatalf("a renamed Lima server must keep the VM name as its instance id: %+v", srv)
	}
}

func TestServerConfigFromOptionsDefaults(t *testing.T) {
	srv := serverConfigFromOptions(Options{Host: "10.0.0.5"})
	if srv.Name != "default" || srv.Port != 22 || srv.User != "root" || srv.DaemonPort != 7742 || srv.Provider != "" || srv.InstanceID != "" {
		t.Fatalf("plain SSH defaults changed: %+v", srv)
	}
}

func TestSetupKeepsOSUpgradesFromRestartingTheServer(t *testing.T) {
	src := remoteInstallScript("/tmp/yassd.Ab3dE9xYz0")
	for _, want := range []string{
		"/etc/needrestart/conf.d/yass.conf",
		`$nrconf{override_rc}{qr(^yassd\.service$)} = 0;`,
		`$nrconf{override_rc}{qr(^docker\.service$)} = 0;`,
		`$nrconf{override_rc}{qr(^containerd\.service$)} = 0;`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("setup script is missing %q", want)
		}
	}
}
