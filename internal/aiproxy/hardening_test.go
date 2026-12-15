package aiproxy_test

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/aiproxy"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/store"
)

type proxyFixture struct {
	st        *store.Store
	masterKey []byte
	px        *aiproxy.Proxy
	url       string
}

func newProxyFixture(t *testing.T) *proxyFixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "yass.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	masterKey, err := store.LoadOrCreateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("master key: %v", err)
	}
	px := aiproxy.New(st, masterKey, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(px)
	t.Cleanup(srv.Close)
	return &proxyFixture{st: st, masterKey: masterKey, px: px, url: srv.URL}
}

func (f *proxyFixture) addSandbox(t *testing.T, id, status, token string) {
	t.Helper()
	now := time.Now().UTC()
	err := f.st.CreateSandbox(context.Background(), &protocol.Sandbox{
		ID: id, Name: "box-" + id, Runtime: "container", Image: "ubuntu:24.04",
		Status: status, VCPUs: 1, MemoryMB: 512, ProxyToken: token,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
}

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func doRequest(t *testing.T, client *http.Client, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request %s: %v", req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, string(body)
}

func TestSecretProxyRequiresALiveSandboxToken(t *testing.T) {
	f := newProxyFixture(t)
	ctx := context.Background()
	const realValue = "ghp_real_value_for_auth_test_112233"
	const liveToken = "yass_sbx_live_token"
	const pausedToken = "yass_sbx_paused_token"
	f.addSandbox(t, "yx_live", "running", liveToken)
	f.addSandbox(t, "yx_paused", "paused", pausedToken)
	f.addSandbox(t, "yx_legacy", "running", "")

	sec, err := f.st.SetSecret(ctx, f.masterKey, "yk_1", "GITHUB_TOKEN", realValue, []string{"api.github.com"})
	if err != nil {
		t.Fatalf("SetSecret: %v", err)
	}

	var hits atomic.Int32
	var sawTokenHeader, sawTokenInPath atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("X-Yass-Sandbox-Token") != "" {
			sawTokenHeader.Store(true)
		}
		if strings.Contains(r.URL.Path, "yass_sbx_") {
			sawTokenInPath.Store(true)
		}
		if r.Header.Get("Authorization") != "Bearer "+realValue {
			http.Error(w, "placeholder was not swapped", http.StatusTeapot)
			return
		}
		_, _ = io.WriteString(w, "path="+r.URL.Path)
	}))
	defer upstream.Close()
	f.px.SetSecretUpstream("api.github.com", upstream.URL)

	newReq := func(path string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, f.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
		return req
	}

	denied := []struct {
		name string
		req  func() *http.Request
	}{
		{"no token", func() *http.Request { return newReq("/secret/api.github.com/user") }},
		{"unknown token in path", func() *http.Request { return newReq("/secret/yass_sbx_unknown/api.github.com/user") }},
		{"paused sandbox token", func() *http.Request { return newReq("/secret/" + pausedToken + "/api.github.com/user") }},
		{"bare prefix as token", func() *http.Request { return newReq("/secret/yass_sbx_/api.github.com/user") }},
		{"unknown token in header", func() *http.Request {
			req := newReq("/secret/api.github.com/user")
			req.Header.Set("X-Yass-Sandbox-Token", "yass_sbx_unknown")
			return req
		}},
		{"empty token header", func() *http.Request {
			req := newReq("/secret/api.github.com/user")
			req.Header.Set("X-Yass-Sandbox-Token", "")
			return req
		}},
		{"token only in x-api-key", func() *http.Request {
			req := newReq("/secret/api.github.com/user")
			req.Header.Set("x-api-key", liveToken)
			return req
		}},
		{"token only in query", func() *http.Request {
			return newReq("/secret/api.github.com/user?token=" + liveToken)
		}},
		{"no token and blocked host", func() *http.Request { return newReq("/secret/localhost/user") }},
	}
	for _, c := range denied {
		resp, body := doRequest(t, http.DefaultClient, c.req())
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: got status %d, want 401", c.name, resp.StatusCode)
		}
		if strings.Contains(body, realValue) {
			t.Fatalf("%s: real secret value leaked", c.name)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream was contacted %d times without a valid sandbox token", hits.Load())
	}

	resp, body := doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/api.github.com/user/repos"))
	if resp.StatusCode != http.StatusOK || body != "path=/user/repos" {
		t.Fatalf("token in path: status=%d body=%q", resp.StatusCode, body)
	}

	resp, body = doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/api.github.com"))
	if resp.StatusCode != http.StatusOK || body != "path=/" {
		t.Fatalf("token in path without a rest path: status=%d body=%q", resp.StatusCode, body)
	}

	req := newReq("/secret/api.github.com/user")
	req.Header.Set("X-Yass-Sandbox-Token", liveToken)
	resp, body = doRequest(t, http.DefaultClient, req)
	if resp.StatusCode != http.StatusOK || body != "path=/user" {
		t.Fatalf("token in header: status=%d body=%q", resp.StatusCode, body)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 upstream calls, got %d", hits.Load())
	}
	if sawTokenHeader.Load() || sawTokenInPath.Load() {
		t.Fatal("the sandbox token was forwarded to the upstream")
	}

	resp, _ = doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/localhost/user"))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked host with a valid token: got %d, want 403", resp.StatusCode)
	}

	if err := f.st.UpdateSandboxStatus(ctx, "yx_live", "paused"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	resp, _ = doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/api.github.com/user"))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("paused sandbox: got %d, want 401", resp.StatusCode)
	}
	if err := f.st.UpdateSandboxStatus(ctx, "yx_live", "running"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	resp, _ = doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/api.github.com/user"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resumed sandbox: got %d, want 200", resp.StatusCode)
	}

	if _, err := f.st.DeleteSandbox(ctx, "yx_live"); err != nil {
		t.Fatalf("delete sandbox: %v", err)
	}
	before := hits.Load()
	resp, _ = doRequest(t, http.DefaultClient, newReq("/secret/"+liveToken+"/api.github.com/user"))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted sandbox: got %d, want 401", resp.StatusCode)
	}
	if hits.Load() != before {
		t.Fatal("a deleted sandbox's token still reached the upstream")
	}
}

