package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func makeFakeJWT(claims map[string]any) string {
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	pl, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl) + ".sig"
}

func TestStoreAPIKeysAndHostID(t *testing.T) {
	home := t.TempDir()
	store := NewStore(home)

	id1, err := store.HostID()
	if err != nil {
		t.Fatalf("HostID failed: %v", err)
	}
	id2, err := store.HostID()
	if err != nil || id1 != id2 {
		t.Fatalf("HostID mismatch: %q vs %q (err=%v)", id1, id2, err)
	}

	changed, err := store.SetAPIKey("OPENAI_API_KEY", "sk-test-123")
	if err != nil || !changed {
		t.Fatalf("SetAPIKey failed: changed=%v err=%v", changed, err)
	}
	if keys := store.APIKeys(); keys["OPENAI_API_KEY"] != "sk-test-123" {
		t.Fatalf("unexpected keys: %+v", keys)
	}
	changed, err = store.SetAPIKey("OPENAI_API_KEY", "")
	if err != nil || !changed {
		t.Fatalf("SetAPIKey clear failed: changed=%v err=%v", changed, err)
	}
	if keys := store.APIKeys(); len(keys) != 0 {
		t.Fatalf("expected empty keys, got %+v", keys)
	}
}

func TestChatGPTPKCELoginRefreshAndLogout(t *testing.T) {
	var refreshCount atomic.Int32
	var revoked atomic.Bool

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/accounts/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		grant := r.Form.Get("grant_type")
		w.Header().Set("Content-Type", "application/json")
		if grant == "authorization_code" {
			nonce := "expected-nonce"
			_ = nonce
			// Nonce comes from query during authorize; test passes it through URL below.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "acc-1",
				"refresh_token": "ref-1",
				"expires_in":    3600,
				"token_type":    "Bearer",
				"scope":         ChatGPTScope,
				"id_token": makeFakeJWT(map[string]any{
					"iss":   srvURL,
					"aud":   "issued-client-123",
					"exp":   time.Now().Unix() + 3600,
					"nonce": r.Form.Get("code"), // test server echoes nonce inside code
					"sub":   "user-sub-1",
					"email": "tester@example.com",
				}),
			})
			return
		}
		if grant == "refresh_token" {
			n := refreshCount.Add(1)
			if n == 2 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "acc-2",
				"refresh_token": "ref-2",
				"expires_in":    3600,
				"token_type":    "Bearer",
			})
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	})
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"revocation_endpoint": srvURL + "/oauth/revoke",
		})
	})
	mux.HandleFunc("/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		revoked.Store(true)
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL
	t.Setenv("FREEHAND_AUTH_BASE", srvURL)

	store := NewStore(t.TempDir())
	plugin := NewChatGPTPlugin()

	cred, first, err := plugin.Login(context.Background(), store, LoginOptions{
		ExtraArgs: map[string]string{"port_zero": "1"},
		OpenBrowser: func(authURL string) error {
			u, _ := url.Parse(authURL)
			q := u.Query()
			cbURL, _ := url.Parse(q.Get("redirect_uri"))
			cbQ := cbURL.Query()
			cbQ.Set("state", q.Get("state"))
			cbQ.Set("code", q.Get("nonce"))
			cbQ.Set("client_id", "issued-client-123")
			cbURL.RawQuery = cbQ.Encode()
			resp, err := http.Get(cbURL.String())
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		},
	})
	if err != nil {
		t.Fatalf("ChatGPT Login failed: %v", err)
	}
	if !first || cred.AccessToken != "acc-1" || !plugin.HasLogin(store) {
		t.Fatalf("unexpected login result: first=%v cred=%+v", first, cred)
	}

	// Force refresh -> acc-2
	refreshed, err := plugin.Token(context.Background(), store, true)
	if err != nil || refreshed.AccessToken != "acc-2" {
		t.Fatalf("refresh failed: cred=%+v err=%v", refreshed, err)
	}

	// Logout revokes token
	okRevoked, err := plugin.Logout(context.Background(), store)
	if err != nil || !okRevoked || !revoked.Load() {
		t.Fatalf("logout failed: revoked=%v okRevoked=%v err=%v", revoked.Load(), okRevoked, err)
	}
	if plugin.HasLogin(store) {
		t.Fatalf("expected HasLogin=false after logout")
	}

	// Second refresh attempt on a valid account returning invalid_grant clears tokens
	data, _ := store.Load()
	sub := "user-sub-1"
	data.Accounts[sub]["refresh_token"] = "ref-stale"
	data.Accounts[sub]["access_token"] = "acc-stale"
	data.Accounts[sub]["expires_at"] = float64(time.Now().Unix()) - 10
	data.Active = &sub
	_ = store.Save(data)
	_, err = plugin.Token(context.Background(), store, false)
	if !IsNeedLogin(err) {
		t.Fatalf("expected NeedLoginError on invalid_grant, got %v", err)
	}
}

