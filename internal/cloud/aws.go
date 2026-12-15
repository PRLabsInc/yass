package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/bootstrap"
	"github.com/PRLabsInc/yass/internal/config"
)

// AWSOptions controls `yass server up --aws`.
type AWSOptions struct {
	Name         string
	Region       string
	InstanceType string
	Profile      string
	DiskGB       int
	SSHFrom      string
}

const (
	openSSHCIDR       = "0.0.0.0/0"
	openSSHGroupName  = "yass-ssh-sg"
	terminateTimeout  = 2 * time.Minute
	terminatedWait    = 5 * time.Minute
	managedTagKey     = "ManagedBy"
	managedTagValue   = "yass"
	sshGroupPrefix    = "yass-ssh-"
	keyPairPrefix     = "yass-key-"
	liveStates        = "pending,running,shutting-down,stopping,stopped"
	keptStates        = "pending,running,stopping,stopped"
	sshWaitAttempts   = 30
	sshWaitDialTime   = 2 * time.Second
	sshWaitRetryPause = 2 * time.Second
)

var (
	awsLookPath  = exec.LookPath
	awsRun       = runAWS
	awsWaitSSH   = waitForSSH
	awsBootstrap = bootstrap.Run
)

func sshIngress(sshFrom string) (cidr string, groupName string, err error) {
	sshFrom = strings.TrimSpace(sshFrom)
	if sshFrom == "" {
		return openSSHCIDR, openSSHGroupName, nil
	}
	prefix, perr := netip.ParsePrefix(sshFrom)
	if perr != nil {
		addr, aerr := netip.ParseAddr(sshFrom)
		if aerr != nil {
			return "", "", fmt.Errorf("invalid SSH source %q: want an IPv4 address or CIDR such as 203.0.113.7/32", sshFrom)
		}
		prefix = netip.PrefixFrom(addr, addr.BitLen())
	}
	if !prefix.Addr().Is4() {
		return "", "", fmt.Errorf("invalid SSH source %q: only IPv4 addresses and CIDRs are supported", sshFrom)
	}
	cidr = prefix.Masked().String()
	if cidr == openSSHCIDR {
		return openSSHCIDR, openSSHGroupName, nil
	}
	return cidr, "yass-ssh-" + strings.NewReplacer(".", "-", "/", "-").Replace(cidr), nil
}

func ensureSSHSecurityGroup(ctx context.Context, opts AWSOptions, cidr, groupName string) (string, error) {
	sgID, _ := awsRun(ctx, opts.Profile, opts.Region,
		"ec2", "describe-security-groups",
		"--filters", "Name=group-name,Values="+groupName,
		"--query", "SecurityGroups[0].GroupId", "--output", "text",
	)
	created := false
	if sgID == "" || sgID == "None" {
		var err error
		sgID, err = awsRun(ctx, opts.Profile, opts.Region,
			"ec2", "create-security-group",
			"--group-name", groupName,
			"--description", "yass SSH tunnel only",
			"--tag-specifications", managedTagSpec("security-group"),
			"--query", "GroupId", "--output", "text",
		)
		if err != nil {
			return "", fmt.Errorf("create security group: %w", err)
		}
		created = true
	}
	if !created && groupName == openSSHGroupName {
		return sgID, nil
	}
	_, err := awsRun(ctx, opts.Profile, opts.Region,
		"ec2", "authorize-security-group-ingress",
		"--group-id", sgID, "--protocol", "tcp", "--port", "22", "--cidr", cidr,
	)
	if err != nil && !strings.Contains(err.Error(), "InvalidPermission.Duplicate") {
		return "", fmt.Errorf("allow SSH from %s on security group %s: %w", cidr, sgID, err)
	}
	return sgID, nil
}

func waitForSSH(ctx context.Context, addr string) {
	dialer := &net.Dialer{Timeout: sshWaitDialTime}
	for range sshWaitAttempts {
		conn, dialErr := dialer.DialContext(ctx, "tcp", addr)
		if dialErr == nil {
			_ = conn.Close()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(sshWaitRetryPause):
		}
	}
}