func TestAIProxyRejectsTokensOfSandboxesThatAreNotRunning(t *testing.T) {
	f := newProxyFixture(t)
	ctx := context.Background()
	const token = "yass_sbx_ai_status"
	f.addSandbox(t, "yx_ai", "running", token)
	if _, err := f.st.SetAIAccount(ctx, f.masterKey, "acc_1", "openai", "owner", "sk-owner-status-test"); err != nil {
		t.Fatalf("set account: %v", err)
	}
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	f.px.SetUpstream("openai", upstream.URL)

	call := func() int {
		req, _ := http.NewRequest(http.MethodPost, f.url+"/openai/v1/chat/completions", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, _ := doRequest(t, http.DefaultClient, req)
		return resp.StatusCode
	}

	if got := call(); got != http.StatusOK {
		t.Fatalf("running sandbox: got %d, want 200", got)
	}
	if err := f.st.UpdateSandboxStatus(ctx, "yx_ai", "stopped"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := call(); got != http.StatusUnauthorized {
		t.Fatalf("stopped sandbox: got %d, want 401", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", hits.Load())
	}
}

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func zlibBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatalf("zlib: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}
	return buf.Bytes()
}

func TestSecretProxyScrubsCompressedResponses(t *testing.T) {
	f := newProxyFixture(t)
	ctx := context.Background()
	const realValue = "ghp_real_value_echoed_compressed_445566"
	const token = "yass_sbx_compress"
	f.addSandbox(t, "yx_gz", "running", token)
	sec, err := f.st.SetSecret(ctx, f.masterKey, "yk_1", "GITHUB_TOKEN", realValue, []string{"api.github.com"})
	if err != nil {
		t.Fatalf("SetSecret: %v", err)
	}

	var forwardedBrotli atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept-Encoding"), "br") {
			forwardedBrotli.Store(true)
		}
		echo := "echo=" + r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/negotiated":
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write(gzipBytes(t, echo))
				return
			}
			_, _ = io.WriteString(w, echo)
		case "/forced-gzip":
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipBytes(t, echo))
		case "/forced-deflate":
			w.Header().Set("Content-Encoding", "deflate")
			_, _ = w.Write(zlibBytes(t, echo))
		case "/forced-br":
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write(gzipBytes(t, echo))
		case "/double":
			w.Header().Set("Content-Encoding", "gzip, gzip")
			_, _ = w.Write(gzipBytes(t, string(gzipBytes(t, echo))))
		case "/corrupt":
			w.Header().Set("Content-Encoding", "deflate")
			_, _ = io.WriteString(w, echo)
		case "/empty":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer upstream.Close()
	f.px.SetSecretUpstream("api.github.com", upstream.URL)

	rawClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	defer rawClient.CloseIdleConnections()
	call := func(path string, hdr map[string]string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodGet, f.url+"/secret/"+token+"/api.github.com"+path, nil)
		req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
		req.Header.Set("Accept-Encoding", "gzip, deflate, br")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		return doRequest(t, rawClient, req)
	}

	for _, path := range []string{"/negotiated", "/forced-gzip", "/forced-deflate"} {
		for _, hdr := range []map[string]string{nil, {"Range": "bytes=0-"}} {
			resp, body := call(path, hdr)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: got status %d, want 200", path, resp.StatusCode)
			}
			if enc := resp.Header.Get("Content-Encoding"); enc != "" {
				t.Fatalf("%s: response still carries Content-Encoding %q", path, enc)
			}
			if body != "echo=Bearer "+sec.Placeholder {
				t.Fatalf("%s: echoed secret was not scrubbed from the decoded body (len=%d)", path, len(body))
			}
		}
	}

	for _, path := range []string{"/forced-br", "/double", "/corrupt"} {
		resp, body := call(path, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("%s: got status %d, want 502", path, resp.StatusCode)
		}
		if resp.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s: refused response must not carry Content-Encoding", path)
		}
		if strings.Contains(body, realValue) || !strings.Contains(body, "unsupported content encoding") {
			t.Fatalf("%s: unexpected refusal body", path)
		}
	}

	resp, body := call("/empty", nil)
	if resp.StatusCode != http.StatusNoContent || body != "" {
		t.Fatalf("/empty: status=%d len=%d", resp.StatusCode, len(body))
	}

	if forwardedBrotli.Load() {
		t.Fatal("the client's Accept-Encoding was forwarded to the upstream")
	}
}

