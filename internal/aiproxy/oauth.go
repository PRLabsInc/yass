package aiproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/store"
)

const defaultCodexOAuthURL = "https://auth.openai.com/oauth/token"
const defaultCodexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

type CodexOAuthCredential struct {
	Type         string `json:"type"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ClientID     string `json:"client_id,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
}

func parseCodexOAuth(raw string) (*CodexOAuthCredential, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var c CodexOAuthCredential
	if err := json.Unmarshal([]byte(trimmed), &c); err != nil {
		return nil, false
	}
	if c.Type != "codex_oauth" || c.AccessToken == "" {
		return nil, false
	}
	return &c, true
}

func (p *Proxy) resolveAuthSecret(ctx context.Context, acc *store.DecryptedAccount) (token string, isCodexOAuth bool, err error) {
	cred, ok := parseCodexOAuth(acc.Secret)
	if !ok {
		return acc.Secret, false, nil
	}
	now := time.Now().Unix()
	if cred.RefreshToken != "" && cred.ExpiresAt > 0 && now >= cred.ExpiresAt-60 {
		refreshed, rerr := p.refreshCodexOAuth(ctx, acc, cred.AccessToken)
		if rerr != nil {
			return "", true, rerr
		}
		return refreshed, true, nil
	}
	return cred.AccessToken, true, nil
}

func (p *Proxy) refreshCodexOAuth(ctx context.Context, acc *store.DecryptedAccount, staleAccessToken string) (string, error) {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	latest, err := p.store.GetProviderAccount(refreshCtx, p.masterKey, acc.Provider)
	if err != nil {
		return "", fmt.Errorf("reload codex credential: %w", err)
	}
	cred, ok := parseCodexOAuth(latest.Secret)
	if !ok {
		return latest.Secret, nil
	}
	if cred.AccessToken != "" && cred.AccessToken != staleAccessToken {
		if cred.ExpiresAt == 0 || time.Now().Unix() < cred.ExpiresAt-60 {
			return cred.AccessToken, nil
		}
	}
	if cred.RefreshToken == "" {
		return "", fmt.Errorf("codex token expired; run yass accounts login codex")
	}

	clientID := cred.ClientID
	if clientID == "" {
		clientID = defaultCodexClientID
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", cred.RefreshToken)
	form.Set("client_id", clientID)

	tokenURL := p.oauthTokenURL
	if tokenURL == "" {
		tokenURL = defaultCodexOAuthURL
	}
	req, err := http.NewRequestWithContext(refreshCtx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("codex token refresh failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("codex token refresh failed (HTTP %d); run yass accounts login codex", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil || tokenResp.AccessToken == "" {
		return "", fmt.Errorf("invalid codex token refresh response; run yass accounts login codex")
	}

	newCred := CodexOAuthCredential{
		Type:         "codex_oauth",
		AccessToken:  tokenResp.AccessToken,
		RefreshToken: tokenResp.RefreshToken,
		ClientID:     clientID,
	}
	if newCred.RefreshToken == "" {
		newCred.RefreshToken = cred.RefreshToken
	}
	if tokenResp.ExpiresIn > 0 {
		newCred.ExpiresAt = time.Now().Unix() + tokenResp.ExpiresIn
	} else {
		newCred.ExpiresAt = time.Now().Unix() + 3600
	}
	rawJSON, err := json.Marshal(newCred)
	if err != nil {
		return "", err
	}
	if _, err := p.store.SetAIAccount(refreshCtx, p.masterKey, latest.ID, latest.Provider, latest.Label, string(rawJSON)); err != nil {
		return "", fmt.Errorf("persist refreshed codex credential: %w", err)
	}
	return newCred.AccessToken, nil
}
