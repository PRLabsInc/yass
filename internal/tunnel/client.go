package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/config"
	"github.com/PRLabsInc/yass/internal/protocol"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/term"
)

// Client communicates with a remote yassd strictly over an encrypted in-process SSH tunnel.
type Client struct {
	srv        config.ServerConfig
	sshClient  *ssh.Client
	httpClient *http.Client
}

// DialSSH establishes a raw SSH client connection to the given ServerConfig.
func DialSSH(srv config.ServerConfig) (*ssh.Client, error) {
	auths, agentConn, err := buildAuthMethods(srv.Identity)
	if err != nil {
		return nil, err
	}
	if agentConn != nil {
		defer agentConn.Close()
	}

	port := srv.Port
	if port == 0 {
		port = 22
	}
	user := srv.User
	if user == "" {
		user = "root"
	}

	addr := net.JoinHostPort(srv.Host, fmt.Sprintf("%d", port))
	sshCfg := &ssh.ClientConfig{
		User:              user,
		Auth:              auths,
		HostKeyCallback:   TOFUHostKeyCallback(""),
		HostKeyAlgorithms: preferredHostKeyAlgorithms("", addr),
		Timeout:           10 * time.Second,
	}

	c, err := sshDial("tcp", addr, sshCfg)
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s@%s: %w", user, addr, err)
	}
	return c, nil
}

func Connect(srv config.ServerConfig) (*Client, error) {
	daemonPort := srv.DaemonPort
	if daemonPort == 0 {
		daemonPort = 7742
	}

	if srv.Provider == "local" {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		tr := &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", daemonPort))
			},
			MaxIdleConns:    4,
			IdleConnTimeout: 30 * time.Second,
		}
		return &Client{
			srv: srv,
			httpClient: &http.Client{
				Transport: tr,
				Timeout:   requestTimeout,
			},
		}, nil
	}

	sshClient, err := DialSSH(srv)
	if err != nil {
		return nil, err
	}

	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return sshClient.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", daemonPort))
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}

	return &Client{
		srv:       srv,
		sshClient: sshClient,
		httpClient: &http.Client{
			Transport: tr,
			Timeout:   requestTimeout,
		},
	}, nil
}

func (c *Client) Close() error {
	c.httpClient.CloseIdleConnections()
	if c.sshClient != nil {
		return c.sshClient.Close()
	}
	return nil
}

