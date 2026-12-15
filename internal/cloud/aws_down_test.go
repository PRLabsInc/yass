package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/config"
)

type fakeGroup struct {
	name   string
	tagged bool
	users  []string
}

type fakeKey struct {
	tagged bool
	users  []string
}

type downAWS struct {
	calls  [][]string
	key    string
	groups []string
	sgs    map[string]fakeGroup
	keys   map[string]fakeKey
	fail   map[string]error
}

func tagsJSON(tagged bool) []map[string]string {
	if !tagged {
		return nil
	}
	return []map[string]string{{"Key": "ManagedBy", "Value": "yass"}}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func filterValue(args []string, name string) (string, bool) {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "Name="+name+",Values="); ok {
			return v, true
		}
	}
	return "", false
}

func asJSON(v any) (string, error) {
	text, err := json.Marshal(v)
	return string(text), err
}

func (f *downAWS) run(_ context.Context, profile, region string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{profile, region}, args...))
	sub := args[1]
	if sub == "wait" {
		sub = "wait " + args[2]
	}
	if err := f.fail[sub]; err != nil {
		return "", err
	}
	switch sub {
	case "describe-instances":
		if flagValue(args, "--instance-ids") != "" {
			return asJSON([]map[string]any{{"key": f.key, "groups": f.groups}})
		}
		if id, ok := filterValue(args, "instance.group-id"); ok {
			return asJSON(f.sgs[id].users)
		}
		if name, ok := filterValue(args, "key-name"); ok {
			if _, tagged := filterValue(args, "tag:ManagedBy"); !tagged {
				return "", errors.New("key lookup did not filter on the ManagedBy tag")
			}
			return asJSON(f.keys[name].users)
		}
	case "describe-security-groups":
		g, ok := f.sgs[flagValue(args, "--group-ids")]
		if !ok {
			return "[]", nil
		}
		return asJSON([]map[string]any{{"name": g.name, "tags": tagsJSON(g.tagged)}})
	case "describe-key-pairs":
		k, ok := f.keys[flagValue(args, "--key-names")]
		if !ok {
			return "[]", nil
		}
		return asJSON([]any{tagsJSON(k.tagged)})
	}
	return "", nil
}

func (f *downAWS) subs() []string {
	var out []string
	for _, c := range f.calls {
		sub := c[3]
		if sub == "wait" {
			sub = "wait " + c[4]
		}
		out = append(out, sub)
	}
	return out
}

func (f *downAWS) deleted(sub, flag string) []string {
	var out []string
	for _, c := range f.calls {
		if c[3] == sub {
			out = append(out, flagValue(c, flag))
		}
	}
	return out
}

const downInstance = "i-0aaa"