func terminateCommandHint(opts AWSOptions, instanceID string) string {
	hint := "aws"
	if opts.Profile != "" {
		hint += " --profile " + opts.Profile
	}
	return hint + " --region " + opts.Region + " ec2 terminate-instances --instance-ids " + instanceID
}

func cleanupFailedLaunch(ctx context.Context, opts AWSOptions, instanceID string, cause error) error {
	fmt.Fprintf(os.Stderr, "! Launch failed after EC2 instance %s was created — terminating it...\n", instanceID)
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminateTimeout)
	defer cancel()
	if _, terr := awsRun(tctx, opts.Profile, opts.Region, "ec2", "terminate-instances", "--instance-ids", instanceID); terr != nil {
		return fmt.Errorf("%w; EC2 instance %s (%s) is STILL RUNNING because terminating it failed (%v) — terminate it yourself: %s",
			cause, instanceID, opts.Region, terr, terminateCommandHint(opts, instanceID))
	}
	return fmt.Errorf("%w; EC2 instance %s (%s) was terminated", cause, instanceID, opts.Region)
}

type savedServer struct {
	loaded bool
	active string
	prior  config.ServerConfig
	exists bool
}

func snapshotServer(name string) savedServer {
	cfg, err := config.Load()
	if err != nil {
		return savedServer{}
	}
	prior, exists := cfg.Servers[name]
	return savedServer{loaded: true, active: cfg.ActiveServer, prior: prior, exists: exists}
}

func (s savedServer) restore(name, failedHost string) {
	if !s.loaded {
		return
	}
	cfg, err := config.Load()
	if err != nil {
		return
	}
	cur, ok := cfg.Servers[name]
	if !ok || cur.Host != failedHost || cur.InstanceID != "" {
		return
	}
	if s.exists {
		cfg.Servers[name] = s.prior
	} else {
		delete(cfg.Servers, name)
	}
	if cfg.ActiveServer == name {
		cfg.ActiveServer = s.active
	}
	_ = config.Save(cfg)
}

