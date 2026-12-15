package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/api"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
)

func TestAPIAuthAndSandboxLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const tok = "yass_test_secret_token"
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := api.NewServer(st, &runtime.MockBackend{}, masterKey, tok, dir, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unauthenticated request must fail with 401
	resp, err := http.Get(ts.URL + "/v1/health")
	if err != nil {
		t.Fatalf("get health: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	// 2. Authenticated health check succeeds
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("auth health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var health protocol.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || health.Runtime != "mock" {
		t.Fatalf("health must report the active runtime, got %q (%v)", health.Runtime, err)
	}

	// 3. Create sandbox
	body, _ := json.Marshal(protocol.CreateSandboxRequest{Name: "alpha", VCPUs: 4, MemoryMB: 4096})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	var created protocol.Sandbox
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.Name != "alpha" || created.ID == "" {
		t.Fatalf("unexpected create response: status=%d sb=%+v", resp.StatusCode, created)
	}

	// 4. Delete sandbox
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/v1/sandboxes/"+created.Name, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete sandbox: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on delete, got %d", resp.StatusCode)
	}
}

func TestIdleAutoPauseAndAutoWake(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const tok = "yass_test_secret_token"
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := api.NewServer(st, &runtime.MockBackend{}, masterKey, tok, dir, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(protocol.CreateSandboxRequest{Name: "sleeper", IdleTimeoutSec: 60})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var created protocol.Sandbox
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.IdleTimeoutSec != 60 {
		t.Fatalf("unexpected create: status=%d sb=%+v", resp.StatusCode, created)
	}

	if n := srv.ReapIdle(context.Background(), time.Now().UTC().Add(10*time.Second)); n != 0 {
		t.Fatalf("expected 0 paused before timeout, got %d", n)
	}
	if n := srv.ReapIdle(context.Background(), time.Now().UTC().Add(120*time.Second)); n != 1 {
		t.Fatalf("expected 1 paused after timeout, got %d", n)
	}

	got, err := st.GetSandbox(context.Background(), created.ID)
	if err != nil || got.Status != "paused" {
		t.Fatalf("expected status=paused, got %+v err=%v", got, err)
	}

	execBody, _ := json.Marshal(protocol.ExecRequest{Command: "echo awake"})
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/"+created.Name+"/exec", bytes.NewReader(execBody))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("exec on paused sandbox: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 auto-wake on exec, got %d", resp.StatusCode)
	}

	got, err = st.GetSandbox(context.Background(), created.ID)
	if err != nil || got.Status != "running" {
		t.Fatalf("expected status=running after auto-wake, got %+v err=%v", got, err)
	}

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/"+created.Name+"/pause", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on pause, got %d", resp.StatusCode)
	}
	got, _ = st.GetSandbox(context.Background(), created.ID)
	if got.Status != "paused" {
		t.Fatalf("expected status=paused after explicit pause, got %s", got.Status)
	}
}

func TestBrowserVerifyAndComputerUseEndpoints(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const tok = "yass_test_secret_token"
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := api.NewServer(st, &runtime.MockBackend{}, masterKey, tok, dir, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(protocol.CreateSandboxRequest{Name: "btest", Browser: true})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var created protocol.Sandbox
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if !created.Browser {
		t.Fatalf("expected created.Browser=true")
	}

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/btest/computer/click", bytes.NewBufferString(`{"x":10,"y":20,"button":"left"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("click failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/btest/computer/key", bytes.NewBufferString(`{"combo":"bad;rm -rf /"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid key combo, got err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/btest/computer/type", bytes.NewBufferString(`{"text":"hello world"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("type failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/btest/computer/scroll", bytes.NewBufferString(`{"x":100,"y":100,"dy":3}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scroll failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/v1/sandboxes/btest/computer/cursor", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("cursor failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()
}
