package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"freehand/internal/platform"
)

// DeclarativeManifest defines a JSON-configured OAuth2 plugin loaded from $FREEHAND_HOME/plugins/auth/*.json.
type DeclarativeManifest struct {
	Name            string            `json:"name"`
	Label           string            `json:"label"`
	Description     string            `json:"description,omitempty"`
	Flow            string            `json:"flow"` // "pkce" | "device_code" | "client_credentials"
	Providers       []string          `json:"providers,omitempty"`
	AuthorizeURL    string            `json:"authorize_url,omitempty"`
	DeviceAuthURL   string            `json:"device_authorization_url,omitempty"`
	TokenURL        string            `json:"token_url"`
	RevocationURL   string            `json:"revocation_url,omitempty"`
	ClientID        string            `json:"client_id"`
	ClientSecretEnv string            `json:"client_secret_env,omitempty"`
	Scopes          []string          `json:"scopes,omitempty"`
	Resource        string            `json:"resource,omitempty"`
	RedirectPort    int               `json:"redirect_port,omitempty"`
	CallbackPath    string            `json:"callback_path,omitempty"`
	ExtraAuthorize  map[string]string `json:"extra_authorize_params,omitempty"`
	ExtraToken      map[string]string `json:"extra_token_params,omitempty"`
	HeaderName      string            `json:"header_name,omitempty"`
	HeaderPrefix    string            `json:"header_prefix,omitempty"`
	StaticHeaders   map[string]string `json:"static_headers,omitempty"`
}

// DeclarativePlugin executes standard OAuth2 flows described by a DeclarativeManifest.
type DeclarativePlugin struct {
	manifest   DeclarativeManifest
	configPath string
	client     *http.Client
}

func NewDeclarativePlugin(m DeclarativeManifest, configPath string) *DeclarativePlugin {
	return &DeclarativePlugin{
		manifest:   m,
		configPath: configPath,
		client:     &http.Client{Timeout: 60 * time.Second},
	}
}

func loadDeclarativePlugins(dir string) []Plugin {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Plugin
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var m DeclarativeManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.TokenURL) == "" || strings.TrimSpace(m.ClientID) == "" {
			continue
		}
		if m.Flow == "" {
			m.Flow = "pkce"
		}
		if m.Label == "" {
			m.Label = m.Name
		}
		out = append(out, NewDeclarativePlugin(m, path))
	}
	return out
}

func (p *DeclarativePlugin) Info() PluginInfo {
	return PluginInfo{
		Name:        p.manifest.Name,
		Label:       p.manifest.Label,
		Source:      "declarative",
		Flow:        p.manifest.Flow,
		Providers:   p.manifest.Providers,
		Description: p.manifest.Description,
		ConfigPath:  p.configPath,
	}
}

func (p *DeclarativePlugin) HasLogin(store *Store) bool {
	if store == nil {
		return false
	}
	cred := store.ActivePluginCredential(p.manifest.Name)
	return cred != nil && (cred.AccessToken != "" || cred.RefreshToken != "")
}

func (p *DeclarativePlugin) StatusDetail(store *Store) string {
	if store == nil {
		return ""
	}
	cred := store.ActivePluginCredential(p.manifest.Name)
	if cred == nil {
		return ""
	}
	if cred.Email != "" {
		return cred.Email
	}
	if cred.Subject != "" {
		return cred.Subject
	}
	return "signed in"
}

func (p *DeclarativePlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	for k, v := range p.manifest.StaticHeaders {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	ApplyBearerOrHeader(req, cred, p.manifest.HeaderName, p.manifest.HeaderPrefix)
	return nil
}

func (p *DeclarativePlugin) clientSecret() string {
	if p.manifest.ClientSecretEnv == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(p.manifest.ClientSecretEnv))
}

func (p *DeclarativePlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	switch strings.ToLower(p.manifest.Flow) {
	case "pkce", "":
		return p.loginPKCE(ctx, store, opts)
	case "device_code":
		return p.loginDeviceCode(ctx, store, opts)
	case "client_credentials":
		return p.loginClientCredentials(ctx, store)
	default:
		return nil, false, &AuthError{Message: fmt.Sprintf("unsupported OAuth plugin flow %q", p.manifest.Flow)}
	}
}

