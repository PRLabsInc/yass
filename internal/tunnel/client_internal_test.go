package tunnel

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
	"golang.org/x/crypto/ssh"
)

func TestValidateSandboxID(t *testing.T) {
	for _, id := range []string{"yx_1a2b3c4d", "abc", "A.b-c_9"} {
		if err := validateSandboxID(id); err != nil {
			t.Fatalf("validateSandboxID(%q) = %v, want nil", id, err)
		}
	}
	for _, id := range []string{"", "a b", "x; rm -rf /", "$(id)", "`id`", "a'b", "a\nb", "-rm", "a/b", "a|b", "a&b", strings.Repeat("a", 129)} {
		if err := validateSandboxID(id); err == nil {
			t.Fatalf("validateSandboxID(%q) = nil, want error", id)
		}
	}
}

func TestExecArgsRejectUnsafeSandboxID(t *testing.T) {
	if _, err := loopbackExecArgs("x; touch /tmp/pwned", 6080); err == nil {
		t.Fatalf("loopbackExecArgs accepted a shell metacharacter id")
	}
	if _, err := shellExecArgs("$(touch /tmp/pwned)"); err == nil {
		t.Fatalf("shellExecArgs accepted a command substitution id")
	}
	if _, err := loopbackExecArgs("yx_1a2b3c4d", 0); err == nil {
		t.Fatalf("loopbackExecArgs accepted port 0")
	}
	if _, err := loopbackExecArgs("yx_1a2b3c4d", 70000); err == nil {
		t.Fatalf("loopbackExecArgs accepted port 70000")
	}
}

func TestExecArgsQuoteContainerName(t *testing.T) {
	got, err := loopbackExecArgs("yx_1a2b3c4d", 6080)
	if err != nil {
		t.Fatalf("loopbackExecArgs: %v", err)
	}
	want := "exec -i 'yass-yx_1a2b3c4d' sh -c 'if command -v socat >/dev/null 2>&1; then exec socat - TCP:127.0.0.1:6080; else exec nc 127.0.0.1 6080; fi'"
	if got != want {
		t.Fatalf("loopbackExecArgs = %q, want %q", got, want)
	}
	got, err = shellExecArgs("yx_1a2b3c4d")
	if err != nil {
		t.Fatalf("shellExecArgs: %v", err)
	}
	if got != "exec -it -w /workspace 'yass-yx_1a2b3c4d' /bin/bash" {
		t.Fatalf("shellExecArgs = %q", got)
	}
}

func TestShellQuoteSurvivesShell(t *testing.T) {
	for _, in := range []string{"plain", "a b", "it's", "$(id)", "`id`", "a;b|c&d", "a\nb", `back\slash`, `"dq"`, "''"} {
		out, err := exec.Command("sh", "-c", "printf %s "+shellQuote(in)).Output()
		if err != nil {
			t.Fatalf("sh for %q: %v", in, err)
		}
		if string(out) != in {
			t.Fatalf("shellQuote(%q) round-tripped as %q", in, out)
		}
	}
}

func TestStartLoopbackForwardRejectsUnsafeSandboxID(t *testing.T) {
	c := &Client{}
	if _, err := c.StartLoopbackForward(t.Context(), "x; id", 6080, 0); err == nil {
		t.Fatalf("StartLoopbackForward accepted an unsafe sandbox id")
	}
}

func TestInteractiveShellRejectsUnsafeSandboxID(t *testing.T) {
	c := &Client{}
	if err := c.InteractiveShell(t.Context(), "x; id"); err == nil || !strings.Contains(err.Error(), "invalid sandbox id") {
		t.Fatalf("InteractiveShell error = %v, want invalid sandbox id", err)
	}
}

func TestWatchSignalsStopJoinsGoroutine(t *testing.T) {
	sigCh := make(chan os.Signal)
	handled := make(chan struct{})
	exited := make(chan struct{})
	stop := watchSignals(sigCh, func() { handled <- struct{}{} })

	sigCh <- syscall.SIGWINCH
	<-handled
	sigCh <- syscall.SIGWINCH
	<-handled

	go func() {
		stop()
		close(exited)
	}()
	<-exited

	select {
	case sigCh <- syscall.SIGWINCH:
		t.Fatalf("a signal was received after stop returned: the goroutine is still running")
	default:
	}
	stop()
}

func swapAgentDial(t *testing.T) net.Conn {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SSH_AUTH_SOCK", "fake-agent")
	clientEnd, agentEnd := net.Pipe()
	prev := dialAgent
	dialAgent = func(sock string) (net.Conn, error) {
		if sock != "fake-agent" {
			return nil, errors.New("unexpected agent socket " + sock)
		}
		return clientEnd, nil
	}
	t.Cleanup(func() {
		dialAgent = prev
		_ = agentEnd.Close()
		_ = clientEnd.Close()
	})
	return agentEnd
}

func assertClosed(t *testing.T, agentEnd net.Conn) {
	t.Helper()
	if _, err := agentEnd.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("agent connection read = %v, want io.EOF from a closed connection", err)
	}
}

func TestBuildAuthMethodsReturnsAgentConnForClosing(t *testing.T) {
	agentEnd := swapAgentDial(t)
	methods, closer, err := buildAuthMethods("")
	if err != nil {
		t.Fatalf("buildAuthMethods: %v", err)
	}
	if len(methods) != 1 || closer == nil {
		t.Fatalf("methods=%d closer=%v, want 1 method and a closer", len(methods), closer)
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("close agent conn: %v", err)
	}
	assertClosed(t, agentEnd)
}

