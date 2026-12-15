package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
)

func TestInspectSandbox(t *testing.T) {
	mb := &runtime.MockBackend{
		ListeningPortsFunc: func(ctx context.Context, id string) ([]int, error) {
			return []int{6080, 9222}, nil
		},
		ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
			return &protocol.ExecResponse{
				ExitCode: 0,
				Stdout: `---LO---
up
---PS---
1 root 0.0 0.1 sleep infinity
42 root 3.2 4.5 /usr/bin/chromium --remote-debugging-port=9222
---BROWSER---
xvfb=1
x11vnc=1
`,
			}, nil
		},
	}
	ts, _ := newBrowserTestServer(t, mb)

	// Create two sandboxes so we can verify recent events are filtered to the inspected sandbox.
	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "alpha", Browser: true})
	resp.Body.Close()
	resp = doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "beta"})
	resp.Body.Close()

	resp = doAuthed(t, http.MethodGet, ts.URL+"/v1/sandboxes/alpha/inspect", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inspect status = %d, want 200", resp.StatusCode)
	}
	var out protocol.SandboxInspectResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Running || !out.HasLoopback {
		t.Fatalf("expected running=true and has_loopback=true, got running=%v has_loopback=%v", out.Running, out.HasLoopback)
	}
	if out.IP != "127.0.0.1" || out.Network != "mock-net" {
		t.Errorf("unexpected network info: ip=%q net=%q", out.IP, out.Network)
	}
	if len(out.ListeningPorts) != 2 || out.ListeningPorts[0] != 6080 || out.ListeningPorts[1] != 9222 {
		t.Errorf("unexpected listening ports: %v", out.ListeningPorts)
	}
	if !out.BrowserServices["xvfb"] || !out.BrowserServices["x11vnc"] || !out.BrowserServices["novnc_6080"] || !out.BrowserServices["cdp_9222"] {
		t.Errorf("expected all browser services up, got %v", out.BrowserServices)
	}
	if len(out.Processes) != 2 || out.Processes[1].PID != 42 {
		t.Errorf("unexpected processes: %+v", out.Processes)
	}
	if out.Stats == nil || out.Stats.PIDs != 4 {
		t.Errorf("unexpected stats: %+v", out.Stats)
	}
	if len(out.RecentEvents) == 0 {
		t.Fatalf("expected recent events for alpha")
	}
	for _, ev := range out.RecentEvents {
		if ev.SandboxID != out.Sandbox.ID {
			t.Errorf("event leaked from another sandbox: got %q, want %q", ev.SandboxID, out.Sandbox.ID)
		}
	}

	// Unknown sandbox -> 404
	resp404 := doAuthed(t, http.MethodGet, ts.URL+"/v1/sandboxes/does-not-exist/inspect", nil)
	resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown inspect status = %d, want 404", resp404.StatusCode)
	}
}

func TestSandboxLogs(t *testing.T) {
	mb := &runtime.MockBackend{
		LogsFunc: func(ctx context.Context, id string, tail int) (string, error) {
			return "container stdout line\n", nil
		},
		ExecFunc: func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
			return &protocol.ExecResponse{
				ExitCode: 0,
				Stdout:   "---YASSLOG:x11vnc---\nvnc ready\n---YASSLOG:chrome---\ncdp listening\n",
			}, nil
		},
	}
	ts, _ := newBrowserTestServer(t, mb)

	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "web", Browser: true})
	resp.Body.Close()

	resp = doAuthed(t, http.MethodGet, ts.URL+"/v1/sandboxes/web/logs?source=all&tail=50", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logs status = %d, want 200", resp.StatusCode)
	}
	var out protocol.SandboxLogsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Logs["container"], "container stdout line") {
		t.Errorf("missing container logs: %+v", out.Logs)
	}
	if !strings.Contains(out.Logs["x11vnc"], "vnc ready") || !strings.Contains(out.Logs["chrome"], "cdp listening") {
		t.Errorf("missing browser logs: %+v", out.Logs)
	}

	// Invalid source -> 400
	bad := doAuthed(t, http.MethodGet, ts.URL+"/v1/sandboxes/web/logs?source=bogus", nil)
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid source status = %d, want 400", bad.StatusCode)
	}
}

func TestStatsAndDoctorEndpoints(t *testing.T) {
	failCheck := false
	mb := &runtime.MockBackend{
		DiagnoseFunc: func(ctx context.Context, dataDir string) []protocol.DoctorCheck {
			if failCheck {
				return []protocol.DoctorCheck{{Name: "gvisor_overlay", Status: "fail", Detail: "missing wrapper"}}
			}
			return []protocol.DoctorCheck{{Name: "gvisor_overlay", Status: "ok", Detail: "wrapper active"}}
		},
	}
	ts, _ := newBrowserTestServer(t, mb)

	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "s1"})
	resp.Body.Close()

	// GET /v1/stats
	stResp := doAuthed(t, http.MethodGet, ts.URL+"/v1/stats", nil)
	defer stResp.Body.Close()
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("stats status = %d, want 200", stResp.StatusCode)
	}
	var st protocol.StatsResponse
	if err := json.NewDecoder(stResp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].Name != "s1" || st.Sandboxes[0].PIDs != 4 {
		t.Fatalf("unexpected stats response: %+v", st.Sandboxes)
	}

	// GET /v1/doctor (ok)
	docResp := doAuthed(t, http.MethodGet, ts.URL+"/v1/doctor", nil)
	var doc protocol.DoctorResponse
	_ = json.NewDecoder(docResp.Body).Decode(&doc)
	docResp.Body.Close()
	if docResp.StatusCode != http.StatusOK || !doc.OK {
		t.Fatalf("doctor ok=false unexpectedly: %+v", doc)
	}

	// GET /v1/doctor (fail)
	failCheck = true
	docResp2 := doAuthed(t, http.MethodGet, ts.URL+"/v1/doctor", nil)
	var doc2 protocol.DoctorResponse
	_ = json.NewDecoder(docResp2.Body).Decode(&doc2)
	docResp2.Body.Close()
	if doc2.OK {
		t.Fatalf("doctor ok=true when fail check present: %+v", doc2)
	}
}

func TestEventsReplayAndFilter(t *testing.T) {
	ts, _ := newBrowserTestServer(t, &runtime.MockBackend{})

	resp := doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "ev-one"})
	resp.Body.Close()
	resp = doAuthed(t, http.MethodPost, ts.URL+"/v1/sandboxes", protocol.CreateSandboxRequest{Name: "ev-two"})
	resp.Body.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/events?replay=10&sandbox=ev-one", nil)
	req.Header.Set("Authorization", "Bearer tok")
	evResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer evResp.Body.Close()

	sc := bufio.NewScanner(evResp.Body)
	var gotEvOne bool
	for i := 0; i < 10 && sc.Scan(); i++ {
		line := sc.Text()
		if strings.Contains(line, "ev-two") {
			t.Fatalf("unexpected event for ev-two in filtered stream: %s", line)
		}
		if strings.Contains(line, "ev-one") {
			gotEvOne = true
			break
		}
	}
	if !gotEvOne {
		t.Fatal("expected replayed event for ev-one")
	}
}
