package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	GoogleCloudScope   = "https://www.googleapis.com/auth/cloud-platform"
	GoogleLoginMsg     = "Not signed in to Google Cloud. Run `gcloud auth application-default login`."
	googleTokenURL     = "https://oauth2.googleapis.com/token"
	googleMetadataURL  = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
	googleMetadataHost = "metadata.google.internal"
)

// GooglePlugin provides pure-Go Google Cloud ADC (authorized_user, service_account, GCE metadata)
// plus optional interactive Google OAuth PKCE when FREEHAND_GOOGLE_CLIENT_ID is set.
type GooglePlugin struct {
	Client *http.Client
	mu     sync.Mutex
	cached *Credential
}

func NewGooglePlugin() *GooglePlugin {
	return &GooglePlugin{
		Client: &http.Client{Timeout: 30 * time.Second},
	}
}

func (p *GooglePlugin) Info() PluginInfo {
	return PluginInfo{
		Name:        "google",
		Label:       "Google Cloud (Vertex AI / Gemini)",
		Source:      "builtin",
		Flow:        "adc",
		Providers:   []string{"anthropic", "openai-chat"},
		Description: "Google Cloud Application Default Credentials (pure Go) or OAuth PKCE",
	}
}

// GoogleCredentialsFile returns the path to application_default_credentials.json if present.
func GoogleCredentialsFile() string {
	if named := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); named != "" {
		return named
	}
	var root string
	if runtime.GOOS == "windows" {
		base := os.Getenv("APPDATA")
		if base == "" {
			if home, err := os.UserHomeDir(); err == nil {
				base = filepath.Join(home, "AppData", "Roaming")
			}
		}
		root = filepath.Join(base, "gcloud")
	} else {
		base := os.Getenv("CLOUDSDK_CONFIG")
		if base == "" {
			if home, err := os.UserHomeDir(); err == nil {
				base = filepath.Join(home, ".config", "gcloud")
			}
		}
		root = base
	}
	candidate := filepath.Join(root, "application_default_credentials.json")
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate
	}
	return ""
}

// GoogleProblem returns a human-readable problem string if no Google credentials are configured, or "".
func GoogleProblem() string {
	if named := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); named != "" {
		if _, err := os.Stat(named); err != nil {
			return fmt.Sprintf("GOOGLE_APPLICATION_CREDENTIALS names %s, which does not exist.", named)
		}
		return ""
	}
	if GoogleCredentialsFile() != "" {
		return ""
	}
	return GoogleLoginMsg
}

func (p *GooglePlugin) HasLogin(store *Store) bool {
	if GoogleProblem() == "" {
		return true
	}
	return store != nil && store.ActivePluginCredential("google") != nil
}

func (p *GooglePlugin) StatusDetail(store *Store) string {
	if store != nil {
		if cred := store.ActivePluginCredential("google"); cred != nil && cred.Email != "" {
			return cred.Email
		}
	}
	if f := GoogleCredentialsFile(); f != "" {
		return "ADC (" + filepath.Base(f) + ")"
	}
	return "Google Cloud ADC"
}

func (p *GooglePlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	ApplyBearerOrHeader(req, cred, "Authorization", "Bearer ")
	return nil
}

