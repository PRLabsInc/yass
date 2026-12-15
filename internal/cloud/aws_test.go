package cloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/bootstrap"
	"github.com/PRLabsInc/yass/internal/config"
)

type awsCall struct {
	args   []string
	ctxErr error
}

type fakeAWS struct {
	calls          []awsCall
	existingGroups map[string]string
	fail           map[string]error
	waitedFor      []string
	bootstrapOpts  []bootstrap.Options
	bootstrapErr   error
	cancel         context.CancelFunc
}

func (f *fakeAWS) run(ctx context.Context, profile, region string, args ...string) (string, error) {
	f.calls = append(f.calls, awsCall{args: append([]string{profile, region}, args...), ctxErr: ctx.Err()})
	sub := args[1]
	if err := f.fail[sub]; err != nil {
		return "", err
	}
	switch sub {
	case "describe-images":
		return "ami-0abc", nil
	case "create-key-pair":
		return "KEY-MATERIAL", nil
	case "describe-security-groups":
		for i, a := range args {
			if a == "--filters" {
				name := strings.TrimPrefix(args[i+1], "Name=group-name,Values=")
				if id, ok := f.existingGroups[name]; ok {
					return id, nil
				}
			}
		}
		return "None", nil
	case "create-security-group":
		return "sg-new", nil
	case "run-instances":
		return "i-0123456789abcdef0", nil
	case "describe-instances":
		return "198.51.100.20", nil
	}
	return "", nil
}

func (f *fakeAWS) bootstrap(ctx context.Context, opts bootstrap.Options) (*config.ServerConfig, error) {
	f.bootstrapOpts = append(f.bootstrapOpts, opts)
	srv := config.ServerConfig{Name: opts.Name, Host: opts.Host, Port: opts.Port, User: opts.User, Identity: opts.Identity, DaemonPort: 7742, Token: "yass_tok"}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	cfg.Servers[srv.Name] = srv
	cfg.ActiveServer = srv.Name
	if err := config.Save(cfg); err != nil {
		return nil, err
	}
	if f.cancel != nil {
		f.cancel()
	}
	if f.bootstrapErr != nil {
		return nil, f.bootstrapErr
	}
	return &srv, nil
}

