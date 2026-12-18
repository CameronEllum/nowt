package auth

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// PluginInfo describes an OAuth / sign-in plugin.
type PluginInfo struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Source      string   `json:"source"` // "builtin" | "declarative" | "executable"
	Flow        string   `json:"flow"`   // "pkce" | "device_code" | "client_credentials" | "adc" | "custom"
	Providers   []string `json:"providers"`
	Description string   `json:"description"`
	ConfigPath  string   `json:"config_path,omitempty"`
}

// LoginOptions configures interactive or programmatic login.
type LoginOptions struct {
	NewAccount     bool
	Port           int
	NoBrowser      bool
	AllowPlaintext bool
	OpenBrowser    func(string) error
	Notify         func(string)
	OnDeviceCode   func(url, code string)
	ReadLine       func(prompt string) (string, error)
	Timeout        time.Duration
	ExtraArgs      map[string]string
}

// Credential holds an active token set returned by an auth plugin.
type Credential struct {
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	IDToken      string            `json:"id_token,omitempty"`
	TokenType    string            `json:"token_type,omitempty"`
	ExpiresAt    float64           `json:"expires_at,omitempty"`
	Scopes       []string          `json:"scopes,omitempty"`
	Subject      string            `json:"subject,omitempty"`
	Email        string            `json:"email,omitempty"`
	ClientID     string            `json:"client_id,omitempty"`
	SavedAt      string            `json:"saved_at,omitempty"`
	Extra        map[string]any    `json:"extra,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
}

// PluginStatus summarizes a plugin and whether it currently has active credentials.
type PluginStatus struct {
	Info     PluginInfo `json:"info"`
	SignedIn bool       `json:"signed_in"`
	Account  string     `json:"account,omitempty"`
	Detail   string     `json:"detail,omitempty"`
}

// Plugin is the contract implemented by built-in, declarative JSON, and external executable OAuth plugins.
type Plugin interface {
	Info() PluginInfo
	Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error)
	Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error)
	Logout(ctx context.Context, store *Store) (bool, error)
	HasLogin(store *Store) bool
	StatusDetail(store *Store) string
	ApplyAuth(req *http.Request, cred *Credential) error
}

// Registry manages registered OAuth plugins.
type Registry struct {
	mu      sync.RWMutex
	plugins map[string]Plugin
}

// NewRegistry creates a Registry preloaded with built-in plugins and plugins discovered under homeDir/plugins/auth.
func NewRegistry(homeDir string) *Registry {
	r := &Registry{plugins: map[string]Plugin{}}
	r.Register(NewChatGPTPlugin())
	r.Register(NewCodexPlugin())
	r.Register(NewGooglePlugin())
	r.Register(NewCopilotPlugin())
	if homeDir != "" {
		pluginDir := filepath.Join(homeDir, "plugins", "auth")
		for _, p := range loadDeclarativePlugins(pluginDir) {
			r.Register(p)
		}
		for _, p := range discoverExecutablePlugins(pluginDir) {
			r.Register(p)
		}
	}
	return r
}

// Register adds or replaces a plugin in the registry by its canonical lowercase name.
func (r *Registry) Register(p Plugin) {
	if p == nil {
		return
	}
	info := p.Info()
	name := strings.ToLower(strings.TrimSpace(info.Name))
	if name == "" {
		return
	}
	r.mu.Lock()
	r.plugins[name] = p
	r.mu.Unlock()
}

// Get looks up a plugin by name (supports optional "oauth:" prefix).
func (r *Registry) Get(name string) (Plugin, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "oauth:")
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.plugins[n]
	return p, ok
}

// List returns all registered plugins sorted by source priority then name.
func (r *Registry) List() []Plugin {
	r.mu.RLock()
	out := make([]Plugin, 0, len(r.plugins))
	for _, p := range r.plugins {
		out = append(out, p)
	}
	r.mu.RUnlock()
	order := map[string]int{"builtin": 0, "declarative": 1, "executable": 2}
	sort.Slice(out, func(i, j int) bool {
		ii, ij := out[i].Info(), out[j].Info()
		oi, oj := order[ii.Source], order[ij.Source]
		if oi != oj {
			return oi < oj
		}
		return ii.Name < ij.Name
	})
	return out
}

// Statuses returns status metadata for every registered plugin against store.
func (r *Registry) Statuses(store *Store) []PluginStatus {
	plugins := r.List()
	out := make([]PluginStatus, 0, len(plugins))
	for _, p := range plugins {
		info := p.Info()
		signedIn := p.HasLogin(store)
		detail := ""
		if signedIn {
			detail = p.StatusDetail(store)
		}
		out = append(out, PluginStatus{
			Info:     info,
			SignedIn: signedIn,
			Account:  detail,
			Detail:   detail,
		})
	}
	return out
}

// DefaultRegistry loads plugins from platform.NowtHome().
func DefaultRegistry() *Registry {
	return NewRegistry(NewStore("").Root)
}

// ApplyBearerOrHeader applies standard Bearer or custom header authentication to req.
func ApplyBearerOrHeader(req *http.Request, cred *Credential, headerName, prefix string) {
	if cred == nil {
		return
	}
	for k, v := range cred.Headers {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if cred.AccessToken == "" {
		return
	}
	if headerName == "" {
		headerName = "Authorization"
	}
	if prefix == "" && strings.EqualFold(headerName, "Authorization") {
		tt := cred.TokenType
		if tt == "" {
			tt = "Bearer"
		}
		prefix = tt + " "
	}
	req.Header.Set(headerName, prefix+cred.AccessToken)
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
