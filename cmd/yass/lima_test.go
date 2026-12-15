package main

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/tunnel"
)

var errDial = errors.New("ssh dial dev@127.0.0.1:60022: connection refused")

type limaFake struct {
	t         *testing.T
	missing   bool
	lists     [][]limaInstance
	listErr   error
	listCalls int
	started   []string
	startErr  error
	dials     []config.ServerConfig
	dialErrs  []error
	waited    int
	notice    bytes.Buffer
}

func installLimaFake(t *testing.T, srv config.ServerConfig) *limaFake {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p, err := config.DefaultPath()
	if err != nil || !strings.HasPrefix(p, home) {
		t.Fatalf("config path %q is not inside the test home %q: %v", p, home, err)
	}
	if srv.Name != "" {
		cfg := &config.Config{ActiveServer: srv.Name, Servers: map[string]config.ServerConfig{srv.Name: srv}}
		if err := config.Save(cfg); err != nil {
			t.Fatal(err)
		}
	}

	f := &limaFake{t: t}
	oldConnect, oldAvailable, oldList, oldStart, oldWait, oldNotice := connectServer, limaAvailable, limaList, limaStart, limaWaitReady, limaNotice
	t.Cleanup(func() {
		connectServer, limaAvailable, limaList, limaStart, limaWaitReady, limaNotice = oldConnect, oldAvailable, oldList, oldStart, oldWait, oldNotice
	})
	connectServer = func(s config.ServerConfig) (*tunnel.Client, error) {
		f.dials = append(f.dials, s)
		if n := len(f.dials); n <= len(f.dialErrs) && f.dialErrs[n-1] != nil {
			return nil, f.dialErrs[n-1]
		}
		return new(tunnel.Client), nil
	}
	limaAvailable = func() bool { return !f.missing }
	limaList = func() ([]limaInstance, error) {
		f.listCalls++
		if f.listErr != nil {
			return nil, f.listErr
		}
		if len(f.lists) == 0 {
			t.Fatalf("limactl list was called with no fake result left")
		}
		out := f.lists[0]
		if len(f.lists) > 1 {
			f.lists = f.lists[1:]
		}
		return out, nil
	}
	limaStart = func(vm string) error {
		f.started = append(f.started, vm)
		return f.startErr
	}
	limaWaitReady = func(*tunnel.Client) { f.waited++ }
	limaNotice = &f.notice
	return f
}

func savedServer(t *testing.T, name string) config.ServerConfig {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := cfg.Servers[name]
	if !ok {
		t.Fatalf("server %q is gone from the config", name)
	}
	return srv
}

func limaServer() config.ServerConfig {
	return config.ServerConfig{Name: "local", Host: "127.0.0.1", Port: 60022, User: "dev", Identity: "/Users/dev/.lima/_config/user", DaemonPort: 7742, Token: "yass_test", Provider: "lima", InstanceID: "yass-vm"}
}

func legacyLimaServer() config.ServerConfig {
	srv := limaServer()
	srv.Provider, srv.InstanceID = "", ""
	return srv
}

func TestConnectActiveStartsAStoppedLimaVMAndDialsAgain(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{
		{{Name: "yass-vm", Status: "Stopped", Port: 60022}, {Name: "other", Status: "Running", Port: 61000}},
		{{Name: "yass-vm", Status: "Running", Port: 60022}, {Name: "other", Status: "Running", Port: 61000}},
	}

	tc, srv, err := connectActive()
	if err != nil || tc == nil {
		t.Fatalf("connectActive failed: %v", err)
	}
	if !reflect.DeepEqual(f.started, []string{"yass-vm"}) {
		t.Fatalf("started %v, want [yass-vm]", f.started)
	}
	if len(f.dials) != 2 {
		t.Fatalf("dialed %d times, want 2", len(f.dials))
	}
	if f.waited != 1 {
		t.Fatalf("waited for the server %d times, want 1", f.waited)
	}
	if got := f.notice.String(); got != "Starting the local VM yass-vm…\n" {
		t.Fatalf("notice = %q", got)
	}
	if srv != limaServer() || savedServer(t, "local") != limaServer() {
		t.Fatalf("an unchanged server must stay as it was: %+v", srv)
	}
}

func TestConnectActiveSavesTheNewPortAfterStartingTheVM(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{
		{{Name: "yass-vm", Status: "Stopped", Port: 0}},
		{{Name: "yass-vm", Status: "Running", Port: 60555}},
	}

	_, srv, err := connectActive()
	if err != nil {
		t.Fatalf("connectActive failed: %v", err)
	}
	if srv.Port != 60555 || f.dials[1].Port != 60555 {
		t.Fatalf("second dial must use the new port: returned %d, dialed %d", srv.Port, f.dials[1].Port)
	}
	want := limaServer()
	want.Port = 60555
	if got := savedServer(t, "local"); got != want {
		t.Fatalf("saved %+v, want %+v", got, want)
	}
}

