package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var TerminalRefreshErrors = map[string]bool{
	"invalid_grant":             true,
	"invalid_refresh_token":     true,
	"token_expired":             true,
	"refresh_token_expired":     true,
	"refresh_token_invalidated": true,
	"refresh_token_reused":      true,
}

func b64url(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

func randomURLSafe(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return b64url(b)
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64url(sum[:])
}

// JWTClaims decodes the payload of an unsigned/TLS-trusted JWT without verifying its signature.
func JWTClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil, &AuthError{Message: "malformed ID token (missing payload)"}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Fall back to padded base64url if present.
		raw, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return nil, &AuthError{Message: fmt.Sprintf("malformed ID token (%v)", err)}
		}
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("malformed ID token (%v)", err)}
	}
	return claims, nil
}

// ParseOAuthErrorCode extracts standard error code/type fields from an HTTP error JSON body.
func ParseOAuthErrorCode(body string) string {
	var data map[string]any
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		return ""
	}
	switch v := data["error"].(type) {
	case map[string]any:
		if code, _ := v["code"].(string); code != "" {
			return code
		}
		if typ, _ := v["type"].(string); typ != "" {
			return typ
		}
	case string:
		if v != "" {
			return v
		}
	}
	if code, _ := data["code"].(string); code != "" {
		return code
	}
	return ""
}

// PostForm submits application/x-www-form-urlencoded fields and decodes a JSON response.
func PostForm(ctx context.Context, client *http.Client, endpoint string, fields map[string]string, userAgent string) (map[string]any, int, string, error) {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	form := url.Values{}
	for k, v := range fields {
		form.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, "", err
	}
	bodyStr := string(raw)
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, bodyStr, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if strings.TrimSpace(bodyStr) == "" {
		return map[string]any{}, resp.StatusCode, bodyStr, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, resp.StatusCode, bodyStr, err
	}
	return out, resp.StatusCode, bodyStr, nil
}

// GetJSON performs an authenticated GET request and decodes JSON.
func GetJSON(ctx context.Context, client *http.Client, endpoint, bearerToken, userAgent string) (map[string]any, int, error) {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, resp.StatusCode, err
	}
	return out, resp.StatusCode, nil
}

type callbackServer struct {
	srv         *http.Server
	ln          net.Listener
	port        int
	callbackURL string
	state       string
	once        sync.Once
	resultCh    chan map[string]string
}

func startCallbackServer(state string, port int, callbackPath string) (*callbackServer, error) {
	if callbackPath == "" {
		callbackPath = "/auth/callback"
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil && port != 0 {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return nil, err
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	cs := &callbackServer{
		ln:          ln,
		port:        actualPort,
		callbackURL: fmt.Sprintf("http://127.0.0.1:%d%s", actualPort, callbackPath),
		state:       state,
		resultCh:    make(chan map[string]string, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != cs.state {
			writeHTML(w, http.StatusBadRequest, "This sign-in link does not match the pending Freehand sign-in.")
			return
		}
		res := map[string]string{}
		for k, vals := range q {
			if len(vals) > 0 {
				res[k] = vals[0]
			}
		}
		if res["error"] != "" {
			writeHTML(w, http.StatusBadRequest, "Sign-in was not completed. You can close this window.")
		} else if res["code"] == "" {
			writeHTML(w, http.StatusBadRequest, "The callback did not contain an authorization code.")
			res["error"] = "missing_code"
		} else {
			writeHTML(w, http.StatusOK, "Signed in. You can close this window and return to the terminal.")
		}
		cs.once.Do(func() {
			cs.resultCh <- res
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, http.StatusNotFound, "Not found.")
	})

	cs.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = cs.srv.Serve(ln)
	}()
	return cs, nil
}

func (c *callbackServer) Close() {
	if c == nil || c.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = c.srv.Shutdown(ctx)
}

func writeHTML(w http.ResponseWriter, status int, msg string) {
	body := fmt.Sprintf("<!doctype html><meta charset=utf-8><title>Freehand</title><body style='font-family:system-ui;padding:3em'><p>%s</p></body>", msg)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func jsonFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		var f float64
		_, _ = fmt.Sscanf(x, "%f", &f)
		return f
	default:
		return 0
	}
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

func audienceContains(aud any, clientID string) bool {
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}

// RunDeviceCodeFlow executes RFC 8628 device authorization polling.
func RunDeviceCodeFlow(
	ctx context.Context,
	client *http.Client,
	deviceURL, tokenURL, clientID string,
	scopes []string,
	extraDeviceParams, extraTokenParams map[string]string,
	opts LoginOptions,
	userAgent string,
) (map[string]any, error) {
	fields := map[string]string{"client_id": clientID}
	if len(scopes) > 0 {
		fields["scope"] = strings.Join(scopes, " ")
	}
	for k, v := range extraDeviceParams {
		fields[k] = v
	}
	devResp, status, body, err := PostForm(ctx, client, deviceURL, fields, userAgent)
	if err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("device authorization failed (HTTP %d, %s)", status, ParseOAuthErrorCode(body))}
	}
	deviceCode := jsonString(devResp["device_code"])
	userCode := jsonString(devResp["user_code"])
	verifyURI := jsonString(devResp["verification_uri_complete"])
	if verifyURI == "" {
		verifyURI = jsonString(devResp["verification_uri"])
	}
	if deviceCode == "" || verifyURI == "" {
		return nil, &AuthError{Message: "device authorization response missing device_code or verification_uri"}
	}
	if opts.OnDeviceCode != nil {
		opts.OnDeviceCode(verifyURI, userCode)
	}
	if opts.Notify != nil {
		if userCode != "" {
			opts.Notify(fmt.Sprintf("Open %s and enter code: %s", verifyURI, userCode))
		} else {
			opts.Notify(fmt.Sprintf("Continue sign-in in your browser:\n%s", verifyURI))
		}
	}
	if !opts.NoBrowser && opts.OpenBrowser != nil {
		_ = opts.OpenBrowser(verifyURI)
	}

	interval := time.Duration(jsonFloat(devResp["interval"])) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	expiresIn := time.Duration(jsonFloat(devResp["expires_in"])) * time.Second
	if expiresIn <= 0 {
		expiresIn = 10 * time.Minute
	}
	deadline := time.Now().Add(expiresIn)

	for {
		if time.Now().After(deadline) {
			return nil, &AuthError{Message: "device sign-in timed out"}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}

		tFields := map[string]string{
			"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
			"device_code": deviceCode,
			"client_id":   clientID,
		}
		for k, v := range extraTokenParams {
			tFields[k] = v
		}
		tok, _, tBody, tErr := PostForm(ctx, client, tokenURL, tFields, userAgent)
		if tErr == nil {
			if errCode, _ := tok["error"].(string); errCode == "" {
				return tok, nil
			} else {
				rawTok, _ := json.Marshal(tok)
				tBody = string(rawTok)
				switch errCode {
				case "authorization_pending":
					continue
				case "slow_down":
					interval += 5 * time.Second
					continue
				default:
					return nil, &AuthError{Message: fmt.Sprintf("device sign-in failed (%s)", errCode)}
				}
			}
		}
		code := ParseOAuthErrorCode(tBody)
		switch code {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "expired_token":
			return nil, &AuthError{Message: "device code expired; try signing in again"}
		case "access_denied":
			return nil, &AuthError{Message: "sign-in was denied"}
		default:
			if errors.Is(tErr, context.Canceled) {
				return nil, tErr
			}
			return nil, &AuthError{Message: fmt.Sprintf("device token exchange failed (%s)", code)}
		}
	}
}