func (f *fakeAWS) find(sub string) []awsCall {
	var out []awsCall
	for _, c := range f.calls {
		if c.args[3] == sub {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAWS) flag(t *testing.T, sub, name string) string {
	t.Helper()
	calls := f.find(sub)
	if len(calls) != 1 {
		t.Fatalf("%s was called %d times, want 1", sub, len(calls))
	}
	for i, a := range calls[0].args {
		if a == name {
			return calls[0].args[i+1]
		}
	}
	t.Fatalf("%s has no %s flag: %v", sub, name, calls[0].args)
	return ""
}

func installFakeAWS(t *testing.T) *fakeAWS {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &fakeAWS{existingGroups: map[string]string{}, fail: map[string]error{}}
	prevLook, prevRun, prevWait, prevBoot := awsLookPath, awsRun, awsWaitSSH, awsBootstrap
	awsLookPath = func(string) (string, error) { return "/fake/aws", nil }
	awsRun = f.run
	awsWaitSSH = func(_ context.Context, addr string) { f.waitedFor = append(f.waitedFor, addr) }
	awsBootstrap = f.bootstrap
	t.Cleanup(func() { awsLookPath, awsRun, awsWaitSSH, awsBootstrap = prevLook, prevRun, prevWait, prevBoot })
	return f
}

func TestSSHIngress(t *testing.T) {
	cases := []struct {
		in, cidr, group string
	}{
		{"", "0.0.0.0/0", "yass-ssh-sg"},
		{"  ", "0.0.0.0/0", "yass-ssh-sg"},
		{"0.0.0.0/0", "0.0.0.0/0", "yass-ssh-sg"},
		{"203.0.113.7", "203.0.113.7/32", "yass-ssh-203-0-113-7-32"},
		{"203.0.113.7/32", "203.0.113.7/32", "yass-ssh-203-0-113-7-32"},
		{"203.0.113.77/24", "203.0.113.0/24", "yass-ssh-203-0-113-0-24"},
	}
	for _, tc := range cases {
		cidr, group, err := sshIngress(tc.in)
		if err != nil || cidr != tc.cidr || group != tc.group {
			t.Fatalf("sshIngress(%q) = %q, %q, %v; want %q, %q", tc.in, cidr, group, err, tc.cidr, tc.group)
		}
	}
	for _, in := range []string{"not-an-ip", "203.0.113.7/33", "2001:db8::1", "2001:db8::/32", "203.0.113.7 --cidr 0.0.0.0/0", "1.2.3"} {
		if cidr, group, err := sshIngress(in); err == nil {
			t.Fatalf("sshIngress(%q) = %q, %q; want an error", in, cidr, group)
		}
	}
}

func TestLaunchAWSRejectsInvalidSSHFromBeforeCallingAWS(t *testing.T) {
	f := installFakeAWS(t)
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", SSHFrom: "nope"}); err == nil {
		t.Fatalf("LaunchAWS accepted an invalid SSH source")
	}
	if len(f.calls) != 0 {
		t.Fatalf("aws was called before validating the SSH source: %v", f.calls)
	}
}

func TestLaunchAWSRestrictsSSHToGivenCIDR(t *testing.T) {
	f := installFakeAWS(t)
	srv, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", Region: "us-east-1", Profile: "dev", SSHFrom: "203.0.113.7"})
	if err != nil {
		t.Fatalf("LaunchAWS: %v", err)
	}
	if got := f.flag(t, "create-security-group", "--group-name"); got != "yass-ssh-203-0-113-7-32" {
		t.Fatalf("security group name = %q", got)
	}
	if got := f.flag(t, "authorize-security-group-ingress", "--cidr"); got != "203.0.113.7/32" {
		t.Fatalf("ingress cidr = %q", got)
	}
	if got := f.flag(t, "authorize-security-group-ingress", "--group-id"); got != "sg-new" {
		t.Fatalf("ingress group = %q", got)
	}
	if got := f.flag(t, "run-instances", "--security-group-ids"); got != "sg-new" {
		t.Fatalf("instance security group = %q", got)
	}
	for _, c := range f.calls {
		for _, a := range c.args {
			if strings.Contains(a, "0.0.0.0/0") || a == "yass-ssh-sg" {
				t.Fatalf("restricted launch touched the open group or CIDR: %v", c.args)
			}
		}
	}
	if len(f.find("terminate-instances")) != 0 {
		t.Fatalf("a successful launch terminated the instance")
	}
	if srv.InstanceID != "i-0123456789abcdef0" || srv.Provider != "aws" || srv.Region != "us-east-1" || srv.AWSProfile != "dev" {
		t.Fatalf("returned server = %+v", srv)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved := cfg.Servers["box"]; saved.InstanceID != "i-0123456789abcdef0" || saved.Host != "198.51.100.20" || cfg.ActiveServer != "box" {
		t.Fatalf("saved config = %+v active=%q", saved, cfg.ActiveServer)
	}
	if len(f.waitedFor) != 1 || f.waitedFor[0] != "198.51.100.20:22" {
		t.Fatalf("waited for %v", f.waitedFor)
	}
	home, _ := os.UserHomeDir()
	keyPath := filepath.Join(home, ".ssh", "yass-key-us-east-1.pem")
	if len(f.bootstrapOpts) != 1 || f.bootstrapOpts[0].Identity != keyPath || f.bootstrapOpts[0].User != "ubuntu" {
		t.Fatalf("bootstrap options = %+v", f.bootstrapOpts)
	}
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0o400 {
		t.Fatalf("key file: %v %v", info, err)
	}
}

func TestLaunchAWSReauthorizesExistingRestrictedGroup(t *testing.T) {
	f := installFakeAWS(t)
	f.existingGroups["yass-ssh-203-0-113-0-24"] = "sg-old"
	f.fail["authorize-security-group-ingress"] = errors.New("aws ec2 authorize-security-group-ingress: exit status 254 (An error occurred (InvalidPermission.Duplicate) when calling the AuthorizeSecurityGroupIngress operation)")
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", SSHFrom: "203.0.113.9/24"}); err != nil {
		t.Fatalf("LaunchAWS: %v", err)
	}
	if len(f.find("create-security-group")) != 0 {
		t.Fatalf("an existing group was created again")
	}
	if got := f.flag(t, "authorize-security-group-ingress", "--cidr"); got != "203.0.113.0/24" {
		t.Fatalf("ingress cidr = %q", got)
	}
	if got := f.flag(t, "run-instances", "--security-group-ids"); got != "sg-old" {
		t.Fatalf("instance security group = %q", got)
	}
}

func TestLaunchAWSDefaultKeepsOpenGroupBehavior(t *testing.T) {
	f := installFakeAWS(t)
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box"}); err != nil {
		t.Fatalf("LaunchAWS: %v", err)
	}
	if got := f.flag(t, "create-security-group", "--group-name"); got != "yass-ssh-sg" {
		t.Fatalf("security group name = %q", got)
	}
	if got := f.flag(t, "authorize-security-group-ingress", "--cidr"); got != "0.0.0.0/0" {
		t.Fatalf("ingress cidr = %q", got)
	}
}

func TestLaunchAWSDoesNotReopenExistingOpenGroup(t *testing.T) {
	f := installFakeAWS(t)
	f.existingGroups["yass-ssh-sg"] = "sg-legacy"
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box"}); err != nil {
		t.Fatalf("LaunchAWS: %v", err)
	}
	if n := len(f.find("authorize-security-group-ingress")); n != 0 {
		t.Fatalf("existing open group was re-authorized %d times", n)
	}
	if got := f.flag(t, "run-instances", "--security-group-ids"); got != "sg-legacy" {
		t.Fatalf("instance security group = %q", got)
	}
}

