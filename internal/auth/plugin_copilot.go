package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	copilotClientID       = "Iv1.b507a08c87ecfe98"
	copilotDeviceCodeURL  = "https://github.com/login/device/code"
	copilotAccessTokenURL = "https://github.com/login/oauth/access_token"
	copilotTokenExchange  = "https://api.github.com/copilot_internal/v2/token"
)

// CopilotPlugin implements GitHub Copilot OAuth Device Flow + Copilot session token exchange natively in Go.
type CopilotPlugin struct {
	Client *http.Client
}

func NewCopilotPlugin() *CopilotPlugin {
	return &CopilotPlugin{
		Client: &http.Client{Timeout: 30 * time.Second},
	}
}

func (p *CopilotPlugin) Info() PluginInfo {
	return PluginInfo{
		Name:        "copilot",
		Label:       "GitHub Copilot",
		Source:      "builtin",
		Flow:        "device_code",
		Providers:   []string{"copilot"},
		Description: "GitHub Copilot OAuth device code sign-in and Copilot API token exchange",
	}
}

func (p *CopilotPlugin) envGitHubToken() string {
	for _, k := range []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func (p *CopilotPlugin) HasLogin(store *Store) bool {
	if p.envGitHubToken() != "" {
		return true
	}
	if store == nil {
		return false
	}
	cred := store.ActivePluginCredential("copilot")
	return cred != nil && (cred.RefreshToken != "" || cred.AccessToken != "")
}

func (p *CopilotPlugin) StatusDetail(store *Store) string {
	if p.envGitHubToken() != "" {
		return "environment token"
	}
	if store != nil {
		if cred := store.ActivePluginCredential("copilot"); cred != nil {
			if cred.Email != "" {
				return cred.Email
			}
			if cred.Subject != "" {
				return cred.Subject
			}
		}
	}
	return "signed in"
}

func (p *CopilotPlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	ApplyBearerOrHeader(req, cred, "Authorization", "Bearer ")
	req.Header.Set("Editor-Version", "vscode/1.99.0")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.0")
	req.Header.Set("Copilot-Integration-Id", "vscode-chat")
	return nil
}

func (p *CopilotPlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	if !opts.AllowPlaintext && store != nil {
		// Still proceed when invoked explicitly with AllowPlaintext, otherwise caller asks consent first.
	}
	tok, err := RunDeviceCodeFlow(
		ctx,
		p.Client,
		copilotDeviceCodeURL,
		copilotAccessTokenURL,
		copilotClientID,
		[]string{"read:user"},
		nil,
		nil,
		opts,
		"freehand",
	)
	if err != nil {
		return nil, false, err
	}
	ghToken := jsonString(tok["access_token"])
	if ghToken == "" {
		return nil, false, &AuthError{Message: "GitHub device sign-in did not return an access token"}
	}
	loginName := p.fetchGitHubLogin(ctx, ghToken)
	if loginName == "" {
		loginName = "github-user"
	}
	cred := &Credential{
		RefreshToken: ghToken, // Long-lived GitHub OAuth token stored as RefreshToken; Copilot API token exchanged on demand.
		Subject:      loginName,
		Email:        loginName,
		ClientID:     copilotClientID,
	}
	if err := p.exchangeCopilotToken(ctx, cred); err != nil {
		// Save GitHub token anyway only if exchange succeeded; otherwise fail clearly.
		return nil, false, err
	}
	if store != nil {
		if err := store.SavePluginCredential("copilot", loginName, cred); err != nil {
			return nil, false, err
		}
	}
	return cred, true, nil
}

func (p *CopilotPlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	if envTok := p.envGitHubToken(); envTok != "" {
		cred := &Credential{RefreshToken: envTok, Subject: "env"}
		if err := p.exchangeCopilotToken(ctx, cred); err != nil {
			return nil, err
		}
		return cred, nil
	}
	if store == nil {
		return nil, &NeedLoginError{Message: "not signed in with GitHub Copilot; run `freehand login copilot`"}
	}
	cred := store.ActivePluginCredential("copilot")
	if cred == nil || cred.RefreshToken == "" {
		return nil, &NeedLoginError{Message: "not signed in with GitHub Copilot; run `freehand login copilot`"}
	}
	now := float64(time.Now().Unix())
	if !forceRefresh && cred.AccessToken != "" && cred.ExpiresAt-60 > now {
		return cred, nil
	}
	if err := p.exchangeCopilotToken(ctx, cred); err != nil {
		return nil, err
	}
	_ = store.SavePluginCredential("copilot", cred.Subject, cred)
	return cred, nil
}

func (p *CopilotPlugin) Logout(_ context.Context, store *Store) (bool, error) {
	if store != nil {
		if err := store.ClearPluginCredential("copilot"); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (p *CopilotPlugin) exchangeCopilotToken(ctx context.Context, cred *Credential) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, copilotTokenExchange, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "token "+cred.RefreshToken)
	req.Header.Set("User-Agent", "freehand")
	req.Header.Set("Editor-Version", "vscode/1.99.0")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.0")
	resp, err := p.Client.Do(req)
	if err != nil {
		return &AuthError{Message: fmt.Sprintf("Copilot token exchange failed: %v", err)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return &NeedLoginError{Message: fmt.Sprintf("GitHub Copilot token unauthorized (HTTP %d); run `freehand login copilot`", resp.StatusCode)}
	}
	if resp.StatusCode >= 400 {
		return &AuthError{Message: fmt.Sprintf("Copilot token exchange failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))}
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	tok := jsonString(data["token"])
	if tok == "" {
		return &AuthError{Message: "Copilot token exchange response missing token"}
	}
	cred.AccessToken = tok
	cred.TokenType = "Bearer"
	exp := jsonFloat(data["expires_at"])
	if exp <= 0 {
		exp = float64(time.Now().Unix()) + 1500
	}
	cred.ExpiresAt = exp
	if endpoints, ok := data["endpoints"].(map[string]any); ok {
		if apiBase := jsonString(endpoints["api"]); apiBase != "" {
			if cred.Extra == nil {
				cred.Extra = map[string]any{}
			}
			cred.Extra["api_base"] = apiBase
		}
	}
	return nil
}

func (p *CopilotPlugin) fetchGitHubLogin(ctx context.Context, ghToken string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+ghToken)
	req.Header.Set("User-Agent", "freehand")
	resp, err := p.Client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var data map[string]any
	if json.NewDecoder(resp.Body).Decode(&data) == nil {
		return jsonString(data["login"])
	}
	return ""
}