func (p *DeclarativePlugin) loginPKCE(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	if p.manifest.AuthorizeURL == "" {
		return nil, false, &AuthError{Message: fmt.Sprintf("plugin %s missing authorize_url", p.manifest.Name)}
	}
	verifier := randomURLSafe(32)
	state := randomURLSafe(32)
	nonce := randomURLSafe(32)

	port := opts.Port
	if port == 0 && p.manifest.RedirectPort != 0 {
		port = p.manifest.RedirectPort
	}
	cb, err := startCallbackServer(state, port, p.manifest.CallbackPath)
	if err != nil {
		return nil, false, &AuthError{Message: fmt.Sprintf("could not start OAuth callback listener: %v", err)}
	}
	defer cb.Close()

	params := url.Values{
		"client_id":             {p.manifest.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {cb.callbackURL},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {pkceChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	if len(p.manifest.Scopes) > 0 {
		params.Set("scope", strings.Join(p.manifest.Scopes, " "))
	}
	if p.manifest.Resource != "" {
		params.Set("resource", p.manifest.Resource)
	}
	for k, v := range p.manifest.ExtraAuthorize {
		params.Set(k, v)
	}
	sep := "?"
	if strings.Contains(p.manifest.AuthorizeURL, "?") {
		sep = "&"
	}
	authURL := p.manifest.AuthorizeURL + sep + params.Encode()
	if opts.Notify != nil {
		opts.Notify(fmt.Sprintf("Continue with %s in your browser:\n%s", p.manifest.Label, authURL))
	}
	if !opts.NoBrowser {
		openFn := opts.OpenBrowser
		if openFn == nil {
			openFn = platform.OpenBrowser
		}
		_ = openFn(authURL)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	var res map[string]string
	select {
	case res = <-cb.resultCh:
	case <-time.After(timeout):
		return nil, false, &AuthError{Message: "timed out waiting for OAuth callback"}
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	if res["error"] != "" {
		return nil, false, &AuthError{Message: fmt.Sprintf("%s sign-in failed (%s)", p.manifest.Label, res["error"])}
	}

	fields := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     p.manifest.ClientID,
		"code":          res["code"],
		"code_verifier": verifier,
		"redirect_uri":  cb.callbackURL,
	}
	if sec := p.clientSecret(); sec != "" {
		fields["client_secret"] = sec
	}
	if p.manifest.Resource != "" {
		fields["resource"] = p.manifest.Resource
	}
	for k, v := range p.manifest.ExtraToken {
		fields[k] = v
	}

	tok, status, body, err := PostForm(ctx, p.client, p.manifest.TokenURL, fields, "freehand")
	if err != nil {
		return nil, false, &AuthError{Message: fmt.Sprintf("OAuth token exchange failed (HTTP %d, %s)", status, ParseOAuthErrorCode(body))}
	}
	cred := p.tokenMapToCred(tok)
	if cred.IDToken != "" {
		if claims, err := JWTClaims(cred.IDToken); err == nil {
			if sub := jsonString(claims["sub"]); sub != "" {
				cred.Subject = sub
			}
			if email := jsonString(claims["email"]); email != "" {
				cred.Email = email
			}
		}
	}
	if cred.Subject == "" {
		cred.Subject = p.manifest.ClientID
	}
	first := store != nil && store.ActivePluginCredential(p.manifest.Name) == nil
	if store != nil {
		if err := store.SavePluginCredential(p.manifest.Name, cred.Subject, cred); err != nil {
			return nil, false, err
		}
	}
	return cred, first, nil
}

func (p *DeclarativePlugin) loginDeviceCode(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	if p.manifest.DeviceAuthURL == "" {
		return nil, false, &AuthError{Message: fmt.Sprintf("plugin %s missing device_authorization_url", p.manifest.Name)}
	}
	extraToken := map[string]string{}
	for k, v := range p.manifest.ExtraToken {
		extraToken[k] = v
	}
	if sec := p.clientSecret(); sec != "" {
		extraToken["client_secret"] = sec
	}
	tok, err := RunDeviceCodeFlow(
		ctx,
		p.client,
		p.manifest.DeviceAuthURL,
		p.manifest.TokenURL,
		p.manifest.ClientID,
		p.manifest.Scopes,
		p.manifest.ExtraAuthorize,
		extraToken,
		opts,
		"freehand",
	)
	if err != nil {
		return nil, false, err
	}
	cred := p.tokenMapToCred(tok)
	if cred.Subject == "" {
		cred.Subject = p.manifest.ClientID
	}
	first := store != nil && store.ActivePluginCredential(p.manifest.Name) == nil
	if store != nil {
		if err := store.SavePluginCredential(p.manifest.Name, cred.Subject, cred); err != nil {
			return nil, false, err
		}
	}
	return cred, first, nil
}

func (p *DeclarativePlugin) loginClientCredentials(ctx context.Context, store *Store) (*Credential, bool, error) {
	sec := p.clientSecret()
	if sec == "" && p.manifest.ClientSecretEnv != "" {
		return nil, false, &NeedLoginError{Message: fmt.Sprintf("%s requires environment variable %s to be set", p.manifest.Label, p.manifest.ClientSecretEnv)}
	}
	fields := map[string]string{
		"grant_type": "client_credentials",
		"client_id":  p.manifest.ClientID,
	}
	if sec != "" {
		fields["client_secret"] = sec
	}
	if len(p.manifest.Scopes) > 0 {
		fields["scope"] = strings.Join(p.manifest.Scopes, " ")
	}
	if p.manifest.Resource != "" {
		fields["resource"] = p.manifest.Resource
	}
	for k, v := range p.manifest.ExtraToken {
		fields[k] = v
	}
	tok, status, body, err := PostForm(ctx, p.client, p.manifest.TokenURL, fields, "freehand")
	if err != nil {
		return nil, false, &AuthError{Message: fmt.Sprintf("client_credentials token request failed (HTTP %d, %s)", status, ParseOAuthErrorCode(body))}
	}
	cred := p.tokenMapToCred(tok)
	cred.Subject = p.manifest.ClientID
	first := store != nil && store.ActivePluginCredential(p.manifest.Name) == nil
	if store != nil {
		if err := store.SavePluginCredential(p.manifest.Name, cred.Subject, cred); err != nil {
			return nil, false, err
		}
	}
	return cred, first, nil
}

func (p *DeclarativePlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	if store == nil {
		return nil, &NeedLoginError{Message: fmt.Sprintf("not signed in with %s; run `freehand login %s`", p.manifest.Label, p.manifest.Name)}
	}
	cred := store.ActivePluginCredential(p.manifest.Name)
	if cred == nil {
		if strings.EqualFold(p.manifest.Flow, "client_credentials") {
			newCred, _, err := p.loginClientCredentials(ctx, store)
			return newCred, err
		}
		return nil, &NeedLoginError{Message: fmt.Sprintf("not signed in with %s; run `freehand login %s`", p.manifest.Label, p.manifest.Name)}
	}
	now := float64(time.Now().Unix())
	if !forceRefresh && cred.AccessToken != "" && (cred.ExpiresAt <= 0 || cred.ExpiresAt-RefreshMarginS > now) {
		return cred, nil
	}
	if strings.EqualFold(p.manifest.Flow, "client_credentials") {
		newCred, _, err := p.loginClientCredentials(ctx, store)
		return newCred, err
	}
	if cred.RefreshToken == "" {
		return nil, &NeedLoginError{Message: fmt.Sprintf("%s token expired and has no refresh token; run `freehand login %s`", p.manifest.Label, p.manifest.Name)}
	}

	var refreshed *Credential
	err := store.WithLock(func() error {
		locked := store.ActivePluginCredential(p.manifest.Name)
		if locked == nil || locked.RefreshToken == "" {
			return &NeedLoginError{Message: fmt.Sprintf("not signed in with %s; run `freehand login %s`", p.manifest.Label, p.manifest.Name)}
		}
		now = float64(time.Now().Unix())
		if !forceRefresh && locked.AccessToken != "" && locked.ExpiresAt-RefreshMarginS > now {
			refreshed = locked
			return nil
		}
		fields := map[string]string{
			"grant_type":    "refresh_token",
			"client_id":     p.manifest.ClientID,
			"refresh_token": locked.RefreshToken,
		}
		if sec := p.clientSecret(); sec != "" {
			fields["client_secret"] = sec
		}
		if p.manifest.Resource != "" {
			fields["resource"] = p.manifest.Resource
		}
		tok, status, body, err := PostForm(ctx, p.client, p.manifest.TokenURL, fields, "freehand")
		if err != nil {
			code := ParseOAuthErrorCode(body)
			if status >= 400 && TerminalRefreshErrors[code] {
				_ = store.ClearPluginCredential(p.manifest.Name)
				return &NeedLoginError{Message: fmt.Sprintf("%s sign-in is no longer valid (%s); run `freehand login %s`", p.manifest.Label, code, p.manifest.Name)}
			}
			return &AuthError{Message: fmt.Sprintf("%s token refresh failed (HTTP %d, %s)", p.manifest.Label, status, code)}
		}
		next := p.tokenMapToCred(tok)
		if next.RefreshToken == "" {
			next.RefreshToken = locked.RefreshToken
		}
		if next.Subject == "" {
			next.Subject = locked.Subject
		}
		if next.Email == "" {
			next.Email = locked.Email
		}
		data, err := store.Load()
		if err != nil {
			return err
		}
		if data.Plugins == nil {
			data.Plugins = map[string]*PluginAccountSection{}
		}
		sec := data.Plugins[p.manifest.Name]
		if sec == nil {
			sec = &PluginAccountSection{Accounts: map[string]*Credential{}}
			data.Plugins[p.manifest.Name] = sec
		}
		if sec.Accounts == nil {
			sec.Accounts = map[string]*Credential{}
		}
		next.SavedAt = time.Now().UTC().Format(time.RFC3339)
		sec.Accounts[next.Subject] = next
		sec.Active = next.Subject
		if err := store.Save(data); err != nil {
			return err
		}
		refreshed = next
		return nil
	})
	return refreshed, err
}

func (p *DeclarativePlugin) Logout(ctx context.Context, store *Store) (bool, error) {
	if store == nil {
		return true, nil
	}
	cred := store.ActivePluginCredential(p.manifest.Name)
	revoked := true
	if cred != nil && cred.RefreshToken != "" && p.manifest.RevocationURL != "" {
		fields := map[string]string{
			"token":           cred.RefreshToken,
			"token_type_hint": "refresh_token",
			"client_id":       p.manifest.ClientID,
		}
		if sec := p.clientSecret(); sec != "" {
			fields["client_secret"] = sec
		}
		_, _, _, err := PostForm(ctx, p.client, p.manifest.RevocationURL, fields, "freehand")
		revoked = err == nil
	}
	if err := store.ClearPluginCredential(p.manifest.Name); err != nil {
		return false, err
	}
	return revoked, nil
}

func (p *DeclarativePlugin) tokenMapToCred(tok map[string]any) *Credential {
	tt := jsonString(tok["token_type"])
	if tt == "" {
		tt = "Bearer"
	}
	var scopes []string
	if s := jsonString(tok["scope"]); s != "" {
		scopes = strings.Fields(s)
	}
	exp := 0.0
	if ei := jsonFloat(tok["expires_in"]); ei > 0 {
		exp = float64(time.Now().Unix()) + ei
	}
	return &Credential{
		AccessToken:  jsonString(tok["access_token"]),
		RefreshToken: jsonString(tok["refresh_token"]),
		IDToken:      jsonString(tok["id_token"]),
		TokenType:    tt,
		ExpiresAt:    exp,
		Scopes:       scopes,
		ClientID:     p.manifest.ClientID,
	}
}