func (p *GooglePlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	// Check stored interactive OAuth credential first if present.
	if store != nil {
		if stored := store.ActivePluginCredential("google"); stored != nil && stored.RefreshToken != "" {
			now := float64(time.Now().Unix())
			if !forceRefresh && stored.AccessToken != "" && stored.ExpiresAt-RefreshMarginS > now {
				return stored, nil
			}
			fields := map[string]string{
				"grant_type":    "refresh_token",
				"client_id":     stored.ClientID,
				"refresh_token": stored.RefreshToken,
			}
			if sec := strings.TrimSpace(os.Getenv("FREEHAND_GOOGLE_CLIENT_SECRET")); sec != "" {
				fields["client_secret"] = sec
			}
			tok, _, body, err := PostForm(ctx, p.Client, googleTokenURL, fields, "freehand")
			if err == nil && jsonString(tok["access_token"]) != "" {
				stored.AccessToken = jsonString(tok["access_token"])
				if rt := jsonString(tok["refresh_token"]); rt != "" {
					stored.RefreshToken = rt
				}
				stored.ExpiresAt = float64(time.Now().Unix()) + jsonFloat(tok["expires_in"])
				_ = store.SavePluginCredential("google", stored.Subject, stored)
				return stored, nil
			}
			code := ParseOAuthErrorCode(body)
			if TerminalRefreshErrors[code] {
				_ = store.ClearPluginCredential("google")
			}
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	now := float64(time.Now().Unix())
	if !forceRefresh && p.cached != nil && p.cached.AccessToken != "" && p.cached.ExpiresAt-RefreshMarginS > now {
		return p.cached, nil
	}

	credFile := GoogleCredentialsFile()
	if credFile == "" {
		if named := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); named != "" {
			return nil, &NeedLoginError{Message: fmt.Sprintf("GOOGLE_APPLICATION_CREDENTIALS names %s, which does not exist.", named)}
		}
		// Try GCE metadata server before giving up.
		if metaCred, err := p.fetchMetadataToken(ctx); err == nil {
			p.cached = metaCred
			return metaCred, nil
		}
		return nil, &NeedLoginError{Message: GoogleLoginMsg}
	}

	raw, err := os.ReadFile(credFile)
	if err != nil {
		return nil, &NeedLoginError{Message: fmt.Sprintf("Could not read %s: %v", credFile, err)}
	}
	var adc map[string]any
	if err := json.Unmarshal(raw, &adc); err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("Invalid Google credentials file %s: %v", credFile, err)}
	}

	var refreshed *Credential
	switch jsonString(adc["type"]) {
	case "authorized_user":
		refreshed, err = p.refreshAuthorizedUser(ctx, adc)
	case "service_account":
		refreshed, err = p.exchangeServiceAccount(ctx, adc)
	default:
		return nil, &NeedLoginError{Message: fmt.Sprintf("Unsupported Google ADC credential type %q. Run `gcloud auth application-default login`.", jsonString(adc["type"]))}
	}
	if err != nil {
		return nil, err
	}
	p.cached = refreshed
	return refreshed, nil
}

func (p *GooglePlugin) refreshAuthorizedUser(ctx context.Context, adc map[string]any) (*Credential, error) {
	tokenURI := jsonString(adc["token_uri"])
	if tokenURI == "" {
		tokenURI = googleTokenURL
	}
	fields := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     jsonString(adc["client_id"]),
		"client_secret": jsonString(adc["client_secret"]),
		"refresh_token": jsonString(adc["refresh_token"]),
	}
	tok, status, body, err := PostForm(ctx, p.Client, tokenURI, fields, "freehand")
	if err != nil {
		code := ParseOAuthErrorCode(body)
		if status == 400 || status == 401 || TerminalRefreshErrors[code] {
			return nil, &NeedLoginError{Message: fmt.Sprintf("The Google sign-in could not be refreshed (%s). Run `gcloud auth application-default login`.", code)}
		}
		return nil, &AuthError{Message: fmt.Sprintf("Google's sign-in service could not be reached: %v", err)}
	}
	access := jsonString(tok["access_token"])
	if access == "" {
		return nil, &AuthError{Message: "Google token response missing access_token"}
	}
	exp := float64(time.Now().Unix()) + jsonFloat(tok["expires_in"])
	if jsonFloat(tok["expires_in"]) <= 0 {
		exp = float64(time.Now().Unix()) + 3600
	}
	return &Credential{
		AccessToken: access,
		TokenType:   "Bearer",
		ExpiresAt:   exp,
		Scopes:      []string{GoogleCloudScope},
	}, nil
}