// LaunchAWS provisions a fresh Ubuntu 24.04 EC2 instance via the local AWS CLI,
// waits for SSH, installs yassd via bootstrap.Run, and records cloud metadata so
// `yass server down` or `yass run --ephemeral` can terminate it cleanly.
func LaunchAWS(ctx context.Context, opts AWSOptions) (*config.ServerConfig, error) {
	if _, err := awsLookPath("aws"); err != nil {
		return nil, fmt.Errorf("aws CLI not found in PATH — install AWS CLI and run `aws configure`")
	}
	sshCIDR, sgName, err := sshIngress(opts.SSHFrom)
	if err != nil {
		return nil, err
	}
	if opts.Region == "" {
		opts.Region = "ap-south-1"
	}
	if opts.InstanceType == "" {
		opts.InstanceType = "t4g.small"
	}
	if opts.DiskGB <= 0 {
		opts.DiskGB = 20
	}
	if opts.Name == "" {
		opts.Name = fmt.Sprintf("aws-%s-%d", opts.Region, time.Now().Unix()%10000)
	}

	arch := "arm64"
	if !strings.HasPrefix(opts.InstanceType, "t4g") && !strings.HasPrefix(opts.InstanceType, "c7g") &&
		!strings.HasPrefix(opts.InstanceType, "m7g") && !strings.HasPrefix(opts.InstanceType, "r7g") &&
		!strings.HasPrefix(opts.InstanceType, "c6g") && !strings.HasPrefix(opts.InstanceType, "m6g") {
		arch = "amd64"
	}

	fmt.Printf("→ Finding latest Ubuntu 24.04 (%s) AMI in %s...\n", arch, opts.Region)
	amiFilter := fmt.Sprintf("Name=name,Values=ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-%s-server-*", arch)
	amiID, err := awsRun(ctx, opts.Profile, opts.Region,
		"ec2", "describe-images",
		"--owners", "099720109477",
		"--filters", amiFilter, "Name=state,Values=available",
		"--query", "sort_by(Images, &CreationDate)[-1].ImageId",
		"--output", "text",
	)
	if err != nil || amiID == "" || amiID == "None" {
		return nil, fmt.Errorf("find Ubuntu 24.04 AMI in %s: %w", opts.Region, err)
	}

	// Ensure SSH keypair
	home, _ := os.UserHomeDir()
	keyName := keyPairPrefix + opts.Region
	keyPath := filepath.Join(home, ".ssh", keyName+".pem")
	if _, err := os.Stat(keyPath); err != nil {
		// Create new keypair (recreate if stale in AWS without local .pem)
		_, _ = awsRun(ctx, opts.Profile, opts.Region, "ec2", "delete-key-pair", "--key-name", keyName)
		keyMat, err := awsRun(ctx, opts.Profile, opts.Region,
			"ec2", "create-key-pair", "--key-name", keyName,
			"--tag-specifications", managedTagSpec("key-pair"),
			"--query", "KeyMaterial", "--output", "text",
		)
		if err != nil {
			return nil, fmt.Errorf("create EC2 key pair: %w", err)
		}
		_ = os.MkdirAll(filepath.Dir(keyPath), 0o700)
		if err := os.WriteFile(keyPath, []byte(keyMat+"\n"), 0o400); err != nil {
			return nil, err
		}
	}

	if sshCIDR == openSSHCIDR {
		fmt.Fprintln(os.Stderr, "! SSH port 22 on this server will accept connections from any address (0.0.0.0/0); restrict it by giving an SSH source CIDR")
	} else {
		fmt.Printf("→ SSH port 22 will only accept connections from %s\n", sshCIDR)
	}
	sgID, err := ensureSSHSecurityGroup(ctx, opts, sshCIDR, sgName)
	if err != nil {
		return nil, err
	}

	fmt.Printf("→ Launching AWS EC2 %s (%s, %d GB gp3)...\n", opts.InstanceType, opts.Region, opts.DiskGB)
	bdm := fmt.Sprintf(`[{"DeviceName":"/dev/sda1","Ebs":{"VolumeSize":%d,"VolumeType":"gp3","DeleteOnTermination":true}}]`, opts.DiskGB)
	tags := fmt.Sprintf(`ResourceType=instance,Tags=[{Key=Name,Value=%s},{Key=ManagedBy,Value=yass}]`, opts.Name)
	instanceID, err := awsRun(ctx, opts.Profile, opts.Region,
		"ec2", "run-instances",
		"--image-id", amiID,
		"--instance-type", opts.InstanceType,
		"--key-name", keyName,
		"--security-group-ids", sgID,
		"--block-device-mappings", bdm,
		"--tag-specifications", tags,
		"--query", "Instances[0].InstanceId", "--output", "text",
	)
	if err != nil {
		return nil, fmt.Errorf("launch EC2 instance: %w", err)
	}

	if instanceID == "" || instanceID == "None" {
		return nil, fmt.Errorf("launch EC2 instance: aws returned no instance ID")
	}

	srv, err := provisionInstance(ctx, opts, instanceID, keyPath)
	if err != nil {
		return nil, cleanupFailedLaunch(ctx, opts, instanceID, err)
	}

	srv.Provider = "aws"
	srv.Region = opts.Region
	srv.InstanceID = instanceID
	srv.AWSProfile = opts.Profile
	cfg, err := config.Load()
	if err == nil {
		cfg.Servers[srv.Name] = *srv
		cfg.ActiveServer = srv.Name
		err = config.Save(cfg)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "! Could not record EC2 instance %s (%s) in the local config: %v — `yass server down` will not find it; terminate it with: %s\n",
			instanceID, opts.Region, err, terminateCommandHint(opts, instanceID))
	}

	return srv, nil
}

