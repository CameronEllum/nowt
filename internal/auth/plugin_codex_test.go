package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	payBytes, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString(hdrBytes) + "." +
		base64.RawURLEncoding.EncodeToString(payBytes) + ".sig"
}

func TestCodexPluginLoginRefreshApplyAuthAndLogout(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())

	jwt1 := makeTestJWT(t, map[string]any{
		"sub":   "user-123",
		"email": "dev@example.com",
		CodexJWTAuthClaim: map[string]any{
			"chatgpt_account_id": "acct_ent_999",
		},
	})
	jwt2 := makeTestJWT(t, map[string]any{
		"sub":   "user-123",
		"email": "dev@example.com",
		CodexJWTAuthClaim: map[string]any{
			"chatgpt_account_id": "acct_ent_999",
		},
	})

	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("client_id") != CodexClientID() || r.Form.Get("code") != "code-abc" {
				http.Error(w, "bad auth code request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  jwt1,
				"refresh_token": "rt-1",
				"id_token":      jwt1,
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		case "refresh_token":
			refreshCalls.Add(1)
			if r.Form.Get("refresh_token") != "rt-1" {
				http.Error(w, "bad refresh token", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  jwt2,
				"refresh_token": "rt-2",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		default:
			http.Error(w, "unsupported grant_type", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	t.Setenv("NOWT_AUTH_BASE", srv.URL)

	store := NewStore("")
	plugin := NewCodexPlugin()
	if plugin.HasLogin(store) {
		t.Fatalf("expected HasLogin false before login")
	}

	var capturedAuthURL string
	cred, created, err := plugin.Login(context.Background(), store, LoginOptions{
		NoBrowser: true,
		ExtraArgs: map[string]string{"port_zero": "1"},
		Notify: func(msg string) {
			prefix := "Continue with OpenAI Codex in your browser. If it does not open, visit:\n"
			if strings.HasPrefix(msg, prefix) {
				rest := strings.TrimPrefix(msg, prefix)
				capturedAuthURL = strings.SplitN(rest, "\n", 2)[0]
			}
		},
		ReadLine: func(prompt string) (string, error) {
			u, _ := url.Parse(capturedAuthURL)
			st := u.Query().Get("state")
			return "http://localhost:1455/auth/callback?code=code-abc&state=" + st, nil
		},
		Timeout: 5 * time.Second,
	})
	if err != nil || !created {
		t.Fatalf("CodexPlugin Login failed: created=%v err=%v", created, err)
	}
	if cred.Email != "dev@example.com" || cred.Extra["account_id"] != "acct_ent_999" {
		t.Fatalf("unexpected Codex credential metadata: %+v", cred)
	}
	if !plugin.HasLogin(store) || plugin.StatusDetail(store) != "dev@example.com" {
		t.Fatalf("unexpected HasLogin/StatusDetail after login: has=%v detail=%q", plugin.HasLogin(store), plugin.StatusDetail(store))
	}

	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", nil)
	if err := plugin.ApplyAuth(req, cred); err != nil {
		t.Fatalf("ApplyAuth failed: %v", err)
	}
	if req.Header.Get("Authorization") != "Bearer "+jwt1 {
		t.Fatalf("unexpected Authorization header: %q", req.Header.Get("Authorization"))
	}
	if req.Header.Get("chatgpt-account-id") != "acct_ent_999" || req.Header.Get("originator") != CodexOriginator {
		t.Fatalf("missing codex headers: acct=%q originator=%q", req.Header.Get("chatgpt-account-id"), req.Header.Get("originator"))
	}

	refreshed, err := plugin.Token(context.Background(), store, true)
	if err != nil {
		t.Fatalf("Token forceRefresh failed: %v", err)
	}
	if refreshed.AccessToken != jwt2 || refreshed.RefreshToken != "rt-2" || refreshCalls.Load() != 1 {
		t.Fatalf("unexpected refreshed credential: %+v calls=%d", refreshed, refreshCalls.Load())
	}

	ok, err := plugin.Logout(context.Background(), store)
	if err != nil || !ok || plugin.HasLogin(store) {
		t.Fatalf("Logout failed: ok=%v err=%v has=%v", ok, err, plugin.HasLogin(store))
	}
}