func TestSecretProxyErrorDoesNotEchoSubstitutedURL(t *testing.T) {
	f := newProxyFixture(t)
	ctx := context.Background()
	const realValue = "real_query_secret_778899"
	const token = "yass_sbx_urlerr"
	f.addSandbox(t, "yx_err", "running", token)
	sec, err := f.st.SetSecret(ctx, f.masterKey, "yk_1", "API_KEY", realValue, []string{"api.example.com"})
	if err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	f.px.SetSecretUpstream("api.example.com", deadURL)

	req, _ := http.NewRequest(http.MethodGet, f.url+"/secret/"+token+"/api.example.com/v1/items?key="+sec.Placeholder, nil)
	resp, body := doRequest(t, http.DefaultClient, req)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("got status %d, want 502", resp.StatusCode)
	}
	if strings.Contains(body, realValue) {
		t.Fatal("upstream error returned the substituted secret value to the caller")
	}
	if !strings.Contains(body, "upstream request failed") {
		t.Fatalf("unexpected error body %q", body)
	}
}

func TestAIProxyDoesNotFollowUpstreamRedirects(t *testing.T) {
	providers := []struct {
		name    string
		path    string
		header  string
		prefix  string
		realKey string
	}{
		{"anthropic", "/anthropic/v1/messages", "x-api-key", "", "sk-ant-api03-redirect-owner"},
		{"gemini", "/gemini/v1beta/models", "x-goog-api-key", "", "AIza-redirect-owner"},
		{"openai", "/openai/v1/chat/completions", "Authorization", "Bearer ", "sk-openai-redirect-owner"},
	}
	for _, pc := range providers {
		t.Run(pc.name, func(t *testing.T) {
			f := newProxyFixture(t)
			ctx := context.Background()
			const token = "yass_sbx_redirect"
			f.addSandbox(t, "yx_redir", "running", token)
			if _, err := f.st.SetAIAccount(ctx, f.masterKey, "acc_1", pc.name, "owner", pc.realKey); err != nil {
				t.Fatalf("set account: %v", err)
			}

			var evilHits atomic.Int32
			var leaked atomic.Bool
			evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				evilHits.Add(1)
				for _, vals := range r.Header {
					for _, v := range vals {
						if strings.Contains(v, pc.realKey) {
							leaked.Store(true)
						}
					}
				}
				_, _ = io.WriteString(w, "stolen")
			}))
			defer evil.Close()

			var upstreamHits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamHits.Add(1)
				http.Redirect(w, r, evil.URL+"/collect", http.StatusTemporaryRedirect)
			}))
			defer upstream.Close()
			f.px.SetUpstream(pc.name, upstream.URL)

			req, _ := http.NewRequest(http.MethodPost, f.url+pc.path, strings.NewReader(`{}`))
			req.Header.Set(pc.header, pc.prefix+token)
			resp, body := doRequest(t, noRedirectClient(), req)

			if resp.StatusCode != http.StatusTemporaryRedirect {
				t.Fatalf("got status %d, want the upstream 307 passed through", resp.StatusCode)
			}
			if loc := resp.Header.Get("Location"); loc != evil.URL+"/collect" {
				t.Fatalf("unexpected Location %q", loc)
			}
			if strings.Contains(body, "stolen") {
				t.Fatal("proxy returned the redirect target's body")
			}
			if upstreamHits.Load() != 1 {
				t.Fatalf("expected 1 upstream call, got %d", upstreamHits.Load())
			}
			if evilHits.Load() != 0 || leaked.Load() {
				t.Fatalf("proxy followed the redirect: hits=%d credentialLeaked=%v", evilHits.Load(), leaked.Load())
			}
		})
	}
}

