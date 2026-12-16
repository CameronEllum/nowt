package auth

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"freehand/internal/platform"
)

const (
	RefreshMarginS = 300.0
	UsageURL       = "https://chatgpt.com/settings/usage"
)

// AuthError represents a temporary or recoverable authentication failure.
type AuthError struct {
	Message string
}

func (e *AuthError) Error() string { return e.Message }

// NeedLoginError indicates there are no usable credentials and the user must sign in.
type NeedLoginError struct {
	Message string
}

func (e *NeedLoginError) Error() string { return e.Message }

// IsNeedLogin reports whether err is or wraps NeedLoginError.
func IsNeedLogin(err error) bool {
	var nl *NeedLoginError
	return errors.As(err, &nl)
}

// StoreData mirrors upstream auth.json plus an extensible "plugins" namespace.
type StoreData struct {
	Active   *string                          `json:"active"`
	Accounts map[string]map[string]any        `json:"accounts"`
	APIKeys  map[string]string                `json:"api_keys,omitempty"`
	Plugins  map[string]*PluginAccountSection `json:"plugins,omitempty"`
}

// PluginAccountSection stores active account and per-subject credentials for an OAuth plugin.
type PluginAccountSection struct {
	Active   string                 `json:"active,omitempty"`
	Accounts map[string]*Credential `json:"accounts,omitempty"`
}

// Store manages $FREEHAND_HOME/auth.json and $FREEHAND_HOME/host_id with cross-process locking.
type Store struct {
	Root string
	Path string
}

// NewStore creates a Store rooted at root (defaults to platform.FreehandHome()).
func NewStore(root string) *Store {
	if root == "" {
		root = platform.FreehandHome()
	}
	return &Store{
		Root: root,
		Path: filepath.Join(root, "auth.json"),
	}
}

func (s *Store) lockPath() string {
	return filepath.Join(s.Root, "auth.lock")
}

// WithLock executes fn while holding an exclusive cross-process lock on auth.lock.
func (s *Store) WithLock(fn func() error) error {
	return platform.WithFileLock(s.lockPath(), fn)
}

// Load reads auth.json, initializing empty maps if absent.
func (s *Store) Load() (*StoreData, error) {
	data := &StoreData{
		Accounts: map[string]map[string]any{},
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return data, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return data, nil
	}
	if err := json.Unmarshal(raw, data); err != nil {
		return nil, fmt.Errorf("invalid auth.json: %w", err)
	}
	if data.Accounts == nil {
		data.Accounts = map[string]map[string]any{}
	}
	return data, nil
}

// Save atomically writes auth.json with mode 0600.
func (s *Store) Save(data *StoreData) error {
	if data.Accounts == nil {
		data.Accounts = map[string]map[string]any{}
	}
	raw, err := json.MarshalIndent(data, "", " ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return platform.AtomicWriteFile(s.Path, raw, 0o600)
}

// HostID returns a stable per-install URN UUID (urn:uuid:...), creating it once if missing.
func (s *Store) HostID() (string, error) {
	p := filepath.Join(s.Root, "host_id")
	if raw, err := os.ReadFile(p); err == nil {
		val := strings.TrimSpace(string(raw))
		if strings.HasPrefix(val, "urn:uuid:") {
			return val, nil
		}
	}
	id := fmt.Sprintf("urn:uuid:%s", newUUIDv4())
	if err := platform.AtomicWriteFile(p, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// ActiveChatGPT returns the currently active ChatGPT account record, or nil.
func (s *Store) ActiveChatGPT() map[string]any {
	data, err := s.Load()
	if err != nil || data.Active == nil || *data.Active == "" {
		return nil
	}
	return data.Accounts[*data.Active]
}

// HasChatGPTLogin reports whether an active ChatGPT login with plan_usage exists.
func (s *Store) HasChatGPTLogin() bool {
	acct := s.ActiveChatGPT()
	if acct == nil {
		return false
	}
	rt, _ := acct["refresh_token"].(string)
	pu, _ := acct["plan_usage"].(bool)
	return rt != "" && pu
}

// APIKeys returns saved API keys keyed by env var name.
func (s *Store) APIKeys() map[string]string {
	data, err := s.Load()
	if err != nil || data.APIKeys == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(data.APIKeys))
	for k, v := range data.APIKeys {
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// SetAPIKey saves or removes (when value == "") an API key under envName.
func (s *Store) SetAPIKey(envName, value string) (bool, error) {
	var changed bool
	err := s.WithLock(func() error {
		data, err := s.Load()
		if err != nil {
			return err
		}
		if data.APIKeys == nil {
			data.APIKeys = map[string]string{}
		}
		if value == "" {
			if _, ok := data.APIKeys[envName]; !ok {
				return nil
			}
			delete(data.APIKeys, envName)
			changed = true
		} else {
			if data.APIKeys[envName] == value {
				return nil
			}
			data.APIKeys[envName] = value
			changed = true
		}
		return s.Save(data)
	})
	return changed, err
}

// ActivePluginCredential returns the active stored credential for pluginName, or nil.
func (s *Store) ActivePluginCredential(pluginName string) *Credential {
	data, err := s.Load()
	if err != nil || data.Plugins == nil {
		return nil
	}
	sec := data.Plugins[pluginName]
	if sec == nil || sec.Active == "" || sec.Accounts == nil {
		return nil
	}
	return sec.Accounts[sec.Active]
}

// SavePluginCredential stores a credential for pluginName and marks subject as active.
func (s *Store) SavePluginCredential(pluginName, subject string, cred *Credential) error {
	if subject == "" {
		subject = "default"
	}
	return s.WithLock(func() error {
		data, err := s.Load()
		if err != nil {
			return err
		}
		if data.Plugins == nil {
			data.Plugins = map[string]*PluginAccountSection{}
		}
		sec := data.Plugins[pluginName]
		if sec == nil {
			sec = &PluginAccountSection{Accounts: map[string]*Credential{}}
			data.Plugins[pluginName] = sec
		}
		if sec.Accounts == nil {
			sec.Accounts = map[string]*Credential{}
		}
		cred.Subject = subject
		cred.SavedAt = time.Now().UTC().Format(time.RFC3339)
		sec.Accounts[subject] = cred
		sec.Active = subject
		return s.Save(data)
	})
}

// ClearPluginCredential removes stored tokens for the active account of pluginName.
func (s *Store) ClearPluginCredential(pluginName string) error {
	return s.WithLock(func() error {
		data, err := s.Load()
		if err != nil {
			return err
		}
		if data.Plugins == nil {
			return nil
		}
		sec := data.Plugins[pluginName]
		if sec == nil || sec.Active == "" {
			return nil
		}
		delete(sec.Accounts, sec.Active)
		sec.Active = ""
		for subj := range sec.Accounts {
			sec.Active = subj
			break
		}
		if len(sec.Accounts) == 0 {
			delete(data.Plugins, pluginName)
		}
		return s.Save(data)
	})
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
