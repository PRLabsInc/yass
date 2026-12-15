package aiproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/store"
)

const maxBufferedBodyBytes = 32 << 20

const (
	sandboxTokenPrefix = "yass_sbx_"
	sandboxTokenHeader = "X-Yass-Sandbox-Token"
)

type Proxy struct {
	store           *store.Store
	masterKey       []byte
	upstreams       map[string]string
	secretUpstreams map[string]string
	client          *http.Client
	secretClient    *http.Client
	logger          *slog.Logger
	maxRetries      int
	baseBackoff     time.Duration
	maxRetryWait    time.Duration
	sleepFn         func(ctx context.Context, d time.Duration) error
	refreshMu       sync.Mutex
	oauthTokenURL   string
}

func New(st *store.Store, masterKey []byte, logger *slog.Logger) *Proxy {
	return &Proxy{
		store:     st,
		masterKey: masterKey,
		upstreams: map[string]string{
			"anthropic":  "https://api.anthropic.com",
			"openai":     "https://api.openai.com",
			"gemini":     "https://generativelanguage.googleapis.com",
			"xai":        "https://api.x.ai",
			"openrouter": "https://openrouter.ai/api",
			"deepseek":   "https://api.deepseek.com",
			"mistral":    "https://api.mistral.ai",
			"moonshot":   "https://api.moonshot.ai",
		},
		secretUpstreams: make(map[string]string),
		client: &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				MaxIdleConns:          100,
				IdleConnTimeout:       90 * time.Second,
				ResponseHeaderTimeout: 120 * time.Second,
			},
		},
		secretClient: newSecretHTTPClient(),
		logger:       logger,
		maxRetries:   3,
		baseBackoff:  2 * time.Second,
		maxRetryWait: 30 * time.Second,
		sleepFn:      sleepWithContext,
	}
}

func (p *Proxy) SetUpstream(provider, baseURL string) {
	p.upstreams[provider] = strings.TrimRight(baseURL, "/")
}

func (p *Proxy) SetSecretUpstream(host, baseURL string) {
	p.secretUpstreams[strings.ToLower(strings.TrimSpace(host))] = strings.TrimRight(baseURL, "/")
}

func (p *Proxy) SetOAuthTokenURL(rawURL string) {
	p.oauthTokenURL = rawURL
}

