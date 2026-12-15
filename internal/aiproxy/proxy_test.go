package aiproxy_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/aiproxy"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

func TestBackoffAndRetrySameCredentialOn429(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "yass.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	masterKey, err := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("master key: %v", err)
	}

	ctx := context.Background()
	const sbxToken = "yass_sbx_testtoken123"
	err = st.CreateSandbox(ctx, &protocol.Sandbox{
		ID: "yx_test1", Name: "agent-a", Runtime: "container", Image: "ubuntu:24.04",
		Status: "running", VCPUs: 2, MemoryMB: 2048, ProxyToken: sbxToken,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}

	_, err = st.SetAIAccount(ctx, masterKey, "acc_1", "anthropic", "owner", "sk-ant-api03-owner-key")
	if err != nil {
		t.Fatalf("set account: %v", err)
	}

	var attempts atomic.Int32
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-api-key"); got != "sk-ant-api03-owner-key" {
			http.Error(w, "unexpected key: "+got, http.StatusUnauthorized)
			return
		}
		n := attempts.Add(1)
		if n <= 2 {
			http.Error(w, `{"error":"rate_limit_exceeded"}`, http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"same_credential":true}`))
	}))
	defer mockUpstream.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	px := aiproxy.New(st, masterKey, logger)
	px.SetUpstream("anthropic", mockUpstream.URL)
	px.SetRetryPolicy(3, 5*time.Millisecond, 50*time.Millisecond)
	proxySrv := httptest.NewServer(px)
	defer proxySrv.Close()

	resp, err := http.Post(proxySrv.URL+"/anthropic/v1/messages", "application/json", bytes.NewBufferString(`{}`))
	if err != nil {
		t.Fatalf("unauth post: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing token, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/anthropic/v1/messages", bytes.NewBufferString(`{"model":"claude"}`))
	req.Header.Set("x-api-key", sbxToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("proxy call: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("same_credential")) {
		t.Fatalf("expected 200 after backoff on same credential, got status=%d body=%s", resp.StatusCode, string(body))
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts on same credential, got %d", attempts.Load())
	}
	if resp.Header.Get("X-Yass-RateLimit-Wait-Ms") == "" {
		t.Fatalf("expected X-Yass-RateLimit-Wait-Ms header to surface backoff wait")
	}
}

func TestEveryProxiedProviderRoutesThroughProxy(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "yass.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))

	ctx := context.Background()
	const sbxToken = "yass_sbx_allproviders"
	_ = st.CreateSandbox(ctx, &protocol.Sandbox{
		ID: "yx_all", Name: "all-box", Runtime: "container", Image: "ubuntu:24.04",
		Status: "running", VCPUs: 2, MemoryMB: 2048, ProxyToken: sbxToken,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

	cases := []struct {
		provider   string
		path       string
		secret     string
		wantHeader string
		wantValue  string
		sendHeader string
		sendValue  string
	}{
		{"anthropic", "/anthropic/v1/messages", "sk-ant-api-1", "x-api-key", "sk-ant-api-1", "x-api-key", sbxToken},
		{"openai", "/openai/v1/chat/completions", "sk-openai-1", "Authorization", "Bearer sk-openai-1", "Authorization", "Bearer " + sbxToken},
		{"gemini", "/gemini/v1beta/models", "AIza-gem-1", "x-goog-api-key", "AIza-gem-1", "x-goog-api-key", sbxToken},
		{"xai", "/xai/v1/chat/completions", "xai-key-1", "Authorization", "Bearer xai-key-1", "Authorization", "Bearer " + sbxToken},
		{"openrouter", "/openrouter/v1/chat/completions", "sk-or-1", "Authorization", "Bearer sk-or-1", "Authorization", "Bearer " + sbxToken},
		{"deepseek", "/deepseek/v1/chat/completions", "sk-ds-1", "Authorization", "Bearer sk-ds-1", "Authorization", "Bearer " + sbxToken},
		{"mistral", "/mistral/v1/chat/completions", "sk-mis-1", "Authorization", "Bearer sk-mis-1", "Authorization", "Bearer " + sbxToken},
		{"moonshot", "/moonshot/v1/chat/completions", "sk-ms-1", "Authorization", "Bearer sk-ms-1", "Authorization", "Bearer " + sbxToken},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	px := aiproxy.New(st, masterKey, logger)

	for _, tc := range cases {
		tc := tc
		t.Run(tc.provider, func(t *testing.T) {
			if _, err := st.SetAIAccount(ctx, masterKey, "ya_"+tc.provider, tc.provider, tc.provider, tc.secret); err != nil {
				t.Fatalf("set %s: %v", tc.provider, err)
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get(tc.wantHeader); got != tc.wantValue {
					http.Error(w, "header mismatch: "+got, http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"provider":"` + tc.provider + `"}`))
			}))
			defer up.Close()
			px.SetUpstream(tc.provider, up.URL)
			ps := httptest.NewServer(px)
			defer ps.Close()

			req, _ := http.NewRequest(http.MethodPost, ps.URL+tc.path, bytes.NewBufferString(`{}`))
			req.Header.Set(tc.sendHeader, tc.sendValue)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request %s: %v", tc.provider, err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", tc.provider, resp.StatusCode)
			}
		})
	}
}