func provisionInstance(ctx context.Context, opts AWSOptions, instanceID, keyPath string) (*config.ServerConfig, error) {
	fmt.Printf("→ Waiting for %s to boot...\n", instanceID)
	if _, err := awsRun(ctx, opts.Profile, opts.Region, "ec2", "wait", "instance-running", "--instance-ids", instanceID); err != nil {
		return nil, fmt.Errorf("wait instance-running: %w", err)
	}
	publicIP, err := awsRun(ctx, opts.Profile, opts.Region,
		"ec2", "describe-instances", "--instance-ids", instanceID,
		"--query", "Reservations[0].Instances[0].PublicIpAddress", "--output", "text",
	)
	if err != nil || publicIP == "" || publicIP == "None" {
		return nil, fmt.Errorf("fetch public IP for %s: %w", instanceID, err)
	}

	awsWaitSSH(ctx, net.JoinHostPort(publicIP, "22"))

	saved := snapshotServer(opts.Name)
	srv, err := awsBootstrap(ctx, bootstrap.Options{
		Name:     opts.Name,
		Host:     publicIP,
		Port:     22,
		User:     "ubuntu",
		Identity: keyPath,
	})
	if err != nil {
		saved.restore(opts.Name, publicIP)
		return nil, err
	}
	return srv, nil
}

type awsTag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type instanceResources struct {
	Key    string   `json:"key"`
	Groups []string `json:"groups"`
}

func managedTagSpec(resource string) string {
	return fmt.Sprintf("ResourceType=%s,Tags=[{Key=%s,Value=%s}]", resource, managedTagKey, managedTagValue)
}

func managedByYass(tags []awsTag) bool {
	for _, t := range tags {
		if t.Key == managedTagKey && t.Value == managedTagValue {
			return true
		}
	}
	return false
}

func awsJSON(ctx context.Context, profile, region string, into any, args ...string) error {
	out, err := awsRun(ctx, profile, region, append(args, "--output", "json")...)
	if err != nil {
		return err
	}
	if out == "" || out == "null" {
		return nil
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return fmt.Errorf("aws %s: unreadable answer", strings.Join(args[:min(2, len(args))], " "))
	}
	return nil
}

func othersUsing(ctx context.Context, profile, region, instanceID, states string, filters ...string) (bool, error) {
	args := []string{"ec2", "describe-instances", "--filters"}
	args = append(args, filters...)
	args = append(args, "Name=instance-state-name,Values="+states, "--query", "Reservations[].Instances[].InstanceId")
	var ids []string
	if err := awsJSON(ctx, profile, region, &ids, args...); err != nil {
		return false, err
	}
	for _, id := range ids {
		if id != instanceID {
			return true, nil
		}
	}
	return false, nil
}

func yassSecurityGroup(ctx context.Context, profile, region, groupID string) (bool, error) {
	var groups []struct {
		Name string   `json:"name"`
		Tags []awsTag `json:"tags"`
	}
	err := awsJSON(ctx, profile, region, &groups,
		"ec2", "describe-security-groups", "--group-ids", groupID,
		"--query", "SecurityGroups[].{name:GroupName,tags:Tags}",
	)
	if err != nil {
		return false, err
	}
	return len(groups) == 1 && strings.HasPrefix(groups[0].Name, sshGroupPrefix) && managedByYass(groups[0].Tags), nil
}

func removeSecurityGroup(ctx context.Context, profile, region, instanceID, groupID string) (bool, error) {
	used, err := othersUsing(ctx, profile, region, instanceID, liveStates, "Name=instance.group-id,Values="+groupID)
	if err != nil || used {
		return false, err
	}
	if _, err := awsRun(ctx, profile, region, "ec2", "delete-security-group", "--group-id", groupID); err != nil {
		return false, err
	}
	return true, nil
}

func identityUsedElsewhere(server, keyPath string) (bool, error) {
	cfg, err := config.Load()
	if err != nil {
		return false, err
	}
	for name, other := range cfg.Servers {
		if name != server && other.Identity != "" && filepath.Clean(other.Identity) == keyPath {
			return true, nil
		}
	}
	return false, nil
}

func yassKeyPair(ctx context.Context, profile, region, keyName string) (bool, error) {
	if keyName != keyPairPrefix+region {
		return false, nil
	}
	var tags [][]awsTag
	err := awsJSON(ctx, profile, region, &tags,
		"ec2", "describe-key-pairs", "--key-names", keyName,
		"--query", "KeyPairs[].Tags",
	)
	if err != nil {
		return false, err
	}
	return len(tags) == 1 && managedByYass(tags[0]), nil
}