func TestBuildAuthMethodsClosesAgentOnIdentityError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, closer, err := buildAuthMethods(filepath.Join(t.TempDir(), "missing")); err == nil || closer != nil {
		t.Fatalf("err=%v closer=%v, want an error and no closer", err, closer)
	}
}

func TestDialSSHClosesAgentConnOnFailure(t *testing.T) {
	agentEnd := swapAgentDial(t)
	prev := sshDial
	sshDial = func(network, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
		if addr != "203.0.113.9:2222" || cfg.User != "root" || len(cfg.Auth) != 1 {
			t.Errorf("unexpected dial: addr=%s user=%s auths=%d", addr, cfg.User, len(cfg.Auth))
		}
		return nil, errors.New("dial refused")
	}
	t.Cleanup(func() { sshDial = prev })

	if _, err := DialSSH(config.ServerConfig{Host: "203.0.113.9", Port: 2222}); err == nil || !strings.Contains(err.Error(), "dial refused") {
		t.Fatalf("DialSSH error = %v, want dial refused", err)
	}
	assertClosed(t, agentEnd)
}

func TestDialSSHClosesAgentConnOnSuccess(t *testing.T) {
	agentEnd := swapAgentDial(t)
	prev := sshDial
	sshDial = func(network, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
		return &ssh.Client{}, nil
	}
	t.Cleanup(func() { sshDial = prev })

	c, err := DialSSH(config.ServerConfig{Host: "203.0.113.9"})
	if err != nil || c == nil {
		t.Fatalf("DialSSH = %v, %v", c, err)
	}
	assertClosed(t, agentEnd)
}

func assertPreferred(t *testing.T, got []string, first ...string) {
	t.Helper()
	supported := ssh.SupportedAlgorithms().HostKeys
	if len(got) != len(supported) {
		t.Fatalf("algorithms = %v, want all %d supported host key algorithms", got, len(supported))
	}
	if !reflect.DeepEqual(got[:len(first)], first) {
		t.Fatalf("algorithms start with %v, want %v", got[:len(first)], first)
	}
	for _, algo := range supported {
		if !slices.Contains(got, algo) {
			t.Fatalf("algorithms %v dropped %s, so a changed key type could not reach the pin check", got, algo)
		}
	}
}

func TestDialSSHPrefersPinnedHostKeyType(t *testing.T) {
	swapAgentDial(t)
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := TOFUHostKeyCallback("")("203.0.113.9:22", &net.TCPAddr{}, key); err != nil {
		t.Fatalf("pin: %v", err)
	}

	var got []string
	prev := sshDial
	sshDial = func(network, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
		got = cfg.HostKeyAlgorithms
		return nil, errors.New("stop")
	}
	t.Cleanup(func() { sshDial = prev })

	_, _ = DialSSH(config.ServerConfig{Host: "203.0.113.9"})
	assertPreferred(t, got, ssh.KeyAlgoECDSA256)

	got = []string{"sentinel"}
	_, _ = DialSSH(config.ServerConfig{Host: "203.0.113.10"})
	if got != nil {
		t.Fatalf("HostKeyAlgorithms for an unpinned host = %v, want nil", got)
	}
}

func TestPreferredHostKeyAlgorithms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	if got := preferredHostKeyAlgorithms(path, "h:22"); got != nil {
		t.Fatalf("missing file = %v, want nil", got)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := TOFUHostKeyCallback(path)("H:22", &net.TCPAddr{}, edPub); err != nil {
		t.Fatalf("pin: %v", err)
	}
	assertPreferred(t, preferredHostKeyAlgorithms(path, "H:22"), ssh.KeyAlgoED25519)
	if got := preferredHostKeyAlgorithms(path, "other:22"); got != nil {
		t.Fatalf("other host = %v, want nil", got)
	}

	if err := os.WriteFile(path, []byte("rsa:22 ssh-rsa AAAA\ncert:22 made-up-cert-type AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertPreferred(t, preferredHostKeyAlgorithms(path, "rsa:22"), ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
	if got := preferredHostKeyAlgorithms(path, "cert:22"); got != nil {
		t.Fatalf("unmappable pinned type = %v, want nil so the defaults apply", got)
	}
}

func TestExecWaitFollowsTheCommandTimeout(t *testing.T) {
	cases := map[int]time.Duration{
		0:    3 * time.Minute,
		-5:   3 * time.Minute,
		60:   3 * time.Minute,
		600:  12 * time.Minute,
		1800: 32 * time.Minute,
	}
	for in, want := range cases {
		if got := execWait(in); got != want {
			t.Fatalf("execWait(%d) = %s, want %s", in, got, want)
		}
	}
}

func TestExecOutlastsTheGeneralRequestLimit(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exit_code":0,"stdout":"done"}`))
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	limit := 50 * time.Millisecond
	c := &Client{srv: config.ServerConfig{}, httpClient: &http.Client{Transport: tr, Timeout: limit}}

	if _, err := c.ListSandboxes(context.Background()); err == nil {
		t.Fatal("an ordinary request must still stop at the general limit")
	}
	go func() {
		time.Sleep(4 * limit)
		close(release)
	}()
	res, err := c.Exec(context.Background(), "box", protocol.ExecRequest{Command: "true", TimeoutSeconds: 1})
	if err != nil || res.Stdout != "done" {
		t.Fatalf("exec was cut at the general limit: %v %+v", err, res)
	}
}
