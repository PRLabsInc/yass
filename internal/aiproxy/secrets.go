package aiproxy

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/store"
)

var secretPlaceholderRe = regexp.MustCompile(`yass_sec_[0-9a-f]{24}`)

func newSecretHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			MaxIdleConns:          50,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 120 * time.Second,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				for _, ip := range ips {
					if isBlockedSecretIP(ip.IP) {
						return nil, fmt.Errorf("blocked target ip %s", ip.IP.String())
					}
					conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
					if dialErr == nil {
						return conn, nil
					}
				}
				return nil, fmt.Errorf("failed to dial %s", addr)
			},
		},
	}
}

var blockedSecretNets = mustParseCIDRs(
	"0.0.0.0/8",
	"100.64.0.0/10",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"2001:db8::/32",
	"2002::/16",
)

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

func isBlockedSecretIP(ip net.IP) bool {
	if ip == nil ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() {
		return true
	}
	for _, n := range blockedSecretNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func normalizeSecretHost(host string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
}

func validateSecretTargetHost(host string) bool {
	h := normalizeSecretHost(host)
	if h == "" || strings.ContainsAny(h, "/@: ") {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return false
	}
	if net.ParseIP(h) != nil {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" {
			return false
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

func isSandboxTokenShape(v string) bool {
	return strings.HasPrefix(v, sandboxTokenPrefix) && !strings.Contains(v, ".")
}

func splitSecretPath(path string) (token, host, rest string, ok bool) {
	trimmed := strings.TrimPrefix(path, "/secret/")
	if trimmed == "" || trimmed == path {
		return "", "", "", false
	}
	first, remainder, _ := strings.Cut(trimmed, "/")
	if isSandboxTokenShape(first) {
		token = first
		trimmed = remainder
	}
	hostPart, restPart, hasRest := strings.Cut(trimmed, "/")
	host = normalizeSecretHost(hostPart)
	if !validateSecretTargetHost(host) {
		return token, "", "", false
	}
	if hasRest {
		return token, host, "/" + restPart, true
	}
	return token, host, "/", true
}

func secretProxySandboxToken(r *http.Request, pathToken string) string {
	if pathToken != "" {
		return pathToken
	}
	if v := strings.TrimSpace(r.Header.Get(sandboxTokenHeader)); strings.HasPrefix(v, sandboxTokenPrefix) {
		return v
	}
	return ""
}

func decodeSecretResponseBody(encoding string, raw []byte) ([]byte, bool) {
	var rd io.Reader
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		defer zr.Close()
		rd = zr
	case "deflate":
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		defer zr.Close()
		rd = zr
	default:
		return nil, false
	}
	decoded, err := io.ReadAll(io.LimitReader(rd, maxBufferedBodyBytes+1))
	if err != nil || len(decoded) > maxBufferedBodyBytes {
		return nil, false
	}
	return decoded, true
}

func (p *Proxy) serveSecretProxy(w http.ResponseWriter, r *http.Request) {
	pathToken, targetHost, restPath, ok := splitSecretPath(r.URL.Path)

	sbxToken := secretProxySandboxToken(r, pathToken)
	if sbxToken == "" {
		http.Error(w, `{"error":"missing sandbox proxy token"}`, http.StatusUnauthorized)
		return
	}
	if _, valid := p.store.ValidateSandboxToken(r.Context(), sbxToken); !valid {
		http.Error(w, `{"error":"invalid sandbox proxy token"}`, http.StatusUnauthorized)
		return
	}

	if !ok {
		http.Error(w, `{"error":"forbidden: invalid or non-public target host"}`, http.StatusForbidden)
		return
	}

	var bodyBytes []byte
	var err error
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

	placeholders := collectPlaceholders(r.Header, r.URL.RawQuery, bodyBytes)
	if len(placeholders) == 0 {
		http.Error(w, `{"error":"unauthorized: no secret placeholder present"}`, http.StatusUnauthorized)
		return
	}

	resolved := make(map[string]*store.DecryptedSecret, len(placeholders))
	for ph := range placeholders {
		sec, err := p.store.GetDecryptedSecretByPlaceholder(r.Context(), p.masterKey, ph)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, `{"error":"unauthorized: unknown secret placeholder"}`, http.StatusUnauthorized)
			return
		}
		if err != nil {
			p.logger.Error("secret proxy load failed", "err", err)
			http.Error(w, `{"error":"internal proxy error"}`, http.StatusInternalServerError)
			return
		}
		if !store.SecretHostAllowed(sec.AllowedHosts, targetHost) {
			http.Error(w, fmt.Sprintf(`{"error":"forbidden: secret %s is not allowed for host %s"}`, sec.Name, targetHost), http.StatusForbidden)
			return
		}
		resolved[ph] = sec
	}

	upstreamBase := "https://" + targetHost
	client := p.secretClient
	if override, hasOverride := p.secretUpstreams[targetHost]; hasOverride {
		upstreamBase = override
		client = &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	rawQuery := replacePlaceholdersString(r.URL.RawQuery, resolved)
	outBody := []byte(replacePlaceholdersString(string(bodyBytes), resolved))
	targetURL, err := buildTargetURL(upstreamBase, restPath, rawQuery)
	if err != nil {
		http.Error(w, `{"error":"invalid target url"}`, http.StatusBadRequest)
		return
	}

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(outBody))
	if err != nil {
		http.Error(w, `{"error":"failed to build upstream request"}`, http.StatusInternalServerError)
		return
	}
	for k, vals := range r.Header {
		if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") || strings.EqualFold(k, "Connection") || strings.EqualFold(k, sandboxTokenHeader) || strings.EqualFold(k, "Accept-Encoding") {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, replaceHeaderValue(k, v, resolved))
		}
	}

	resp, err := client.Do(outReq)
	if err != nil {
		cause := err
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			cause = urlErr.Err
		}
		msg := scrubSecretValues("upstream request failed: "+cause.Error(), resolved)
		http.Error(w, fmt.Sprintf(`{"error":%q}`, msg), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBufferedBodyBytes))
	if err != nil {
		http.Error(w, `{"error":"failed to read upstream response"}`, http.StatusBadGateway)
		return
	}
	decodedBody := false
	encodings := resp.Header.Values("Content-Encoding")
	if len(respBody) > 0 && len(encodings) > 0 && !(len(encodings) == 1 && strings.EqualFold(strings.TrimSpace(encodings[0]), "identity")) {
		if len(encodings) != 1 {
			http.Error(w, `{"error":"upstream response uses an unsupported content encoding"}`, http.StatusBadGateway)
			return
		}
		decoded, ok := decodeSecretResponseBody(encodings[0], respBody)
		if !ok {
			http.Error(w, `{"error":"upstream response uses an unsupported content encoding"}`, http.StatusBadGateway)
			return
		}
		respBody = decoded
		decodedBody = true
	}
	scrubbedBody := scrubSecretValues(string(respBody), resolved)

	for k, vals := range resp.Header {
		if strings.EqualFold(k, "Content-Length") || strings.EqualFold(k, "Transfer-Encoding") || strings.EqualFold(k, "Connection") {
			continue
		}
		if decodedBody && strings.EqualFold(k, "Content-Encoding") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, scrubSecretValues(v, resolved))
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.WriteString(w, scrubbedBody)
}

