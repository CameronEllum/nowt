package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"freehand/internal/platform"
)

const (
	ChatGPTDynamicClientID = "dynamic_agent_client"
	ChatGPTResource        = "https://api.openai.com/v1"
	ChatGPTPlanScope       = "chatgpt.tokens.use.direct"
	ChatGPTScope           = "openid profile email offline_access resource.invoke " + ChatGPTPlanScope
	ChatGPTCallbackPath    = "/auth/callback"
	ChatGPTDefaultPort     = 1455
	ChatGPTAgentName       = "Freehand"
)

// ChatGPTAuthBase returns $FREEHAND_AUTH_BASE or https://auth.openai.com.
func ChatGPTAuthBase() string {
	return strings.TrimRight(envOrDefault("FREEHAND_AUTH_BASE", "https://auth.openai.com"), "/")
}

// ChatGPTPlugin implements OpenAI's documented "Sign in with ChatGPT" dynamic OAuth PKCE flow.
type ChatGPTPlugin struct {
	Client    *http.Client
	UserAgent string
}

func NewChatGPTPlugin() *ChatGPTPlugin {
	return &ChatGPTPlugin{
		Client:    &http.Client{Timeout: 60 * time.Second},
		UserAgent: "freehand",
	}
}

func (p *ChatGPTPlugin) Info() PluginInfo {
	return PluginInfo{
		Name:        "chatgpt",
		Label:       "ChatGPT (Plus / Pro)",
		Source:      "builtin",
		Flow:        "pkce",
		Providers:   []string{"openai-responses"},
		Description: "Sign in with ChatGPT (OpenAI dynamic_agent_client OAuth PKCE)",
	}
}

func (p *ChatGPTPlugin) HasLogin(store *Store) bool {
	return store.HasChatGPTLogin()
}

func (p *ChatGPTPlugin) StatusDetail(store *Store) string {
	acct := store.ActiveChatGPT()
	if acct == nil {
		return ""
	}
	if email, _ := acct["email"].(string); email != "" {
		return email
	}
	if sub, _ := acct["subject"].(string); sub != "" {
		return sub
	}
	return "signed in"
}

func (p *ChatGPTPlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	ApplyBearerOrHeader(req, cred, "Authorization", "Bearer ")
	return nil
}

func (p *ChatGPTPlugin) CheckIDToken(idToken, clientID, nonce string) (map[string]any, error) {
	claims, err := JWTClaims(idToken)
	if err != nil {
		return nil, err
	}
	if jsonString(claims["iss"]) != ChatGPTAuthBase() {
		return nil, &AuthError{Message: "ID token issuer does not match"}
	}
	if !audienceContains(claims["aud"], clientID) {
		return nil, &AuthError{Message: "ID token audience does not match the issued client ID"}
	}
	if jsonFloat(claims["exp"]) < float64(time.Now().Unix())-60 {
		return nil, &AuthError{Message: "ID token has expired"}
	}
	if jsonString(claims["nonce"]) != nonce {
		return nil, &AuthError{Message: "ID token nonce does not match this sign-in"}
	}
	if jsonString(claims["sub"]) == "" {
		return nil, &AuthError{Message: "ID token has no subject"}
	}
	return claims, nil
}