func removeKeyPair(ctx context.Context, profile, region, instanceID, server, keyName string) (bool, error) {
	used, err := othersUsing(ctx, profile, region, instanceID, keptStates,
		"Name=key-name,Values="+keyName, "Name=tag:"+managedTagKey+",Values="+managedTagValue)
	if err != nil || used {
		return false, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	keyPath := filepath.Join(home, ".ssh", keyName+".pem")
	if used, err := identityUsedElsewhere(server, keyPath); err != nil || used {
		return false, err
	}
	if _, err := awsRun(ctx, profile, region, "ec2", "delete-key-pair", "--key-name", keyName); err != nil {
		return false, err
	}
	if err := os.Remove(keyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	return true, nil
}

func cleanupAfterTerminate(ctx context.Context, srv config.ServerConfig, region string, res instanceResources) error {
	var failed error
	note := func(err error) {
		if err != nil && failed == nil {
			failed = err
		}
	}
	var groups []string
	for _, groupID := range res.Groups {
		ours, err := yassSecurityGroup(ctx, srv.AWSProfile, region, groupID)
		note(err)
		if ours {
			groups = append(groups, groupID)
		}
	}
	keyOurs := false
	if res.Key != "" {
		ours, err := yassKeyPair(ctx, srv.AWSProfile, region, res.Key)
		note(err)
		keyOurs = ours
	}
	if len(groups) == 0 && !keyOurs {
		return failed
	}
	fmt.Printf("→ Waiting for %s to shut down, then removing its SSH key and security group...\n", srv.InstanceID)
	wctx, cancel := context.WithTimeout(ctx, terminatedWait)
	defer cancel()
	if _, err := awsRun(wctx, srv.AWSProfile, region, "ec2", "wait", "instance-terminated", "--instance-ids", srv.InstanceID); err != nil {
		return err
	}
	var removed []string
	for _, groupID := range groups {
		gone, err := removeSecurityGroup(ctx, srv.AWSProfile, region, srv.InstanceID, groupID)
		note(err)
		if gone {
			removed = append(removed, "security group "+groupID)
		}
	}
	if keyOurs {
		gone, err := removeKeyPair(ctx, srv.AWSProfile, region, srv.InstanceID, srv.Name, res.Key)
		note(err)
		if gone {
			removed = append(removed, "key pair "+res.Key)
		}
	}
	if len(removed) > 0 {
		fmt.Printf("→ Removed %s\n", strings.Join(removed, " and "))
	}
	return failed
}

// TerminateAWS terminates the backing EC2 instance for srv.
func TerminateAWS(ctx context.Context, srv config.ServerConfig) error {
	if srv.InstanceID == "" {
		return fmt.Errorf("server %q has no AWS instance_id recorded", srv.Name)
	}
	region := srv.Region
	if region == "" {
		region = "ap-south-1"
	}
	var found []instanceResources
	lookErr := awsJSON(ctx, srv.AWSProfile, region, &found,
		"ec2", "describe-instances", "--instance-ids", srv.InstanceID,
		"--query", "Reservations[].Instances[].{key:KeyName,groups:SecurityGroups[].GroupId}",
	)
	if _, err := awsRun(ctx, srv.AWSProfile, region, "ec2", "terminate-instances", "--instance-ids", srv.InstanceID); err != nil {
		return err
	}
	cleanErr := lookErr
	if lookErr == nil && len(found) == 1 {
		cleanErr = cleanupAfterTerminate(ctx, srv, region, found[0])
	}
	if cleanErr != nil {
		fmt.Fprintf(os.Stderr, "! The SSH key or security group for %s may still be in AWS: %s\n", srv.InstanceID, oneLine(cleanErr))
	}
	return nil
}

func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

func runAWS(ctx context.Context, profile, region string, args ...string) (string, error) {
	fullArgs := make([]string, 0, len(args)+4)
	if profile != "" {
		fullArgs = append(fullArgs, "--profile", profile)
	}
	if region != "" {
		fullArgs = append(fullArgs, "--region", region)
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "aws", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("aws %s: %w (%s)", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