func (p *GooglePlugin) exchangeServiceAccount(ctx context.Context, sa map[string]any) (*Credential, error) {
	privPEM := jsonString(sa["private_key"])
	clientEmail := jsonString(sa["client_email"])
	tokenURI := jsonString(sa["token_uri"])
	if tokenURI == "" {
		tokenURI = googleTokenURL
	}
	if privPEM == "" || clientEmail == "" {
		return nil, &AuthError{Message: "service account JSON is missing client_email or private_key"}
	}
	block, _ := pem.Decode([]byte(privPEM))
	if block == nil {
		return nil, &AuthError{Message: "invalid service account private key PEM"}
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if k1, err1 := x509.ParsePKCS1PrivateKey(block.Bytes); err1 == nil {
			parsedKey = k1
		} else {
			return nil, &AuthError{Message: fmt.Sprintf("could not parse service account key: %v", err)}
		}
	}
	rsaKey, ok := parsedKey.(*rsa.PrivateKey)
	if !ok {
		return nil, &AuthError{Message: "service account key is not RSA"}
	}
	now := time.Now().Unix()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":   clientEmail,
		"scope": GoogleCloudScope,
		"aud":   tokenURI,
		"iat":   now,
		"exp":   now + 3600,
	})
	signingInput := b64url(header) + "." + b64url(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, digest[:])
	if err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("could not sign JWT assertion: %v", err)}
	}
	assertion := signingInput + "." + b64url(sig)
	tok, status, body, err := PostForm(ctx, p.Client, tokenURI, map[string]string{
		"grant_type": "urn:ietf:params:oauth:grant-type:jwt-bearer",
		"assertion":  assertion,
	}, "freehand")
	if err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("Google service account token exchange failed (HTTP %d, %s)", status, ParseOAuthErrorCode(body))}
	}
	access := jsonString(tok["access_token"])
	if access == "" {
		return nil, &AuthError{Message: "Google service account response missing access_token"}
	}
	return &Credential{
		AccessToken: access,
		TokenType:   "Bearer",
		ExpiresAt:   float64(now) + jsonFloat(tok["expires_in"]),
		Email:       clientEmail,
	}, nil
}

func (p *GooglePlugin) fetchMetadataToken(ctx context.Context) (*Credential, error) {
	c := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, googleMetadataURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("metadata status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var tok map[string]any
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, err
	}
	access := jsonString(tok["access_token"])
	if access == "" {
		return nil, fmt.Errorf("empty metadata token")
	}
	return &Credential{
		AccessToken: access,
		TokenType:   "Bearer",
		ExpiresAt:   float64(time.Now().Unix()) + jsonFloat(tok["expires_in"]),
	}, nil
}

func (p *GooglePlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	clientID := strings.TrimSpace(os.Getenv("FREEHAND_GOOGLE_CLIENT_ID"))
	if opts.ExtraArgs != nil && opts.ExtraArgs["client_id"] != "" {
		clientID = opts.ExtraArgs["client_id"]
	}
	if clientID == "" {
		if GoogleProblem() == "" {
			cred, err := p.Token(ctx, store, true)
			return cred, false, err
		}
		return nil, false, &NeedLoginError{Message: GoogleLoginMsg + " Or set FREEHAND_GOOGLE_CLIENT_ID for browser OAuth PKCE."}
	}
	manifest := DeclarativeManifest{
		Name:             "google",
		Label:            "Google Cloud",
		Flow:             "pkce",
		AuthorizeURL:     "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:         googleTokenURL,
		RevocationURL:    "https://oauth2.googleapis.com/revoke",
		ClientID:         clientID,
		ClientSecretEnv:  "FREEHAND_GOOGLE_CLIENT_SECRET",
		Scopes:           []string{"openid", "email", GoogleCloudScope},
		CallbackPath:     "/auth/callback",
		ExtraAuthorize:   map[string]string{"access_type": "offline", "prompt": "consent"},
	}
	dp := &DeclarativePlugin{manifest: manifest, client: p.Client}
	return dp.Login(ctx, store, opts)
}

func (p *GooglePlugin) Logout(ctx context.Context, store *Store) (bool, error) {
	p.mu.Lock()
	p.cached = nil
	p.mu.Unlock()
	if store != nil {
		_ = store.ClearPluginCredential("google")
	}
	return true, nil
}