func (p *Proxy) SetRetryPolicy(maxRetries int, baseBackoff, maxWait time.Duration) {
	p.maxRetries = maxRetries
	p.baseBackoff = baseBackoff
	p.maxRetryWait = maxWait
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isPrivateOrLoopback(r.RemoteAddr) {
		http.Error(w, `{"error":"forbidden: ai proxy accepts local/sandbox traffic only"}`, http.StatusForbidden)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/secret/") {
		p.serveSecretProxy(w, r)
		return
	}

	provider, restPath, ok := splitProviderPath(r.URL.Path)
	if !ok {
		http.Error(w, `{"error":"unknown provider route"}`, http.StatusNotFound)
		return
	}

	upstreamBase, ok := p.upstreams[provider]
	if !ok {
		http.Error(w, `{"error":"unsupported provider"}`, http.StatusNotFound)
		return
	}

	sbxToken := extractSandboxToken(r)
	if sbxToken == "" {
		http.Error(w, `{"error":"missing sandbox proxy token"}`, http.StatusUnauthorized)
		return
	}
	sandboxID, valid := p.store.ValidateSandboxToken(r.Context(), sbxToken)
	if !valid {
		http.Error(w, `{"error":"invalid sandbox proxy token"}`, http.StatusUnauthorized)
		return
	}

	acc, err := p.store.GetProviderAccount(r.Context(), p.masterKey, provider)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, fmt.Sprintf(`{"error":"no %s credential configured; run yass accounts add %s --key ..."}`, provider, provider), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		p.logger.Error("aiproxy load credential failed", "provider", provider, "err", err)
		http.Error(w, `{"error":"internal proxy error"}`, http.StatusInternalServerError)
		return
	}

	var bodyBytes []byte
	if r.Body != nil {
		bodyBytes, err = io.ReadAll(io.LimitReader(r.Body, maxBufferedBodyBytes+1))
		if err != nil {
			http.Error(w, `{"error":"failed to read request body"}`, http.StatusBadRequest)
			return
		}
		if len(bodyBytes) > maxBufferedBodyBytes {
			http.Error(w, `{"error":"request body too large"}`, http.StatusRequestEntityTooLarge)
			return
		}
	}

	targetURL, err := buildTargetURL(upstreamBase, restPath, r.URL.RawQuery)
	if err != nil {
		http.Error(w, `{"error":"invalid target url"}`, http.StatusBadRequest)
		return
	}

	authToken, isCodexOAuth, err := p.resolveAuthSecret(r.Context(), acc)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusUnauthorized)
		return
	}

	var lastResp *http.Response
	var totalWait time.Duration
	refreshedOn401 := false
	attempts := p.maxRetries + 1
	for attempt := 0; attempt < attempts; attempt++ {
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, `{"error":"failed to build upstream request"}`, http.StatusInternalServerError)
			return
		}
		copyHeaders(upReq.Header, r.Header)
		injectAuth(upReq.Header, provider, authToken)

		resp, err := p.client.Do(upReq)
		if err != nil {
			p.logger.Warn("aiproxy upstream error", "provider", provider, "account", acc.Label, "err", err)
			http.Error(w, fmt.Sprintf(`{"error":"upstream error: %s"}`, err.Error()), http.StatusBadGateway)
			return
		}

		if resp.StatusCode == http.StatusUnauthorized && isCodexOAuth && !refreshedOn401 {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			refreshedOn401 = true
			newTok, rerr := p.refreshCodexOAuth(r.Context(), acc, authToken)
			if rerr != nil {
				http.Error(w, fmt.Sprintf(`{"error":%q}`, rerr.Error()), http.StatusUnauthorized)
				return
			}
			authToken = newTok
			attempt--
			continue
		}

		if shouldBackoff(resp.StatusCode) && attempt < attempts-1 {
			wait := computeWait(resp.Header.Get("Retry-After"), p.baseBackoff, attempt, p.maxRetryWait)
			p.logger.Warn("aiproxy rate limited, backing off on same credential",
				"sandbox", sandboxID,
				"provider", provider,
				"account", acc.Label,
				"status", resp.StatusCode,
				"attempt", attempt+1,
				"wait_ms", wait.Milliseconds(),
			)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			totalWait += wait
			if err := p.sleepFn(r.Context(), wait); err != nil {
				http.Error(w, `{"error":"request canceled during rate-limit backoff"}`, http.StatusGatewayTimeout)
				return
			}
			continue
		}

		lastResp = resp
		break
	}

	if lastResp == nil {
		http.Error(w, `{"error":"upstream request failed"}`, http.StatusBadGateway)
		return
	}
	defer lastResp.Body.Close()

	copyHeaders(w.Header(), lastResp.Header)
	if totalWait > 0 {
		w.Header().Set("X-Yass-RateLimit-Wait-Ms", strconv.FormatInt(totalWait.Milliseconds(), 10))
	}
	w.WriteHeader(lastResp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 16*1024)
	for {
		n, readErr := lastResp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func computeWait(retryAfter string, base time.Duration, attempt int, maxWait time.Duration) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if maxWait > 0 && d > maxWait {
			return maxWait
		}
		return d
	}
	d := base << attempt
	if maxWait > 0 && d > maxWait {
		return maxWait
	}
	return d
}

func shouldBackoff(status int) bool {
	return status == http.StatusTooManyRequests || status == 529
}

func isPrivateOrLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func splitProviderPath(p string) (provider, rest string, ok bool) {
	trimmed := strings.TrimPrefix(p, "/")
	prov, remainder, found := strings.Cut(trimmed, "/")
	if !found || prov == "" {
		return "", "", false
	}
	return strings.ToLower(prov), "/" + remainder, true
}

func extractSandboxToken(r *http.Request) string {
	if v := r.Header.Get("x-api-key"); strings.HasPrefix(v, "yass_sbx_") {
		return v
	}
	if v := r.Header.Get("x-goog-api-key"); strings.HasPrefix(v, "yass_sbx_") {
		return v
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if strings.HasPrefix(tok, "yass_sbx_") {
			return tok
		}
	}
	return ""
}

func injectAuth(h http.Header, provider, secret string) {
	secret = strings.Join(strings.Fields(secret), "")
	h.Del("Authorization")
	h.Del("x-api-key")
	h.Del("x-goog-api-key")
	switch provider {
	case "anthropic":
		if strings.HasPrefix(secret, "sk-ant-oat") {
			h.Set("Authorization", "Bearer "+secret)
			if beta := h.Get("anthropic-beta"); !strings.Contains(beta, "oauth-2025-04-20") {
				if beta == "" {
					h.Set("anthropic-beta", "oauth-2025-04-20")
				} else {
					h.Set("anthropic-beta", beta+",oauth-2025-04-20")
				}
			}
		} else {
			h.Set("x-api-key", secret)
		}
	case "gemini":
		h.Set("x-goog-api-key", secret)
	default:
		h.Set("Authorization", "Bearer "+secret)
	}
}

func buildTargetURL(base, restPath, rawQuery string) (string, error) {
	u, err := url.Parse(base + restPath)
	if err != nil {
		return "", err
	}
	u.RawQuery = rawQuery
	return u.String(), nil
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Connection") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