func TestConnectActiveSavesAChangedPortOfARunningVM(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{{{Name: "yass-vm", Status: "Running", Port: 61234}}}

	_, srv, err := connectActive()
	if err != nil {
		t.Fatalf("connectActive failed: %v", err)
	}
	if len(f.started) != 0 || f.notice.Len() != 0 || f.waited != 0 {
		t.Fatalf("a running VM must not be started: started=%v notice=%q", f.started, f.notice.String())
	}
	if srv.Port != 61234 || savedServer(t, "local").Port != 61234 || f.dials[1].Port != 61234 {
		t.Fatalf("new port was not used and saved: %+v", srv)
	}
	if savedServer(t, "local").Token != "yass_test" {
		t.Fatalf("saving the port lost the rest of the server config")
	}
}

func TestConnectActiveReturnsTheOriginalErrorWhenTheVMIsRunningOnTheSamePort(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{{{Name: "yass-vm", Status: "Running", Port: 60022}}}

	tc, _, err := connectActive()
	if tc != nil || err != errDial {
		t.Fatalf("err = %v, want the original dial error", err)
	}
	if len(f.dials) != 1 || len(f.started) != 0 {
		t.Fatalf("nothing changed, so there must be no start and no second dial: dials=%d started=%v", len(f.dials), f.started)
	}
}