func collectPlaceholders(hdr http.Header, rawQuery string, body []byte) map[string]struct{} {
	found := make(map[string]struct{})
	addMatches := func(s string) {
		for _, m := range secretPlaceholderRe.FindAllString(s, -1) {
			found[m] = struct{}{}
		}
	}
	addMatches(rawQuery)
	addMatches(string(body))
	for k, vals := range hdr {
		for _, v := range vals {
			addMatches(v)
			if strings.EqualFold(k, "Authorization") && strings.HasPrefix(v, "Basic ") {
				if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "Basic ")); err == nil {
					addMatches(string(decoded))
				}
			}
		}
	}
	return found
}

func replacePlaceholdersString(s string, resolved map[string]*store.DecryptedSecret) string {
	out := s
	for ph, sec := range resolved {
		out = strings.ReplaceAll(out, ph, sec.Value)
	}
	return out
}

func replaceHeaderValue(key, val string, resolved map[string]*store.DecryptedSecret) string {
	if strings.EqualFold(key, "Authorization") && strings.HasPrefix(val, "Basic ") {
		if decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(val, "Basic ")); err == nil {
			replaced := replacePlaceholdersString(string(decoded), resolved)
			if replaced != string(decoded) {
				return "Basic " + base64.StdEncoding.EncodeToString([]byte(replaced))
			}
		}
	}
	return replacePlaceholdersString(val, resolved)
}

func scrubSecretValues(s string, resolved map[string]*store.DecryptedSecret) string {
	out := s
	for ph, sec := range resolved {
		if sec.Value != "" {
			out = strings.ReplaceAll(out, sec.Value, ph)
		}
	}
	return out
}