func (p *ChatGPTPlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	acct := store.ActiveChatGPT()
	if acct == nil || jsonString(acct["refresh_token"]) == "" {
		return nil, &NeedLoginError{Message: "not signed in with ChatGPT; run `freehand login`"}
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if !forceRefresh && jsonFloat(acct["expires_at"])-RefreshMarginS > now {
		return chatgptMapToCred(acct), nil
	}
	seen := jsonString(acct["access_token"])

	var result *Credential
	err := store.WithLock(func() error {
		data, err := store.Load()
		if err != nil {
			return err
		}
		var lockedAcct map[string]any
		if data.Active != nil && *data.Active != "" {
			lockedAcct = data.Accounts[*data.Active]
		}
		if lockedAcct == nil || jsonString(lockedAcct["refresh_token"]) == "" {
			return &NeedLoginError{Message: "not signed in with ChatGPT; run `freehand login`"}
		}
		now = float64(time.Now().UnixNano()) / 1e9
		fresh := jsonFloat(lockedAcct["expires_at"])-RefreshMarginS > now
		if fresh && (!forceRefresh || jsonString(lockedAcct["access_token"]) != seen) {
			result = chatgptMapToCred(lockedAcct)
			return nil
		}
		tok, status, body, reqErr := PostForm(ctx, p.Client, ChatGPTAuthBase()+"/api/accounts/oauth/token", map[string]string{
			"grant_type":    "refresh_token",
			"client_id":     jsonString(lockedAcct["client_id"]),
			"refresh_token": jsonString(lockedAcct["refresh_token"]),
			"resource":      ChatGPTResource,
		}, p.UserAgent)
		if reqErr != nil {
			code := ParseOAuthErrorCode(body)
			if status >= 400 && TerminalRefreshErrors[code] {
				clearChatGPTTokens(lockedAcct)
				_ = store.Save(data)
				return &NeedLoginError{Message: fmt.Sprintf("the ChatGPT sign-in is no longer valid (%s); run `freehand login`", code)}
			}
			if status >= 400 {
				if code == "" {
					code = "no error code"
				}
				return &AuthError{Message: fmt.Sprintf("token refresh failed (HTTP %d, %s)", status, code)}
			}
			return &AuthError{Message: fmt.Sprintf("token refresh failed (%v)", reqErr)}
		}
		if err := applyChatGPTTokenResponse(lockedAcct, tok); err != nil {
			return err
		}
		if err := store.Save(data); err != nil {
			return err
		}
		result = chatgptMapToCred(lockedAcct)
		return nil
	})
	return result, err
}

func (p *ChatGPTPlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	hostID, err := store.HostID()
	if err != nil {
		return nil, false, err
	}
	var existing map[string]any
	if !opts.NewAccount {
		existing = store.ActiveChatGPT()
	}
	reauth := existing != nil && jsonString(existing["client_id"]) != ""
	clientID := ChatGPTDynamicClientID
	if reauth {
		clientID = jsonString(existing["client_id"])
	}
	verifier := randomURLSafe(32)
	state := randomURLSafe(32)
	nonce := randomURLSafe(32)

	port := opts.Port
	if port == 0 && opts.Port == 0 {
		// Distinguish explicit ephemeral port in tests only via ExtraArgs["ephemeral_port"]; default 1455.
		if opts.ExtraArgs != nil && opts.ExtraArgs["port_zero"] == "1" {
			port = 0
		} else {
			port = ChatGPTDefaultPort
		}
	}
	cb, err := startCallbackServer(state, port, ChatGPTCallbackPath)
	if err != nil {
		return nil, false, &AuthError{Message: fmt.Sprintf("could not listen on callback port: %v", err)}
	}
	defer cb.Close()

	params := url.Values{
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {cb.callbackURL},
		"scope":                 {ChatGPTScope},
		"resource":              {ChatGPTResource},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {pkceChallenge(verifier)},
		"code_challenge_method": {"S256"},
		"ext_agent_host_id":     {hostID},
	}
	if reauth {
		if email := jsonString(existing["email"]); email != "" {
			params.Set("login_hint", email)
		}
	} else {
		params.Set("agent_name_hint", ChatGPTAgentName)
	}
	authURL := fmt.Sprintf("%s/api/accounts/authorize?%s", ChatGPTAuthBase(), params.Encode())
	if opts.Notify != nil {
		opts.Notify(fmt.Sprintf("Continue with ChatGPT in your browser. If it does not open, visit:\n%s", authURL))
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
	var cbResult map[string]string
	select {
	case cbResult = <-cb.resultCh:
	case <-time.After(timeout):
		return nil, false, &AuthError{Message: "timed out waiting for the browser sign-in"}
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}

	if cbResult["error"] != "" {
		return nil, false, &AuthError{Message: fmt.Sprintf("ChatGPT sign-in was not completed (%s)", cbResult["error"])}
	}
	issued := cbResult["client_id"]
	if reauth {
		if issued != "" && issued != clientID {
			return nil, false, &AuthError{Message: "the callback returned a different client ID than this registration; not saved"}
		}
		issued = clientID
	} else if issued == "" || issued == ChatGPTDynamicClientID {
		return nil, false, &AuthError{Message: "registration incomplete: the callback did not contain an issued client ID"}
	}

	tok, status, body, err := PostForm(ctx, p.Client, ChatGPTAuthBase()+"/api/accounts/oauth/token", map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     issued,
		"code":          cbResult["code"],
		"code_verifier": verifier,
		"redirect_uri":  cb.callbackURL,
		"resource":      ChatGPTResource,
	}, p.UserAgent)
	if err != nil {
		code := ParseOAuthErrorCode(body)
		if code == "" {
			code = "no error code"
		}
		return nil, false, &AuthError{Message: fmt.Sprintf("code exchange failed (HTTP %d, %s); run `freehand login` again", status, code)}
	}
	idToken := jsonString(tok["id_token"])
	if idToken == "" {
		return nil, false, &AuthError{Message: "token response did not contain an ID token"}
	}
	claims, err := p.CheckIDToken(idToken, issued, nonce)
	if err != nil {
		return nil, false, err
	}
	sub := jsonString(claims["sub"])
	if reauth && jsonString(existing["subject"]) != "" && sub != jsonString(existing["subject"]) {
		return nil, false, &AuthError{Message: "signed in as a different account; use `freehand login --new-account` to add it"}
	}

	var firstSignIn bool
	var outCred *Credential
	err = store.WithLock(func() error {
		data, err := store.Load()
		if err != nil {
			return err
		}
		acct := data.Accounts[sub]
		if acct == nil {
			acct = map[string]any{}
		}
		firstSignIn = jsonString(acct["client_id"]) == ""
		acct["subject"] = sub
		if email := jsonString(claims["email"]); email != "" {
			acct["email"] = email
		} else {
			acct["email"] = nil
		}
		acct["issuer"] = jsonString(claims["iss"])
		acct["client_id"] = issued
		acct["ext_agent_host_id"] = hostID
		if err := applyChatGPTTokenResponse(acct, tok); err != nil {
			return err
		}
		data.Accounts[sub] = acct
		data.Active = &sub
		if err := store.Save(data); err != nil {
			return err
		}
		outCred = chatgptMapToCred(acct)
		return nil
	})
	return outCred, firstSignIn, err
}

func (p *ChatGPTPlugin) Logout(ctx context.Context, store *Store) (bool, error) {
	data, err := store.Load()
	if err != nil {
		return false, err
	}
	if data.Active == nil || *data.Active == "" {
		return true, nil
	}
	acct := data.Accounts[*data.Active]
	if acct == nil || jsonString(acct["refresh_token"]) == "" {
		return true, nil
	}
	rt := jsonString(acct["refresh_token"])
	cid := jsonString(acct["client_id"])
	revoked := false
	for attempt := 0; attempt < 3; attempt++ {
		cfg, status, err := GetJSON(ctx, p.Client, ChatGPTAuthBase()+"/.well-known/openid-configuration", "", p.UserAgent)
		if err == nil {
			if revURL := jsonString(cfg["revocation_endpoint"]); revURL != "" {
				_, rStatus, _, rErr := PostForm(ctx, p.Client, revURL, map[string]string{
					"token":           rt,
					"token_type_hint": "refresh_token",
					"client_id":       cid,
				}, p.UserAgent)
				if rErr == nil {
					revoked = true
					break
				}
				if rStatus >= 400 && rStatus < 500 {
					break
				}
			}
		} else if status >= 400 && status < 500 {
			break
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	err = store.WithLock(func() error {
		d2, err := store.Load()
		if err != nil {
			return err
		}
		if d2.Active != nil && d2.Accounts[*d2.Active] != nil {
			clearChatGPTTokens(d2.Accounts[*d2.Active])
		}
		return store.Save(d2)
	})
	return revoked, err
}

func applyChatGPTTokenResponse(acct map[string]any, tok map[string]any) error {
	for _, f := range []string{"access_token", "refresh_token", "expires_in"} {
		if f == "expires_in" {
			if jsonFloat(tok[f]) <= 0 {
				return &AuthError{Message: fmt.Sprintf("token response is missing %s", f)}
			}
		} else if jsonString(tok[f]) == "" {
			return &AuthError{Message: fmt.Sprintf("token response is missing %s", f)}
		}
	}
	var scopes []string
	if s := jsonString(tok["scope"]); s != "" {
		scopes = strings.Fields(s)
	} else if existing, ok := acct["scopes"].([]any); ok {
		for _, item := range existing {
			if str, ok := item.(string); ok {
				scopes = append(scopes, str)
			}
		}
	}
	planUsage := false
	for _, sc := range scopes {
		if sc == ChatGPTPlanScope {
			planUsage = true
			break
		}
	}
	tt := jsonString(tok["token_type"])
	if tt == "" {
		tt = "Bearer"
	}
	acct["access_token"] = jsonString(tok["access_token"])
	acct["refresh_token"] = jsonString(tok["refresh_token"])
	acct["token_type"] = tt
	acct["expires_at"] = float64(time.Now().UnixNano())/1e9 + jsonFloat(tok["expires_in"])
	acct["scopes"] = scopes
	acct["plan_usage"] = planUsage
	acct["saved_at"] = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	if idTok := jsonString(tok["id_token"]); idTok != "" {
		acct["id_token"] = idTok
	}
	return nil
}

func clearChatGPTTokens(acct map[string]any) {
	for _, k := range []string{"access_token", "refresh_token", "id_token", "expires_at"} {
		delete(acct, k)
	}
}

func chatgptMapToCred(acct map[string]any) *Credential {
	var scopes []string
	switch v := acct["scopes"].(type) {
	case []string:
		scopes = append(scopes, v...)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				scopes = append(scopes, s)
			}
		}
	}
	return &Credential{
		AccessToken:  jsonString(acct["access_token"]),
		RefreshToken: jsonString(acct["refresh_token"]),
		IDToken:      jsonString(acct["id_token"]),
		TokenType:    jsonString(acct["token_type"]),
		ExpiresAt:    jsonFloat(acct["expires_at"]),
		Scopes:       scopes,
		Subject:      jsonString(acct["subject"]),
		Email:        jsonString(acct["email"]),
		ClientID:     jsonString(acct["client_id"]),
		Extra: map[string]any{
			"plan_usage": acct["plan_usage"],
		},
	}
}

// ListOpenAIModels fetches /models using token (supporting ChatGPT plan {"models":...} and API {"data":...}).
func ListOpenAIModels(ctx context.Context, client *http.Client, token, apiBase string) ([]map[string]string, error) {
	if apiBase == "" {
		apiBase = ChatGPTResource
	}
	data, _, err := GetJSON(ctx, client, strings.TrimRight(apiBase, "/")+"/models", token, "freehand")
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	if models, ok := data["models"].([]any); ok {
		for _, item := range models {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			vis := jsonString(m["visibility"])
			if vis != "" && vis != "list" {
				continue
			}
			slug := jsonString(m["slug"])
			if slug == "" {
				continue
			}
			name := jsonString(m["display_name"])
			if name == "" {
				name = slug
			}
			out = append(out, map[string]string{"slug": slug, "name": name})
		}
		return out, nil
	}
	if list, ok := data["data"].([]any); ok {
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			id := jsonString(m["id"])
			if id == "" {
				continue
			}
			out = append(out, map[string]string{"slug": id, "name": id})
		}
	}
	return out, nil
}

// Unused os import guard not needed; remove if unused.
var _ = os.Getenv