func (c *Client) Health(ctx context.Context) (*protocol.HealthResponse, error) {
	var out protocol.HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Pool(ctx context.Context, withMemory bool) (*protocol.PoolStatus, error) {
	path := "/v1/pool"
	if withMemory {
		path += "?memory=1"
	}
	var out protocol.PoolStatus
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SetPool(ctx context.Context, browser int) (*protocol.PoolStatus, error) {
	var out protocol.PoolStatus
	if err := c.doJSON(ctx, http.MethodPut, "/v1/pool", protocol.SetPoolRequest{Browser: &browser}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListSandboxes(ctx context.Context) ([]protocol.Sandbox, error) {
	var resp struct {
		Sandboxes []protocol.Sandbox `json:"sandboxes"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Sandboxes, nil
}

func (c *Client) CreateSandbox(ctx context.Context, req protocol.CreateSandboxRequest) (*protocol.Sandbox, error) {
	if _, err := protocol.ParseNetworkPolicy(req.NetworkPolicy); err != nil {
		return nil, err
	}
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteSandbox(ctx context.Context, idOrName string) (string, error) {
	var resp struct {
		Deleted string `json:"deleted"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(idOrName), nil, &resp); err != nil {
		return "", err
	}
	return resp.Deleted, nil
}

func (c *Client) Exec(ctx context.Context, idOrName string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	var out protocol.ExecResponse
	ctx, cancel := context.WithTimeout(ctx, execWait(req.TimeoutSeconds))
	defer cancel()
	unbounded := &http.Client{Transport: c.httpClient.Transport}
	if err := c.doJSONWith(ctx, unbounded, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/exec", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) StopSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/stop", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PauseSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/pause", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ResumeSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/resume", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateSnapshot(ctx context.Context, idOrName, snapName string) (*protocol.Snapshot, error) {
	var out protocol.Snapshot
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/snapshots", protocol.CreateSnapshotRequest{Name: snapName}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListSnapshots(ctx context.Context) ([]protocol.Snapshot, error) {
	var resp struct {
		Snapshots []protocol.Snapshot `json:"snapshots"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/snapshots", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Snapshots, nil
}

func (c *Client) DeleteSnapshot(ctx context.Context, idOrName string) (string, error) {
	var resp struct {
		Deleted string `json:"deleted"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, "/v1/snapshots/"+url.PathEscape(idOrName), nil, &resp); err != nil {
		return "", err
	}
	return resp.Deleted, nil
}

func (c *Client) ForkSandbox(ctx context.Context, source string, req protocol.ForkSandboxRequest) (*protocol.Sandbox, error) {
	if _, err := protocol.ParseNetworkPolicy(req.NetworkPolicy); err != nil {
		return nil, err
	}
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(source)+"/fork", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AddAIAccount(ctx context.Context, req protocol.AddAIAccountRequest) (*protocol.AIAccount, error) {
	var out protocol.AIAccount
	if err := c.doJSON(ctx, http.MethodPost, "/v1/accounts", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListAIAccounts(ctx context.Context) ([]protocol.AIAccount, error) {
	var resp struct {
		Accounts []protocol.AIAccount `json:"accounts"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/accounts", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Accounts, nil
}

func (c *Client) DeleteAIAccount(ctx context.Context, idOrLabel string) (string, error) {
	var resp struct {
		Deleted string `json:"deleted"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, "/v1/accounts/"+url.PathEscape(idOrLabel), nil, &resp); err != nil {
		return "", err
	}
	return resp.Deleted, nil
}

func (c *Client) ListSecrets(ctx context.Context) ([]protocol.Secret, error) {
	var resp struct {
		Secrets []protocol.Secret `json:"secrets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/secrets", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Secrets, nil
}

func (c *Client) AddSecret(ctx context.Context, req protocol.AddSecretRequest) (*protocol.Secret, error) {
	var out protocol.Secret
	if err := c.doJSON(ctx, http.MethodPost, "/v1/secrets", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteSecret(ctx context.Context, idOrName string) (string, error) {
	var resp struct {
		Deleted string `json:"deleted"`
	}
	if err := c.doJSON(ctx, http.MethodDelete, "/v1/secrets/"+url.PathEscape(idOrName), nil, &resp); err != nil {
		return "", err
	}
	return resp.Deleted, nil
}

var sandboxIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func validateSandboxID(sandboxID string) error {
	if !sandboxIDPattern.MatchString(sandboxID) {
		return fmt.Errorf("invalid sandbox id %q", sandboxID)
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func loopbackExecArgs(sandboxID string, sandboxPort int) (string, error) {
	if err := validateSandboxID(sandboxID); err != nil {
		return "", err
	}
	if sandboxPort < 1 || sandboxPort > 65535 {
		return "", fmt.Errorf("invalid sandbox port %d", sandboxPort)
	}
	return fmt.Sprintf("exec -i %s sh -c 'if command -v socat >/dev/null 2>&1; then exec socat - TCP:127.0.0.1:%d; else exec nc 127.0.0.1 %d; fi'", shellQuote("yass-"+sandboxID), sandboxPort, sandboxPort), nil
}

func shellExecArgs(sandboxID string) (string, error) {
	if err := validateSandboxID(sandboxID); err != nil {
		return "", err
	}
	return fmt.Sprintf("exec -it -w /workspace %s /bin/bash", shellQuote("yass-"+sandboxID)), nil
}

func watchSignals(sigCh <-chan os.Signal, onSignal func()) func() {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-done:
				return
			case <-sigCh:
				onSignal()
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-finished
	}
}

var sshDial = ssh.Dial

var dialAgent = func(sock string) (net.Conn, error) {
	return net.Dial("unix", sock)
}

// ErrBrowserStackMissing means the sandbox has no browser stack installed, so
// its desktop and CDP services cannot start.
var ErrBrowserStackMissing = errors.New("browser stack not installed in sandbox")

// StartBrowser starts the desktop (noVNC) and CDP services in a sandbox and
// reports whether they came up.
func (c *Client) StartBrowser(ctx context.Context, idOrName string) error {
	var out struct {
		OK      bool   `json:"ok"`
		Missing bool   `json:"missing"`
		Stderr  string `json:"stderr"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/browser/start", nil, &out); err != nil {
		return err
	}
	if out.Missing {
		return ErrBrowserStackMissing
	}
	if !out.OK {
		return fmt.Errorf("browser services did not start: %s", strings.TrimSpace(out.Stderr))
	}
	return nil
}

func (c *Client) VerifySandbox(ctx context.Context, idOrName string, req protocol.VerifyRequest) (*protocol.VerifyResponse, error) {
	var out protocol.VerifyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/verify", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ComputerScreenshot(ctx context.Context, idOrName string) (*protocol.ScreenshotResponse, error) {
	var out protocol.ScreenshotResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/screenshot", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ComputerClick(ctx context.Context, idOrName string, req protocol.ClickRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/click", req, nil)
}

func (c *Client) ComputerType(ctx context.Context, idOrName string, text string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/type", protocol.TypeRequest{Text: text}, nil)
}

func (c *Client) ComputerKey(ctx context.Context, idOrName string, combo string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/key", protocol.KeyRequest{Combo: combo}, nil)
}

func (c *Client) ComputerScroll(ctx context.Context, idOrName string, req protocol.ScrollRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/scroll", req, nil)
}

func (c *Client) ComputerCursor(ctx context.Context, idOrName string) (*protocol.CursorResponse, error) {
	var out protocol.CursorResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/computer/cursor", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) BrowserTool(ctx context.Context, idOrName, tool string, args map[string]any) (*protocol.BrowserToolResponse, error) {
	spec, ok := protocol.FindBrowserTool(tool)
	if !ok {
		return nil, fmt.Errorf("unknown browser tool %q", tool)
	}
	if args == nil {
		args = map[string]any{}
	}
	var out protocol.BrowserToolResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/browser/tools/"+url.PathEscape(spec.Name), args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) StartLoopbackForward(ctx context.Context, sandboxID string, sandboxPort, localPort int) (int, error) {
	if _, err := loopbackExecArgs(sandboxID, sandboxPort); err != nil {
		return 0, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", localPort))
	if err != nil {
		return 0, fmt.Errorf("listen 127.0.0.1:%d: %w", localPort, err)
	}
	boundPort := ln.Addr().(*net.TCPAddr).Port
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		for {
			localConn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.proxyConnToSandboxLoopback(localConn, sandboxID, sandboxPort)
		}
	}()
	return boundPort, nil
}

func (c *Client) proxyConnToSandboxLoopback(localConn net.Conn, sandboxID string, sandboxPort int) {
	defer localConn.Close()
	args, err := loopbackExecArgs(sandboxID, sandboxPort)
	if err != nil {
		return
	}
	cmd := c.containerExecCmd(args)
	if c.sshClient == nil {
		proc := exec.Command("sh", "-c", cmd)
		stdin, err := proc.StdinPipe()
		if err != nil {
			return
		}
		stdout, err := proc.StdoutPipe()
		if err != nil {
			return
		}
		if err := proc.Start(); err != nil {
			return
		}
		defer func() { _ = proc.Wait() }()
		done := make(chan struct{}, 2)
		go func() {
			_, _ = io.Copy(stdin, localConn)
			_ = stdin.Close()
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(localConn, stdout)
			done <- struct{}{}
		}()
		<-done
		return
	}
	sess, err := c.sshClient.NewSession()
	if err != nil {
		return
	}
	defer sess.Close()
	stdin, err := sess.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return
	}
	if err := sess.Start(cmd); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(stdin, localConn)
		_ = stdin.Close()
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(localConn, stdout)
		done <- struct{}{}
	}()
	<-done
}

type SandboxNetworkInfo struct {
	SandboxID string `json:"sandbox_id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	Ports     []int  `json:"ports"`
}

func (c *Client) GetSandbox(ctx context.Context, idOrName string) (*protocol.Sandbox, error) {
	var out protocol.Sandbox
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// containerExecCmd builds a host shell command that runs `<cli> <args>` with
// whichever container CLI drives the sandboxes: Docker when it answers,
// otherwise nerdctl (containerd hosts such as a Lima VM have no Docker).
func (c *Client) containerExecCmd(args string) string {
	dockerPrefix := "sudo docker"
	if _, err := os.Stat("/var/run/yass-docker.sock"); err == nil && c.sshClient == nil {
		dockerPrefix = "sudo DOCKER_HOST=unix:///var/run/yass-docker.sock docker"
	}
	return fmt.Sprintf(`if command -v docker >/dev/null 2>&1 && %s info >/dev/null 2>&1; then
  exec %s %s
else
  exec sudo nerdctl %s
fi`, dockerPrefix, dockerPrefix, args, args)
}

func (c *Client) InteractiveShell(ctx context.Context, sandboxID string) error {
	args, err := shellExecArgs(sandboxID)
	if err != nil {
		return err
	}
	remoteCmd := c.containerExecCmd(args)

	if c.sshClient == nil {
		proc := exec.CommandContext(ctx, "sh", "-c", remoteCmd)
		proc.Stdin = os.Stdin
		proc.Stdout = os.Stdout
		proc.Stderr = os.Stderr
		return proc.Run()
	}

	sess, err := c.sshClient.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	fd := int(os.Stdin.Fd())
	isTTY := term.IsTerminal(fd)
	if isTTY {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("set raw terminal: %w", err)
		}
		defer func() { _ = term.Restore(fd, oldState) }()

		w, h, err := term.GetSize(fd)
		if err != nil || w <= 0 || h <= 0 {
			w, h = 80, 24
		}
		termType := os.Getenv("TERM")
		if termType == "" {
			termType = "xterm-256color"
		}
		if err := sess.RequestPty(termType, h, w, ssh.TerminalModes{
			ssh.ECHO:          1,
			ssh.TTY_OP_ISPEED: 14400,
			ssh.TTY_OP_OSPEED: 14400,
		}); err != nil {
			return fmt.Errorf("request pty: %w", err)
		}

		sigCh := make(chan os.Signal, 1)
		notifyResize(sigCh)
		stopResize := watchSignals(sigCh, func() {
			if nw, nh, err := term.GetSize(fd); err == nil && nw > 0 && nh > 0 {
				_ = sess.WindowChange(nh, nw)
			}
		})
		defer func() {
			signal.Stop(sigCh)
			stopResize()
		}()
	}

	sess.Stdin = os.Stdin
	sess.Stdout = os.Stdout
	sess.Stderr = os.Stderr

	return sess.Run(remoteCmd)
}

// StreamEvents subscribes to GET /v1/events SSE stream over the encrypted SSH tunnel.
func (c *Client) StreamEvents(ctx context.Context, onEvent func(eventType, data string)) error {
	return c.StreamEventsWithOptions(ctx, "", 0, onEvent)
}

// StreamEventsWithOptions subscribes to GET /v1/events with optional sandbox filtering
// and recent event replay.
func (c *Client) StreamEventsWithOptions(ctx context.Context, sandboxFilter string, replay int, onEvent func(eventType, data string)) error {
	q := url.Values{}
	if sandboxFilter != "" {
		q.Set("sandbox", sandboxFilter)
	}
	if replay > 0 {
		q.Set("replay", fmt.Sprintf("%d", replay))
	}
	u := "http://yassd.local/v1/events"
	if encoded := q.Encode(); encoded != "" {
		u += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}
	req.Header.Set("Accept", "text/event-stream")

	streamClient := &http.Client{Transport: c.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("yassd events (%d): %s", resp.StatusCode, string(bytes.TrimSpace(b)))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var curEvent string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			onEvent(curEvent, data)
		}
	}
	return sc.Err()
}

func (c *Client) InspectSandbox(ctx context.Context, idOrName string) (*protocol.SandboxInspectResponse, error) {
	var out protocol.SandboxInspectResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/inspect", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxLogs(ctx context.Context, idOrName, source string, tail int) (*protocol.SandboxLogsResponse, error) {
	q := url.Values{}
	if source != "" {
		q.Set("source", source)
	}
	if tail > 0 {
		q.Set("tail", fmt.Sprintf("%d", tail))
	}
	path := "/v1/sandboxes/" + url.PathEscape(idOrName) + "/logs"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out protocol.SandboxLogsResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DaemonLogs(ctx context.Context, tail int) (source string, lines string, err error) {
	path := "/v1/daemon/logs"
	if tail > 0 {
		path += fmt.Sprintf("?tail=%d", tail)
	}
	var out struct {
		Source string `json:"source"`
		Lines  string `json:"lines"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return "", "", err
	}
	return out.Source, out.Lines, nil
}

func (c *Client) StreamDaemonLogs(ctx context.Context, tail int, onLine func(line string)) error {
	q := url.Values{}
	q.Set("follow", "1")
	if tail > 0 {
		q.Set("tail", fmt.Sprintf("%d", tail))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://yassd.local/v1/daemon/logs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if c.srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}
	streamClient := &http.Client{Transport: c.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("yassd daemon logs (%d): %s", resp.StatusCode, string(bytes.TrimSpace(b)))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		onLine(sc.Text())
	}
	return sc.Err()
}

func (c *Client) Stats(ctx context.Context) (*protocol.StatsResponse, error) {
	var out protocol.StatsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/stats", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Doctor(ctx context.Context) (*protocol.DoctorResponse, error) {
	var out protocol.DoctorResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/doctor", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxNetwork(ctx context.Context, idOrName string) (*SandboxNetworkInfo, error) {
	var resp SandboxNetworkInfo
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/network", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) SandboxIP(ctx context.Context, idOrName string) (ip string, sandboxName string, err error) {
	info, err := c.SandboxNetwork(ctx, idOrName)
	if err != nil {
		return "", "", err
	}
	return info.IP, info.Name, nil
}

// ForwardPort binds 127.0.0.1:<localPort> on the Mac and tunnels every TCP connection
// over SSH directly to <remoteIP>:<remotePort> inside the remote server.
func (c *Client) ForwardPort(ctx context.Context, remoteIP string, remotePort, localPort int) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", localPort))
	if err != nil {
		return fmt.Errorf("listen on localhost:%d: %w", localPort, err)
	}
	defer ln.Close()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	remoteAddr := net.JoinHostPort(remoteIP, fmt.Sprintf("%d", remotePort))
	for {
		localConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}

		go func(lc net.Conn) {
			defer lc.Close()
			var rc net.Conn
			var err error
			if c.sshClient == nil {
				rc, err = net.DialTimeout("tcp", remoteAddr, 10*time.Second)
			} else {
				rc, err = c.sshClient.Dial("tcp", remoteAddr)
			}
			if err != nil {
				return
			}
			defer rc.Close()

			done := make(chan struct{}, 2)
			go func() {
				_, _ = io.Copy(rc, lc)
				done <- struct{}{}
			}()
			go func() {
				_, _ = io.Copy(lc, rc)
				done <- struct{}{}
			}()
			<-done
		}(localConn)
	}
}

const (
	requestTimeout     = 15 * time.Minute
	execDefaultSeconds = 60
	execGrace          = 2 * time.Minute
)

func execWait(timeoutSeconds int) time.Duration {
	if timeoutSeconds <= 0 {
		timeoutSeconds = execDefaultSeconds
	}
	return time.Duration(timeoutSeconds)*time.Second + execGrace
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	return c.doJSONWith(ctx, c.httpClient, method, path, body, out)
}

func (c *Client) doJSONWith(ctx context.Context, hc *http.Client, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, "http://yassd.local"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode >= 400 {
		var apiErr protocol.ErrorResponse
		if json.Unmarshal(respBytes, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("yassd (%d): %s", resp.StatusCode, apiErr.Error)
		}
		return fmt.Errorf("yassd (%d): %s", resp.StatusCode, string(bytes.TrimSpace(respBytes)))
	}

	if out != nil {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func buildAuthMethods(identityPath string) ([]ssh.AuthMethod, io.Closer, error) {
	var methods []ssh.AuthMethod
	var agentConn io.Closer

	// 1. Explicit identity file
	if identityPath != "" {
		signer, err := loadPrivateKey(identityPath)
		if err != nil {
			return nil, nil, fmt.Errorf("load identity %s: %w", identityPath, err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	// 2. SSH Agent
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := dialAgent(sock); err == nil {
			agentConn = conn
			methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
		}
	}

	// 3. Default keys in ~/.ssh
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa"} {
			p := filepath.Join(home, ".ssh", name)
			if signer, err := loadPrivateKey(p); err == nil {
				methods = append(methods, ssh.PublicKeys(signer))
			}
		}
	}

	if len(methods) == 0 {
		if agentConn != nil {
			_ = agentConn.Close()
		}
		return nil, nil, fmt.Errorf("no SSH authentication methods found (pass --identity or load a key in ssh-agent)")
	}
	return methods, agentConn, nil
}

func loadPrivateKey(path string) (ssh.Signer, error) {
	if len(path) >= 2 && path[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}

func (c *Client) filesRequest(ctx context.Context, method, idOrName, sandboxPath string, body io.Reader) (*http.Response, error) {
	u := "http://yassd.local/v1/sandboxes/" + url.PathEscape(idOrName) + "/files?path=" + url.QueryEscape(sandboxPath)
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/gzip")
	}
	if c.srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}
	unbounded := &http.Client{Transport: c.httpClient.Transport}
	resp, err := unbounded.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 400 {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var apiErr protocol.ErrorResponse
	if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
		return nil, fmt.Errorf("yassd (%d): %s", resp.StatusCode, apiErr.Error)
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, errors.New("this server is too old to copy files: run `yass update --server`")
	}
	return nil, fmt.Errorf("yassd (%d): %s", resp.StatusCode, string(bytes.TrimSpace(raw)))
}

func (c *Client) CopyIn(ctx context.Context, idOrName string, dir string, archive io.Reader) (*protocol.CopyResult, error) {
	resp, err := c.filesRequest(ctx, http.MethodPut, idOrName, dir, archive)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out protocol.CopyResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CopyOut(ctx context.Context, idOrName string, sandboxPath string) (io.ReadCloser, error) {
	resp, err := c.filesRequest(ctx, http.MethodGet, idOrName, sandboxPath, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