func TestLaunchAWSFailsBeforeLaunchWhenIngressCannotBeSet(t *testing.T) {
	f := installFakeAWS(t)
	f.fail["authorize-security-group-ingress"] = errors.New("UnauthorizedOperation")
	_, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", SSHFrom: "203.0.113.7/32"})
	if err == nil || !strings.Contains(err.Error(), "UnauthorizedOperation") || !strings.Contains(err.Error(), "203.0.113.7/32") {
		t.Fatalf("LaunchAWS error = %v", err)
	}
	if len(f.find("run-instances")) != 0 {
		t.Fatalf("an instance was launched without working SSH ingress")
	}
}

func TestLaunchAWSTerminatesInstanceWhenBootstrapFails(t *testing.T) {
	f := installFakeAWS(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["earlier"] = config.ServerConfig{Name: "earlier", Host: "192.0.2.1"}
	cfg.ActiveServer = "earlier"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.cancel = cancel
	f.bootstrapErr = errors.New("yassd health check failed")

	_, err = LaunchAWS(ctx, AWSOptions{Name: "box", Region: "eu-west-1", Profile: "dev"})
	if err == nil {
		t.Fatalf("LaunchAWS succeeded despite a bootstrap failure")
	}
	if !errors.Is(err, f.bootstrapErr) {
		t.Fatalf("error %v does not wrap the bootstrap failure", err)
	}
	for _, want := range []string{"i-0123456789abcdef0", "eu-west-1", "was terminated"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
	term := f.find("terminate-instances")
	if len(term) != 1 {
		t.Fatalf("terminate-instances called %d times, want 1", len(term))
	}
	if got := strings.Join(term[0].args, " "); got != "dev eu-west-1 ec2 terminate-instances --instance-ids i-0123456789abcdef0" {
		t.Fatalf("terminate call = %q", got)
	}
	if term[0].ctxErr != nil {
		t.Fatalf("terminate ran with a cancelled context: %v", term[0].ctxErr)
	}

	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Servers["box"]; ok {
		t.Fatalf("the failed server is still in the config: %+v", cfg.Servers["box"])
	}
	if cfg.ActiveServer != "earlier" || cfg.Servers["earlier"].Host != "192.0.2.1" {
		t.Fatalf("config after failure: active=%q servers=%+v", cfg.ActiveServer, cfg.Servers)
	}
}

func TestLaunchAWSRestoresReplacedServerEntryWhenBootstrapFails(t *testing.T) {
	f := installFakeAWS(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["box"] = config.ServerConfig{Name: "box", Host: "192.0.2.50", InstanceID: "i-old", Provider: "aws"}
	cfg.ActiveServer = "box"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	f.bootstrapErr = errors.New("install failed")
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box"}); err == nil {
		t.Fatalf("LaunchAWS succeeded despite a bootstrap failure")
	}
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Servers["box"]; got.Host != "192.0.2.50" || got.InstanceID != "i-old" || cfg.ActiveServer != "box" {
		t.Fatalf("earlier entry was not restored: %+v active=%q", got, cfg.ActiveServer)
	}
}

func TestLaunchAWSTerminatesInstanceWhenItNeverRuns(t *testing.T) {
	f := installFakeAWS(t)
	f.fail["wait"] = errors.New("waiter timed out")
	_, err := LaunchAWS(context.Background(), AWSOptions{Name: "box"})
	if err == nil || !strings.Contains(err.Error(), "waiter timed out") || !strings.Contains(err.Error(), "i-0123456789abcdef0") {
		t.Fatalf("LaunchAWS error = %v", err)
	}
	if len(f.find("terminate-instances")) != 1 {
		t.Fatalf("the instance was not terminated")
	}
	if len(f.bootstrapOpts) != 0 {
		t.Fatalf("bootstrap ran for an instance that never started")
	}
}

func TestLaunchAWSReportsInstanceWhenTerminateFails(t *testing.T) {
	f := installFakeAWS(t)
	f.bootstrapErr = errors.New("install failed")
	f.fail["terminate-instances"] = errors.New("AccessDenied")
	_, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", Region: "us-west-2", Profile: "dev"})
	if err == nil {
		t.Fatalf("LaunchAWS succeeded despite a bootstrap failure")
	}
	for _, want := range []string{"install failed", "AccessDenied", "STILL RUNNING", "aws --profile dev --region us-west-2 ec2 terminate-instances --instance-ids i-0123456789abcdef0"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
}

func TestLaunchAWSDoesNotTerminateWhenLaunchItselfFails(t *testing.T) {
	f := installFakeAWS(t)
	f.fail["run-instances"] = errors.New("InsufficientInstanceCapacity")
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box"}); err == nil || !strings.Contains(err.Error(), "InsufficientInstanceCapacity") {
		t.Fatalf("LaunchAWS error = %v", err)
	}
	if len(f.find("terminate-instances")) != 0 {
		t.Fatalf("terminate was called without an instance")
	}
}

func TestWaitForSSHReturnsAtOnceWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	waitForSSH(ctx, "192.0.2.1:22")
}