func TestConnectActiveFindsALegacyLimaVMByItsPort(t *testing.T) {
	f := installLimaFake(t, legacyLimaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{
		{{Name: "yass-fresh", Status: "Stopped", Port: 60022}, {Name: "yass-two", Status: "Stopped", Port: 61793}},
		{{Name: "yass-fresh", Status: "Running", Port: 60022}, {Name: "yass-two", Status: "Stopped", Port: 61793}},
	}

	_, srv, err := connectActive()
	if err != nil {
		t.Fatalf("connectActive failed: %v", err)
	}
	if !reflect.DeepEqual(f.started, []string{"yass-fresh"}) {
		t.Fatalf("started %v, want [yass-fresh]", f.started)
	}
	want := legacyLimaServer()
	want.Provider, want.InstanceID = "lima", "yass-fresh"
	if srv != want || savedServer(t, "local") != want {
		t.Fatalf("legacy server must be recorded as Lima VM yass-fresh: returned %+v, saved %+v", srv, savedServer(t, "local"))
	}
}

func TestConnectActiveDoesNotGuessALegacyLimaVM(t *testing.T) {
	cases := map[string][]limaInstance{
		"one VM on another port": {{Name: "only", Status: "Stopped", Port: 61793}},
		"no VM":                  nil,
		"two VMs on the port":    {{Name: "a", Status: "Stopped", Port: 60022}, {Name: "b", Status: "Stopped", Port: 60022}},
	}
	for name, insts := range cases {
		t.Run(name, func(t *testing.T) {
			f := installLimaFake(t, legacyLimaServer())
			f.dialErrs = []error{errDial}
			f.lists = [][]limaInstance{insts}

			tc, _, err := connectActive()
			if tc != nil || err != errDial {
				t.Fatalf("err = %v, want the original dial error", err)
			}
			if len(f.started) != 0 || len(f.dials) != 1 {
				t.Fatalf("must not start or dial again: started=%v dials=%d", f.started, len(f.dials))
			}
			if savedServer(t, "local") != legacyLimaServer() {
				t.Fatalf("config must stay unchanged")
			}
		})
	}
}

func TestLegacyLimaDetection(t *testing.T) {
	base := legacyLimaServer()
	localhost := base
	localhost.Host = "localhost"
	remote := base
	remote.Host = "10.0.0.5"
	otherKey := base
	otherKey.Identity = "/Users/dev/.ssh/id_ed25519"
	aws := base
	aws.Provider = "aws"
	for name, tc := range map[string]struct {
		srv  config.ServerConfig
		want bool
	}{
		"127.0.0.1 with the Lima key": {base, true},
		"localhost with the Lima key": {localhost, true},
		"remote host":                 {remote, false},
		"another key":                 {otherKey, false},
		"another provider":            {aws, false},
	} {
		if got := isLegacyLima(tc.srv); got != tc.want {
			t.Errorf("%s: isLegacyLima = %v, want %v", name, got, tc.want)
		}
	}
}

func TestConnectActiveKeepsTheOriginalErrorWhenLimactlIsMissing(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.missing = true

	tc, srv, err := connectActive()
	if tc != nil || !errors.Is(err, errDial) {
		t.Fatalf("err = %v, want it to wrap the original dial error", err)
	}
	if want := errDial.Error() + " (limactl was not found, so yass could not start the local VM)"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if f.listCalls != 0 || len(f.started) != 0 || len(f.dials) != 1 {
		t.Fatalf("limactl must not run when it is missing")
	}
	if srv.Name != "local" {
		t.Fatalf("the server must be returned with the error, got %+v", srv)
	}
}

func TestConnectActiveKeepsTheOriginalErrorWhenTheVMDoesNotStart(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{{{Name: "yass-vm", Status: "Stopped", Port: 60022}}}
	f.startErr = errors.New("exit status 1: disk is full")

	tc, _, err := connectActive()
	if tc != nil || !errors.Is(err, errDial) {
		t.Fatalf("err = %v, want it to wrap the original dial error", err)
	}
	if want := errDial.Error() + ` (could not start the local VM "yass-vm": exit status 1: disk is full)`; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if len(f.dials) != 1 || f.listCalls != 1 {
		t.Fatalf("must not dial again after a failed start: dials=%d lists=%d", len(f.dials), f.listCalls)
	}
}

func TestConnectActiveKeepsTheOriginalErrorWhenTheVMIsUnknownOrListFails(t *testing.T) {
	f := installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.lists = [][]limaInstance{{{Name: "other", Status: "Running", Port: 60022}}}
	_, _, err := connectActive()
	if want := errDial.Error() + ` (Lima has no VM named "yass-vm")`; !errors.Is(err, errDial) || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}

	f = installLimaFake(t, limaServer())
	f.dialErrs = []error{errDial}
	f.listErr = errors.New("exit status 1")
	_, _, err = connectActive()
	if want := errDial.Error() + " (limactl list failed: exit status 1)"; !errors.Is(err, errDial) || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestConnectActiveNeverCallsLimactlForOtherServers(t *testing.T) {
	remote := config.ServerConfig{Name: "prod", Host: "10.0.0.5", Port: 22, User: "ubuntu", Identity: "/Users/dev/.lima/_config/user", Token: "yass_test"}
	aws := remote
	aws.Host, aws.Provider, aws.InstanceID = "127.0.0.1", "aws", "i-123"
	for name, srv := range map[string]config.ServerConfig{"remote ssh": remote, "aws": aws} {
		t.Run(name, func(t *testing.T) {
			f := installLimaFake(t, srv)
			f.dialErrs = []error{errDial}
			limaAvailable = func() bool {
				t.Fatalf("looked for limactl for a server that is not a Lima VM")
				return false
			}

			tc, got, err := connectActive()
			if tc != nil || err != errDial {
				t.Fatalf("err = %v, want the original dial error", err)
			}
			if f.listCalls != 0 || len(f.started) != 0 || len(f.dials) != 1 || f.notice.Len() != 0 {
				t.Fatalf("limactl ran for a server that is not a Lima VM")
			}
			if got != srv || savedServer(t, "prod") != srv {
				t.Fatalf("server config must stay unchanged")
			}
		})
	}
}

func TestConnectActiveDoesNotTouchLimaWhenTheDialWorks(t *testing.T) {
	f := installLimaFake(t, limaServer())
	tc, srv, err := connectActive()
	if err != nil || tc == nil || srv != limaServer() {
		t.Fatalf("connectActive = %v, %+v", err, srv)
	}
	if f.listCalls != 0 || len(f.dials) != 1 {
		t.Fatalf("a working dial must not run limactl")
	}
}

func TestMCPConnectNamesTheServerAndTheFix(t *testing.T) {
	remote := config.ServerConfig{Name: "prod", Host: "10.0.0.5", Port: 22, User: "ubuntu"}
	f := installLimaFake(t, remote)
	f.dialErrs = []error{errDial}
	c, err := mcpConnect(t.Context())
	if c != nil {
		t.Fatalf("a failed connect must return a nil client")
	}
	if want := `yass could not reach server "prod": ` + errDial.Error() + `. Start the server and call the tool again.`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}

	f = installLimaFake(t, config.ServerConfig{})
	c, err = mcpConnect(t.Context())
	if c != nil || err == nil || !strings.Contains(err.Error(), "run `yass init` first") {
		t.Fatalf("with no server the config error must pass through, got %v", err)
	}
	if len(f.dials) != 0 {
		t.Fatalf("must not dial without a server")
	}

	installLimaFake(t, remote)
	c, err = mcpConnect(t.Context())
	if err != nil || c == nil {
		t.Fatalf("a working connect must return the client: %v", err)
	}
}

func TestParseLimaList(t *testing.T) {
	got := parseLimaList("yass-fresh Running 60722\nyass-two Stopped 61793\n\nbroken line\nodd Stopped notaport\n")
	want := []limaInstance{{Name: "yass-fresh", Status: "Running", Port: 60722}, {Name: "yass-two", Status: "Stopped", Port: 61793}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseLimaList = %+v, want %+v", got, want)
	}
}

func TestLimaInstanceNameUsesInstanceIDThenName(t *testing.T) {
	if got := limaInstanceName(config.ServerConfig{Name: "local", InstanceID: "yass-vm"}); got != "yass-vm" {
		t.Fatalf("got %q, want the instance id", got)
	}
	if got := limaInstanceName(config.ServerConfig{Name: "yass-vm"}); got != "yass-vm" {
		t.Fatalf("got %q, want the name when there is no instance id", got)
	}
}
