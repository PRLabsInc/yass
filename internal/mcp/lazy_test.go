package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/mcp"
	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	lazyInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	lazyList = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	lazyExec = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"yass_exec","arguments":{"sandbox":"alpha","command":"echo hi"}}}`
)

type lazyResponse struct {
	Result struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Tools   []json.RawMessage `json:"tools"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func serveLazy(t *testing.T, connect func(context.Context) (mcp.Client, error), lines ...string) []lazyResponse {
	t.Helper()
	var out bytes.Buffer
	if err := mcp.ServeStdioLazy(context.Background(), connect, strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatalf("ServeStdioLazy failed: %v", err)
	}
	raw := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(raw) != len(lines) {
		t.Fatalf("expected %d responses, got %d:\n%s", len(lines), len(raw), out.String())
	}
	resps := make([]lazyResponse, len(raw))
	for i, line := range raw {
		if err := json.Unmarshal([]byte(line), &resps[i]); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if resps[i].Error != nil {
			t.Fatalf("response %d is a JSON-RPC error: %s", i, resps[i].Error.Message)
		}
	}
	return resps
}

func toolText(t *testing.T, r lazyResponse) string {
	t.Helper()
	if len(r.Result.Content) != 1 {
		t.Fatalf("expected one content block, got %d", len(r.Result.Content))
	}
	return r.Result.Content[0].Text
}

type droppingClient struct {
	fakeClient
	execErr   error
	healthErr error
	closed    int
}

func (d *droppingClient) Exec(ctx context.Context, idOrName string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	if d.execErr != nil {
		return nil, d.execErr
	}
	return d.fakeClient.Exec(ctx, idOrName, req)
}

func (d *droppingClient) Health(ctx context.Context) (*protocol.HealthResponse, error) {
	if d.healthErr != nil {
		return nil, d.healthErr
	}
	return d.fakeClient.Health(ctx)
}

func (d *droppingClient) Close() error {
	d.closed++
	return nil
}

func TestMCPLazyAnswersWithoutAServer(t *testing.T) {
	const msg = `yass could not reach server "local": ssh dial: connection refused. Start the server and call the tool again.`
	calls := 0
	connect := func(context.Context) (mcp.Client, error) {
		calls++
		return nil, errors.New(msg)
	}
	resps := serveLazy(t, connect, lazyInit, lazyList, lazyExec)
	if resps[0].Result.ServerInfo.Name != "yass" {
		t.Fatalf("initialize did not answer: %+v", resps[0])
	}
	if len(resps[1].Result.Tools) != 19+len(protocol.BrowserTools) {
		t.Fatalf("tools/list returned %d tools", len(resps[1].Result.Tools))
	}
	if !resps[2].Result.IsError || toolText(t, resps[2]) != msg {
		t.Fatalf("tool call must fail with the connect message, got isError=%v text=%q", resps[2].Result.IsError, toolText(t, resps[2]))
	}
	if calls != 1 {
		t.Fatalf("connect ran %d times, want 1", calls)
	}
}

func TestMCPLazyDoesNotConnectForInitializeOrToolsList(t *testing.T) {
	calls := 0
	connect := func(context.Context) (mcp.Client, error) {
		calls++
		return &fakeClient{}, nil
	}
	serveLazy(t, connect, lazyInit, lazyList)
	if calls != 0 {
		t.Fatalf("connect ran %d times before any tool call", calls)
	}
}

func TestMCPLazyConnectsOnTheNextCallAfterAFailure(t *testing.T) {
	calls := 0
	connect := func(context.Context) (mcp.Client, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("server is down")
		}
		return &fakeClient{}, nil
	}
	resps := serveLazy(t, connect, lazyExec, lazyExec, lazyExec)
	if !resps[0].Result.IsError || toolText(t, resps[0]) != "server is down" {
		t.Fatalf("first call must report the connect error: %+v", resps[0])
	}
	for i := 1; i <= 2; i++ {
		if resps[i].Result.IsError || !strings.Contains(toolText(t, resps[i]), "hello from mcp") {
			t.Fatalf("call %d must run on the new connection: %+v", i+1, resps[i])
		}
	}
	if calls != 2 {
		t.Fatalf("connect ran %d times, want 2 (the working connection is reused)", calls)
	}
}

func TestMCPLazyReconnectsAfterTheConnectionDrops(t *testing.T) {
	dead := &droppingClient{execErr: errors.New("ssh: connection lost"), healthErr: errors.New("ssh: connection lost")}
	live := &droppingClient{}
	calls := 0
	connect := func(context.Context) (mcp.Client, error) {
		calls++
		if calls == 1 {
			return dead, nil
		}
		return live, nil
	}
	resps := serveLazy(t, connect, lazyExec, lazyExec)
	if !resps[0].Result.IsError || toolText(t, resps[0]) != "ssh: connection lost" {
		t.Fatalf("first call must report the dropped connection: %+v", resps[0])
	}
	if resps[1].Result.IsError || !strings.Contains(toolText(t, resps[1]), "hello from mcp") {
		t.Fatalf("second call must run on a new connection: %+v", resps[1])
	}
	if calls != 2 {
		t.Fatalf("connect ran %d times, want 2", calls)
	}
	if dead.closed != 1 {
		t.Fatalf("dead connection closed %d times, want 1", dead.closed)
	}
	if live.closed != 1 {
		t.Fatalf("live connection closed %d times at exit, want 1", live.closed)
	}
}

func TestMCPLazyKeepsAHealthyConnectionAfterAToolError(t *testing.T) {
	c := &droppingClient{execErr: errors.New("yassd (404): sandbox not found")}
	calls := 0
	connect := func(context.Context) (mcp.Client, error) {
		calls++
		return c, nil
	}
	resps := serveLazy(t, connect, lazyExec, lazyExec)
	for i, r := range resps {
		if !r.Result.IsError || toolText(t, r) != "yassd (404): sandbox not found" {
			t.Fatalf("call %d must report the tool error: %+v", i+1, r)
		}
	}
	if calls != 1 {
		t.Fatalf("connect ran %d times, want 1", calls)
	}
	if c.closed != 1 {
		t.Fatalf("connection closed %d times, want 1 (at exit only)", c.closed)
	}
}

func TestMCPServeStdioDoesNotCloseTheGivenClient(t *testing.T) {
	c := &droppingClient{execErr: errors.New("ssh: connection lost"), healthErr: errors.New("ssh: connection lost")}
	var out bytes.Buffer
	if err := mcp.ServeStdio(context.Background(), c, strings.NewReader(lazyExec+"\n"+lazyExec+"\n"), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if c.closed != 0 {
		t.Fatalf("ServeStdio closed a client it does not own")
	}
	if strings.Count(out.String(), "ssh: connection lost") != 2 {
		t.Fatalf("both calls must reach the given client:\n%s", out.String())
	}
}