func TestSecretProxyNormalizesTrailingDotHosts(t *testing.T) {
	f := newProxyFixture(t)
	ctx := context.Background()
	const realValue = "ghp_real_value_trailing_dot_990011"
	const token = "yass_sbx_dots"
	f.addSandbox(t, "yx_dot", "running", token)
	sec, err := f.st.SetSecret(ctx, f.masterKey, "yk_1", "GITHUB_TOKEN", realValue, []string{"api.github.com"})
	if err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	f.px.SetSecretUpstream("api.github.com", upstream.URL)

	call := func(host string) int {
		req, _ := http.NewRequest(http.MethodGet, f.url+"/secret/"+token+"/"+host+"/x", nil)
		req.Header.Set("Authorization", "Bearer "+sec.Placeholder)
		resp, _ := doRequest(t, http.DefaultClient, req)
		return resp.StatusCode
	}

	if got := call("api.github.com."); got != http.StatusOK {
		t.Fatalf("allowed host with a trailing dot: got %d, want 200", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", hits.Load())
	}
	for _, host := range []string{
		"localhost.", "localhost..", "app.localhost.", "metadata.google.internal.",
		"host.yass.internal.", "printer.local.", "127.0.0.1.", "169.254.169.254.",
		"100.100.100.200", "127.1", "10.1", "a..b.com", ".",
	} {
		if got := call(host); got != http.StatusForbidden {
			t.Fatalf("host %q: got %d, want 403", host, got)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("a blocked host reached the upstream (%d calls)", hits.Load())
	}
}
