package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"nowt/internal/platform"
)

const (
	CodexDefaultClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	CodexScope           = "openid profile email offline_access"
	CodexCallbackPath    = "/auth/callback"
	CodexDefaultPort     = 1455
	CodexOriginator      = "codex_cli_rs"
	CodexJWTAuthClaim    = "https://api.openai.com/auth"
)

// CodexClientID returns $NOWT_CODEX_CLIENT_ID or CodexDefaultClientID.
func CodexClientID() string {
	return envOrDefault("NOWT_CODEX_CLIENT_ID", CodexDefaultClientID)
}

// CodexPlugin implements pi/Codex-style OpenAI OAuth PKCE with localhost callback and manual URL paste fallback.
type CodexPlugin struct {
	Client    *http.Client
	UserAgent string
}

func NewCodexPlugin() *CodexPlugin {
	return &CodexPlugin{
		Client:    &http.Client{Timeout: 60 * time.Second},
		UserAgent: CodexOriginator,
	}
}

func (p *CodexPlugin) Info() PluginInfo {
	return PluginInfo{
		Name:        "codex",
		Label:       "OpenAI Codex (ChatGPT Plus / Pro / Enterprise)",
		Source:      "builtin",
		Flow:        "pkce",
		Providers:   []string{"openai-codex"},
		Description: "Sign in with ChatGPT/Codex subscription (pi-style OAuth PKCE; supports remote EC2 URL paste)",
	}
}

func (p *CodexPlugin) HasLogin(store *Store) bool {
	if store == nil {
		return false
	}
	cred := store.ActivePluginCredential("codex")
	return cred != nil && (cred.AccessToken != "" || cred.RefreshToken != "")
}

func (p *CodexPlugin) StatusDetail(store *Store) string {
	if store == nil {
		return ""
	}
	cred := store.ActivePluginCredential("codex")
	if cred == nil {
		return ""
	}
	if cred.Email != "" {
		return cred.Email
	}
	if cred.Subject != "" {
		return cred.Subject
	}
	if acctID, _ := cred.Extra["account_id"].(string); acctID != "" {
		return acctID
	}
	return "signed in"
}

func (p *CodexPlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	ApplyBearerOrHeader(req, cred, "Authorization", "Bearer ")
	if cred != nil && cred.Extra != nil {
		if acctID, _ := cred.Extra["account_id"].(string); strings.TrimSpace(acctID) != "" {
			req.Header.Set("chatgpt-account-id", acctID)
		}
	}
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	req.Header.Set("originator", CodexOriginator)
	req.Header.Set("Accept", "text/event-stream")
	return nil
}

func extractCodexAccountID(accessToken, idToken string) (accountID, email, sub string) {
	inspect := func(tok string) {
		if strings.TrimSpace(tok) == "" {
			return
		}
		claims, err := JWTClaims(tok)
		if err != nil {
			return
		}
		if accountID == "" {
			if authObj, ok := claims[CodexJWTAuthClaim].(map[string]any); ok {
				if id, _ := authObj["chatgpt_account_id"].(string); strings.TrimSpace(id) != "" {
					accountID = strings.TrimSpace(id)
				}
			}
		}
		if email == "" {
			if e := jsonString(claims["email"]); e != "" {
				email = e
			}
		}
		if sub == "" {
			if s := jsonString(claims["sub"]); s != "" {
				sub = s
			}
		}
	}
	inspect(accessToken)
	inspect(idToken)
	return accountID, email, sub
}

func parseManualCallbackInput(raw, expectedState string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", &AuthError{Message: "empty callback input"}
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.Contains(s, "code=") {
		rawURL := s
		if !strings.Contains(rawURL, "://") {
			rawURL = "http://localhost/?" + strings.TrimPrefix(rawURL, "?")
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			return "", &AuthError{Message: fmt.Sprintf("invalid callback URL: %v", err)}
		}
		q := u.Query()
		if errCode := q.Get("error"); errCode != "" {
			desc := q.Get("error_description")
			if desc != "" {
				return "", &AuthError{Message: fmt.Sprintf("Codex sign-in was not completed (%s: %s)", errCode, desc)}
			}
			return "", &AuthError{Message: fmt.Sprintf("Codex sign-in was not completed (%s)", errCode)}
		}
		if st := q.Get("state"); st != "" && expectedState != "" && st != expectedState {
			return "", &AuthError{Message: "state mismatch in pasted callback URL"}
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			return "", &AuthError{Message: "pasted callback URL does not contain an authorization code"}
		}
		return code, nil
	}
	if codePart, statePart, ok := strings.Cut(s, "#"); ok {
		if expectedState != "" && statePart != expectedState {
			return "", &AuthError{Message: "state mismatch in pasted authorization code"}
		}
		s = strings.TrimSpace(codePart)
	}
	if s == "" {
		return "", &AuthError{Message: "empty authorization code"}
	}
	return s, nil
}