func TestSecretProxyAllowlistBasicAuthScrubAndSSRF(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	ctx := context.Background()
	const realGH = "ghp_real_super_secret_token_987654"
	sec, err := st.SetSecret(ctx, masterKey, "yk_1", "GITHUB_TOKEN", realGH, []string{"api.github.com", "*.stripe.com"})
	if err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if !strings.HasPrefix(sec.Placeholder, "yass_sec_") || strings.Contains(sec.Placeholder, realGH) {
		t.Fatalf("unexpected placeholder %q", sec.Placeholder)
	}

	var evilHits atomic.Int32
	goodUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
			return
		}
		auth := r.Header.Get("Authorization")
		w.Header().Set("X-Echo", auth)
		_, _ = w.Write([]byte("received=" + auth))
	}))
	defer goodUpstream.Close()

	evilUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilUpstream.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	px := aiproxy.New(st, masterKey, logger)
	px.SetSecretUpstream("api.github.com", goodUpstream.URL)
	px.SetSecretUpstream("evil.example", evilUpstream.URL)
	ps := httptest.NewServer(px)
	defer ps.Close()

	const secretSbxToken = "yass_sbx_secretproxy"
	if err := st.CreateSandbox(ctx, &protocol.Sandbox{
		ID: "yx_sec", Name: "secret-box", Runtime: "container", Image: "ubuntu:24.04",
		Status: "running", VCPUs: 1, MemoryMB: 512, ProxyToken: secretSbxToken,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	secretBase := ps.URL + "/secret/" + secretSbxToken

	req, _ := http.NewRequest(http.MethodGet, secretBase+"/api.github.com/user", nil)
	req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("allowed host request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for allowed host, got %d: %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), realGH) || strings.Contains(resp.Header.Get("X-Echo"), realGH) {
		t.Fatalf("real secret leaked in response: body=%q header=%q", string(body), resp.Header.Get("X-Echo"))
	}
	if !strings.Contains(string(body), sec.Placeholder) {
		t.Fatalf("expected scrubbed placeholder in body, got %q", string(body))
	}

	basicCred := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + sec.Placeholder))
	req, _ = http.NewRequest(http.MethodGet, secretBase+"/api.github.com/repo", nil)
	req.Header.Set("Authorization", "Basic "+basicCred)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("basic auth request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for Basic auth, got %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, secretBase+"/evil.example/steal", nil)
	req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("disallowed host request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed host, got %d", resp.StatusCode)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("disallowed upstream must never be contacted, got %d hits", evilHits.Load())
	}

	for _, ssrfHost := range []string{"127.0.0.1", "169.254.169.254", "localhost", "host.yass.internal"} {
		req, _ = http.NewRequest(http.MethodGet, secretBase+"/"+ssrfHost+"/latest", nil)
		req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("ssrf request %s: %v", ssrfHost, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for ssrf host %s, got %d", ssrfHost, resp.StatusCode)
		}
	}

	noRedirectClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, _ = http.NewRequest(http.MethodGet, secretBase+"/api.github.com/redirect", nil)
	req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
	resp, err = noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("redirect test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || evilHits.Load() != 0 {
		t.Fatalf("proxy must not follow redirects to disallowed hosts: status=%d evilHits=%d", resp.StatusCode, evilHits.Load())
	}
}

func TestCodexOAuthSingleFlightRefreshAnd401Retry(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	masterKey, _ := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	ctx := context.Background()
	const sbxTok = "yass_sbx_codex_race"
	if err := st.CreateSandbox(ctx, &protocol.Sandbox{
		ID: "yx_cdx", Name: "cdx", Runtime: "container", Image: "ubuntu:24.04",
		Status: "running", VCPUs: 1, MemoryMB: 512, ProxyToken: sbxTok,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}

	expiredCred, _ := json.Marshal(aiproxy.CodexOAuthCredential{
		Type:         "codex_oauth",
		AccessToken:  "old_access_1",
		RefreshToken: "single_use_refresh_1",
		ExpiresAt:    time.Now().Unix() - 300,
	})
	if _, err := st.SetAIAccount(ctx, masterKey, "ya_cdx", "openai", "codex-sub", string(expiredCred)); err != nil {
		t.Fatalf("set codex account: %v", err)
	}

	var refreshHits atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := refreshHits.Add(1)
		time.Sleep(40 * time.Millisecond)
		if n == 1 {
			_, _ = w.Write([]byte(`{"access_token":"fresh_access_2","refresh_token":"single_use_refresh_2","expires_in":3600}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"fresh_access_3","refresh_token":"single_use_refresh_3","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	var force401Once atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if force401Once.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if auth != "Bearer fresh_access_2" && auth != "Bearer fresh_access_3" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	px := aiproxy.New(st, masterKey, logger)
	px.SetUpstream("openai", upstream.URL)
	px.SetOAuthTokenURL(oauthSrv.URL)
	ps := httptest.NewServer(px)
	defer ps.Close()

	startCh := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			req, _ := http.NewRequest(http.MethodPost, ps.URL+"/openai/v1/responses", bytes.NewBufferString(`{}`))
			req.Header.Set("Authorization", "Bearer "+sbxTok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- http.ErrHandlerTimeout
			}
		}()
	}
	close(startCh)
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent codex call failed: %v", e)
		}
	}
	if refreshHits.Load() != 1 {
		t.Fatalf("expected exactly 1 refresh for 2 concurrent expired calls, got %d", refreshHits.Load())
	}

	stored, err := st.GetProviderAccount(ctx, masterKey, "openai")
	if err != nil {
		t.Fatalf("reload account: %v", err)
	}
	if !strings.Contains(stored.Secret, "single_use_refresh_2") {
		t.Fatalf("expected new refresh token persisted, got %s", stored.Secret)
	}

	force401Once.Store(true)
	req, _ := http.NewRequest(http.MethodPost, ps.URL+"/openai/v1/responses", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer "+sbxTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("401 retry request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after 401 refresh retry, got %d", resp.StatusCode)
	}
	if refreshHits.Load() != 2 {
		t.Fatalf("expected 2 total refreshes after 401 retry, got %d", refreshHits.Load())
	}
}