func TestGoogleServiceAccountJWTExchange(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "gcp-sa-token",
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer srv.Close()

	saPath := filepath.Join(t.TempDir(), "sa.json")
	saJSON, _ := json.Marshal(map[string]any{
		"type":         "service_account",
		"client_email": "bot@proj.iam.gserviceaccount.com",
		"private_key":  string(pemBytes),
		"token_uri":    srv.URL,
	})
	if err := os.WriteFile(saPath, saJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saPath)

	gp := NewGooglePlugin()
	cred, err := gp.Token(context.Background(), nil, true)
	if err != nil || cred.AccessToken != "gcp-sa-token" {
		t.Fatalf("Google SA Token failed: cred=%+v err=%v", cred, err)
	}
}

func TestDeclarativeDeviceCodeAndClientCredentials(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/device":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev-1",
				"user_code":        "ABCD-1234",
				"verification_uri": "https://example.com/device",
				"interval":         0.01,
				"expires_in":       60,
			})
		case "/token":
			grant := r.Form.Get("grant_type")
			if grant == "client_credentials" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "cc-token",
					"expires_in":   3600,
				})
				return
			}
			n := polls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "dev-acc",
				"refresh_token": "dev-ref",
				"expires_in":    3600,
			})
		case "/revoke":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	plugDir := filepath.Join(home, "plugins", "auth")
	_ = os.MkdirAll(plugDir, 0o700)

	devManifest, _ := json.Marshal(DeclarativeManifest{
		Name:          "devflow",
		Label:         "DevFlow",
		Flow:          "device_code",
		DeviceAuthURL: srv.URL + "/device",
		TokenURL:      srv.URL + "/token",
		RevocationURL: srv.URL + "/revoke",
		ClientID:      "cid-1",
		Scopes:        []string{"read"},
	})
	_ = os.WriteFile(filepath.Join(plugDir, "devflow.json"), devManifest, 0o600)

	ccManifest, _ := json.Marshal(DeclarativeManifest{
		Name:     "m2m",
		Label:    "M2M",
		Flow:     "client_credentials",
		TokenURL: srv.URL + "/token",
		ClientID: "cid-m2m",
	})
	_ = os.WriteFile(filepath.Join(plugDir, "m2m.json"), ccManifest, 0o600)

	reg := NewRegistry(home)
	store := NewStore(home)

	pDev, ok := reg.Get("devflow")
	if !ok {
		t.Fatal("devflow declarative plugin not discovered")
	}
	var gotCode string
	cred, _, err := pDev.Login(context.Background(), store, LoginOptions{
		NoBrowser: true,
		OnDeviceCode: func(_, code string) {
			gotCode = code
		},
	})
	if err != nil || gotCode != "ABCD-1234" || cred.AccessToken != "dev-acc" {
		t.Fatalf("device flow failed: code=%q cred=%+v err=%v", gotCode, cred, err)
	}
	if okRev, err := pDev.Logout(context.Background(), store); err != nil || !okRev {
		t.Fatalf("device logout failed: okRev=%v err=%v", okRev, err)
	}

	pCC, ok := reg.Get("m2m")
	if !ok {
		t.Fatal("m2m declarative plugin not discovered")
	}
	credCC, err := pCC.Token(context.Background(), store, false)
	if err != nil || credCC.AccessToken != "cc-token" {
		t.Fatalf("client_credentials failed: cred=%+v err=%v", credCC, err)
	}
}

func TestExecutablePluginDiscoveryAndRun(t *testing.T) {
	home := t.TempDir()
	plugDir := filepath.Join(home, "plugins", "auth")
	_ = os.MkdirAll(plugDir, 0o700)

	if runtime.GOOS == "windows" {
		script := filepath.Join(plugDir, "freehand-auth-extdemo.cmd")
		body := `@echo off
set /p input=
echo {"info":{"name":"extdemo","label":"Ext Demo","flow":"custom"},"credential":{"access_token":"ext-tok-1","refresh_token":"ext-ref-1","subject":"ext-user"},"revoked":true}
`
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		script := filepath.Join(plugDir, "freehand-auth-extdemo")
		body := fmt.Sprintf("#!/bin/sh\ncat >/dev/null\necho '{\"info\":{\"name\":\"extdemo\",\"label\":\"Ext Demo\",\"flow\":\"custom\"},\"credential\":{\"access_token\":\"ext-tok-1\",\"refresh_token\":\"ext-ref-1\",\"subject\":\"ext-user\"},\"revoked\":true}'\n")
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	reg := NewRegistry(home)
	store := NewStore(home)
	p, ok := reg.Get("extdemo")
	if !ok {
		t.Fatal("executable plugin extdemo not discovered")
	}
	cred, _, err := p.Login(context.Background(), store, LoginOptions{})
	if err != nil || cred.AccessToken != "ext-tok-1" {
		t.Fatalf("executable plugin login failed: cred=%+v err=%v", cred, err)
	}
	if !p.HasLogin(store) {
		t.Fatal("expected HasLogin=true")
	}
	if rev, err := p.Logout(context.Background(), store); err != nil || !rev {
		t.Fatalf("executable plugin logout failed: rev=%v err=%v", rev, err)
	}
}