func (p *CodexPlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	if store == nil {
		store = NewStore("")
	}
	verifier := randomURLSafe(32)
	state := randomURLSafe(24)

	port := opts.Port
	if port == 0 {
		if opts.ExtraArgs != nil && opts.ExtraArgs["port_zero"] == "1" {
			port = 0
		} else {
			port = CodexDefaultPort
		}
	}

	var cb *callbackServer
	var cbErr error
	if opts.ReadLine == nil || !opts.NoBrowser || (opts.ExtraArgs != nil && opts.ExtraArgs["port_zero"] == "1") {
		cb, cbErr = startCallbackServer(state, port, CodexCallbackPath)
		if cb != nil {
			defer cb.Close()
		}
	}
	if cbErr != nil && opts.ReadLine == nil {
		return nil, false, &AuthError{Message: fmt.Sprintf("could not listen on callback port %d: %v", port, cbErr)}
	}

	redirectPort := port
	if redirectPort == 0 && cb != nil {
		redirectPort = cb.port
	}
	if redirectPort == 0 {
		redirectPort = CodexDefaultPort
	}
	redirectURI := fmt.Sprintf("http://localhost:%d%s", redirectPort, CodexCallbackPath)

	params := url.Values{
		"response_type":              {"code"},
		"client_id":                  {CodexClientID()},
		"redirect_uri":               {redirectURI},
		"scope":                      {CodexScope},
		"code_challenge":             {pkceChallenge(verifier)},
		"code_challenge_method":      {"S256"},
		"state":                      {state},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
		"originator":                 {CodexOriginator},
	}
	authURL := fmt.Sprintf("%s/oauth/authorize?%s", ChatGPTAuthBase(), params.Encode())
	if opts.Notify != nil {
		msg := fmt.Sprintf("Continue with OpenAI Codex in your browser. If it does not open, visit:\n%s", authURL)
		if opts.ReadLine != nil {
			msg += "\nIf running on a remote machine (e.g. EC2), authenticate locally and paste the final localhost redirect URL or code below."
		}
		opts.Notify(msg)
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

	type pasteOutcome struct {
		code string
		err  error
	}
	pasteCh := make(chan pasteOutcome, 1)
	if opts.ReadLine != nil {
		go func() {
			line, err := opts.ReadLine("Paste redirect URL or authorization code: ")
			if err != nil {
				pasteCh <- pasteOutcome{err: err}
				return
			}
			code, pErr := parseManualCallbackInput(line, state)
			pasteCh <- pasteOutcome{code: code, err: pErr}
		}()
	}

	var cbCh <-chan map[string]string
	if cb != nil {
		cbCh = cb.resultCh
	}

	var code string
	timer := time.NewTimer(timeout)
	defer timer.Stop()

waitLoop:
	for code == "" {
		select {
		case cbResult := <-cbCh:
			if cbResult["error"] != "" {
				return nil, false, &AuthError{Message: fmt.Sprintf("Codex sign-in was not completed (%s)", cbResult["error"])}
			}
			code = strings.TrimSpace(cbResult["code"])
			if code == "" {
				return nil, false, &AuthError{Message: "Codex callback did not contain an authorization code"}
			}
			break waitLoop
		case pOut := <-pasteCh:
			pasteCh = nil
			if pOut.err == nil && pOut.code != "" {
				code = pOut.code
				break waitLoop
			}
			if cbCh == nil {
				if pOut.err != nil {
					return nil, false, pOut.err
				}
				return nil, false, &AuthError{Message: "Codex callback did not contain an authorization code"}
			}
		case <-timer.C:
			return nil, false, &AuthError{Message: "timed out waiting for Codex sign-in"}
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}

	tok, status, body, err := PostForm(ctx, p.Client, ChatGPTAuthBase()+"/oauth/token", map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     CodexClientID(),
		"code":          code,
		"code_verifier": verifier,
		"redirect_uri":  redirectURI,
	}, p.UserAgent)
	if err != nil {
		errCode := ParseOAuthErrorCode(body)
		if errCode == "" {
			errCode = fmt.Sprintf("HTTP %d", status)
		}
		return nil, false, &AuthError{Message: fmt.Sprintf("Codex sign-in failed while exchanging the code (%s)", errCode)}
	}

	accessToken := jsonString(tok["access_token"])
	if accessToken == "" {
		return nil, false, &AuthError{Message: "Codex token response did not include an access token"}
	}
	idToken := jsonString(tok["id_token"])
	refreshToken := jsonString(tok["refresh_token"])
	expIn := jsonFloat(tok["expires_in"])
	var expiresAt float64
	if expIn > 0 {
		expiresAt = float64(time.Now().Unix()) + expIn
	}
	acctID, email, sub := extractCodexAccountID(accessToken, idToken)
	subject := sub
	if subject == "" {
		subject = email
	}
	if subject == "" {
		subject = acctID
	}
	if subject == "" {
		subject = "default"
	}

	cred := &Credential{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		IDToken:      idToken,
		TokenType:    jsonString(tok["token_type"]),
		ExpiresAt:    expiresAt,
		Subject:      subject,
		Email:        email,
		ClientID:     CodexClientID(),
		Extra:        map[string]any{},
	}
	if acctID != "" {
		cred.Extra["account_id"] = acctID
	}
	if err := store.SavePluginCredential("codex", subject, cred); err != nil {
		return nil, false, err
	}
	return cred, true, nil
}

func (p *CodexPlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	if store == nil {
		store = NewStore("")
	}
	cred := store.ActivePluginCredential("codex")
	if cred == nil {
		return nil, &NeedLoginError{Message: "not signed in with Codex; run `nowt login codex`"}
	}
	now := float64(time.Now().Unix())
	if !forceRefresh && cred.AccessToken != "" && (cred.ExpiresAt == 0 || cred.ExpiresAt > now+60) {
		return cred, nil
	}
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return nil, &NeedLoginError{Message: "Codex session expired and cannot refresh; run `nowt login codex`"}
	}

	tok, _, body, err := PostForm(ctx, p.Client, ChatGPTAuthBase()+"/oauth/token", map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": cred.RefreshToken,
		"client_id":     CodexClientID(),
	}, p.UserAgent)
	if err != nil {
		code := ParseOAuthErrorCode(body)
		if TerminalRefreshErrors[code] {
			_ = store.ClearPluginCredential("codex")
			return nil, &NeedLoginError{Message: fmt.Sprintf("Codex sign-in is no longer valid (%s); run `nowt login codex`", code)}
		}
		if code == "" {
			code = err.Error()
		}
		return nil, &AuthError{Message: fmt.Sprintf("could not refresh Codex token (%s)", code)}
	}

	accessToken := jsonString(tok["access_token"])
	if accessToken == "" {
		return nil, &AuthError{Message: "Codex token refresh did not return an access token"}
	}
	updated := *cred
	updated.AccessToken = accessToken
	if rt := jsonString(tok["refresh_token"]); rt != "" {
		updated.RefreshToken = rt
	}
	if idt := jsonString(tok["id_token"]); idt != "" {
		updated.IDToken = idt
	}
	if tt := jsonString(tok["token_type"]); tt != "" {
		updated.TokenType = tt
	}
	if expIn := jsonFloat(tok["expires_in"]); expIn > 0 {
		updated.ExpiresAt = float64(time.Now().Unix()) + expIn
	}
	acctID, email, sub := extractCodexAccountID(updated.AccessToken, updated.IDToken)
	if updated.Extra == nil {
		updated.Extra = map[string]any{}
	}
	if acctID != "" {
		updated.Extra["account_id"] = acctID
	}
	if email != "" {
		updated.Email = email
	}
	subject := updated.Subject
	if subject == "" {
		subject = sub
	}
	if err := store.SavePluginCredential("codex", subject, &updated); err != nil {
		return nil, err
	}
	return &updated, nil
}

func (p *CodexPlugin) Logout(ctx context.Context, store *Store) (bool, error) {
	if store == nil {
		store = NewStore("")
	}
	if !p.HasLogin(store) {
		return false, nil
	}
	if err := store.ClearPluginCredential("codex"); err != nil {
		return false, err
	}
	return true, nil
}