func installDownAWS(t *testing.T) (*downAWS, config.ServerConfig, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	pem := filepath.Join(home, ".ssh", "yass-key-eu-west-1.pem")
	if err := os.MkdirAll(filepath.Dir(pem), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pem, []byte("KEY\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	f := &downAWS{
		key:    "yass-key-eu-west-1",
		groups: []string{"sg-yass"},
		sgs:    map[string]fakeGroup{"sg-yass": {name: "yass-ssh-sg", tagged: true}},
		keys:   map[string]fakeKey{"yass-key-eu-west-1": {tagged: true}},
		fail:   map[string]error{},
	}
	prev := awsRun
	awsRun = f.run
	t.Cleanup(func() { awsRun = prev })
	srv := config.ServerConfig{Name: "box", Provider: "aws", Region: "eu-west-1", InstanceID: downInstance, AWSProfile: "work", Identity: pem}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers[srv.Name] = srv
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	return f, srv, pem
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestTerminateAWSRemovesUnusedGroupAndKey(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	if err := TerminateAWS(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	subs := f.subs()
	order := []string{"describe-instances", "terminate-instances", "wait instance-terminated", "delete-security-group", "delete-key-pair"}
	at := -1
	for _, want := range order {
		i := slices.Index(subs, want)
		if i <= at {
			t.Fatalf("%s is out of order in %v", want, subs)
		}
		at = i
	}
	if got := f.deleted("delete-security-group", "--group-id"); !slices.Equal(got, []string{"sg-yass"}) {
		t.Fatalf("deleted groups = %v", got)
	}
	if got := f.deleted("delete-key-pair", "--key-name"); !slices.Equal(got, []string{"yass-key-eu-west-1"}) {
		t.Fatalf("deleted keys = %v", got)
	}
	if exists(pem) {
		t.Fatal("the local key file was left behind")
	}
	for _, c := range f.calls {
		if c[0] != "work" || c[1] != "eu-west-1" {
			t.Fatalf("call used profile %q region %q: %v", c[0], c[1], c)
		}
	}
}

func TestTerminateAWSKeepsKeyAnotherYassInstanceUses(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	f.keys["yass-key-eu-west-1"] = fakeKey{tagged: true, users: []string{downInstance, "i-0bbb"}}
	if err := TerminateAWS(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if got := f.deleted("delete-key-pair", "--key-name"); len(got) != 0 {
		t.Fatalf("a key another instance uses was deleted: %v", got)
	}
	if !exists(pem) {
		t.Fatal("the local key file was removed while another instance uses the key")
	}
	if got := f.deleted("delete-security-group", "--group-id"); !slices.Equal(got, []string{"sg-yass"}) {
		t.Fatalf("deleted groups = %v", got)
	}
}

func TestTerminateAWSKeepsGroupAnotherInstanceUses(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	f.sgs["sg-yass"] = fakeGroup{name: "yass-ssh-sg", tagged: true, users: []string{"i-0ccc"}}
	if err := TerminateAWS(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if got := f.deleted("delete-security-group", "--group-id"); len(got) != 0 {
		t.Fatalf("a group another instance uses was deleted: %v", got)
	}
	if got := f.deleted("delete-key-pair", "--key-name"); len(got) != 1 || exists(pem) {
		t.Fatalf("the unused key was kept: %v", got)
	}
}

func TestTerminateAWSKeepsKeyAnotherConfiguredServerUses(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["other"] = config.ServerConfig{Name: "other", Host: "198.51.100.9", Identity: pem}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := TerminateAWS(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if got := f.deleted("delete-key-pair", "--key-name"); len(got) != 0 || !exists(pem) {
		t.Fatalf("a key another configured server uses was removed: %v", got)
	}
}

func TestTerminateAWSNeverDeletesWhatYassDidNotCreate(t *testing.T) {
	cases := map[string]func(*downAWS){
		"untagged group with a yass name": func(f *downAWS) {
			f.sgs["sg-yass"] = fakeGroup{name: "yass-ssh-sg", tagged: false}
		},
		"tagged group with another name": func(f *downAWS) {
			f.sgs["sg-yass"] = fakeGroup{name: "default", tagged: true}
		},
		"untagged key with a yass name": func(f *downAWS) {
			f.keys["yass-key-eu-west-1"] = fakeKey{tagged: false}
		},
		"tagged key with another name": func(f *downAWS) {
			f.key = "laptop"
			f.keys["laptop"] = fakeKey{tagged: true}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, srv, pem := installDownAWS(t)
			change(f)
			if err := TerminateAWS(context.Background(), srv); err != nil {
				t.Fatal(err)
			}
			groups := f.deleted("delete-security-group", "--group-id")
			keys := f.deleted("delete-key-pair", "--key-name")
			if strings.Contains(name, "group") {
				if len(groups) != 0 {
					t.Fatalf("deleted groups = %v", groups)
				}
				return
			}
			if len(keys) != 0 || !exists(pem) {
				t.Fatalf("deleted keys = %v, key file present = %v", keys, exists(pem))
			}
		})
	}
}

func TestTerminateAWSDoesNotWaitWhenNothingIsYassOwned(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	f.sgs["sg-yass"] = fakeGroup{name: "yass-ssh-sg"}
	f.keys["yass-key-eu-west-1"] = fakeKey{}
	if err := TerminateAWS(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	subs := f.subs()
	if slices.Contains(subs, "wait instance-terminated") || slices.Contains(subs, "delete-security-group") || slices.Contains(subs, "delete-key-pair") {
		t.Fatalf("calls = %v", subs)
	}
	if !exists(pem) {
		t.Fatal("the local key file was removed")
	}
}

func TestTerminateAWSSucceedsWhenCleanupFails(t *testing.T) {
	for _, sub := range []string{"describe-instances", "describe-security-groups", "describe-key-pairs", "wait instance-terminated", "delete-security-group", "delete-key-pair"} {
		t.Run(sub, func(t *testing.T) {
			f, srv, pem := installDownAWS(t)
			f.fail[sub] = errors.New("An error occurred (DependencyViolation)\nresource has a dependent object")
			if err := TerminateAWS(context.Background(), srv); err != nil {
				t.Fatalf("a cleanup failure failed the terminate: %v", err)
			}
			if !slices.Contains(f.subs(), "terminate-instances") {
				t.Fatalf("the instance was not terminated: %v", f.subs())
			}
			if sub != "delete-security-group" && sub != "describe-security-groups" && !exists(pem) {
				t.Fatalf("the local key file was removed after %s failed", sub)
			}
		})
	}
}

func TestTerminateAWSReturnsTheTerminateError(t *testing.T) {
	f, srv, pem := installDownAWS(t)
	f.fail["terminate-instances"] = errors.New("UnauthorizedOperation")
	err := TerminateAWS(context.Background(), srv)
	if err == nil || !strings.Contains(err.Error(), "UnauthorizedOperation") {
		t.Fatalf("err = %v", err)
	}
	subs := f.subs()
	if slices.Contains(subs, "delete-security-group") || slices.Contains(subs, "delete-key-pair") || !exists(pem) {
		t.Fatalf("cleanup ran after a failed terminate: %v", subs)
	}
}

func TestLaunchAWSTagsTheGroupAndKeyItCreates(t *testing.T) {
	f := installFakeAWS(t)
	if _, err := LaunchAWS(context.Background(), AWSOptions{Name: "box", Region: "eu-west-1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.flag(t, "create-security-group", "--tag-specifications"); got != "ResourceType=security-group,Tags=[{Key=ManagedBy,Value=yass}]" {
		t.Fatalf("group tags = %q", got)
	}
	if got := f.flag(t, "create-key-pair", "--tag-specifications"); got != "ResourceType=key-pair,Tags=[{Key=ManagedBy,Value=yass}]" {
		t.Fatalf("key tags = %q", got)
	}
}
