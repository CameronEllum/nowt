package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const execPluginPrefix = "freehand-auth-"

// ExecutablePlugin invokes an external executable freehand-auth-<name>[.exe] over stdin/stdout JSON.
type ExecutablePlugin struct {
	info PluginInfo
	exe  string
}

type execPluginRequest struct {
	Op         string            `json:"op"`
	Credential *Credential       `json:"credential,omitempty"`
	Options    map[string]string `json:"options,omitempty"`
}

type execPluginResponse struct {
	Info       *PluginInfo `json:"info,omitempty"`
	Credential *Credential `json:"credential,omitempty"`
	Revoked    bool        `json:"revoked,omitempty"`
	Error      string      `json:"error,omitempty"`
	NeedLogin  bool        `json:"need_login,omitempty"`
}

func discoverExecutablePlugins(pluginDir string) []Plugin {
	seen := map[string]string{}
	var searchDirs []string
	if pluginDir != "" {
		searchDirs = append(searchDirs, pluginDir)
	}
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p != "" {
			searchDirs = append(searchDirs, p)
		}
	}

	for _, dir := range searchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			lower := strings.ToLower(name)
			if !strings.HasPrefix(lower, execPluginPrefix) {
				continue
			}
			if runtime.GOOS == "windows" {
				ext := strings.ToLower(filepath.Ext(lower))
				if ext != ".exe" && ext != ".cmd" && ext != ".bat" && ext != ".ps1" {
					continue
				}
			} else {
				info, err := entry.Info()
				if err != nil || info.Mode()&0o111 == 0 {
					continue
				}
			}
			plugName := strings.TrimPrefix(lower, execPluginPrefix)
			if ext := filepath.Ext(plugName); ext != "" {
				plugName = strings.TrimSuffix(plugName, ext)
			}
			if plugName == "" || seen[plugName] != "" {
				continue
			}
			seen[plugName] = filepath.Join(dir, name)
		}
	}

	var out []Plugin
	for plugName, exePath := range seen {
		ep := &ExecutablePlugin{
			exe: exePath,
			info: PluginInfo{
				Name:       plugName,
				Label:      plugName,
				Source:     "executable",
				Flow:       "custom",
				ConfigPath: exePath,
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		resp, err := ep.invoke(ctx, execPluginRequest{Op: "manifest"})
		cancel()
		if err == nil && resp.Info != nil {
			if resp.Info.Name != "" {
				ep.info.Name = resp.Info.Name
			}
			if resp.Info.Label != "" {
				ep.info.Label = resp.Info.Label
			}
			if resp.Info.Flow != "" {
				ep.info.Flow = resp.Info.Flow
			}
			ep.info.Providers = resp.Info.Providers
			ep.info.Description = resp.Info.Description
		}
		out = append(out, ep)
	}
	return out
}

func (p *ExecutablePlugin) Info() PluginInfo {
	return p.info
}

func (p *ExecutablePlugin) HasLogin(store *Store) bool {
	if store == nil {
		return false
	}
	cred := store.ActivePluginCredential(p.info.Name)
	return cred != nil && (cred.AccessToken != "" || cred.RefreshToken != "")
}

func (p *ExecutablePlugin) StatusDetail(store *Store) string {
	if store == nil {
		return ""
	}
	cred := store.ActivePluginCredential(p.info.Name)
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

func (p *ExecutablePlugin) ApplyAuth(req *http.Request, cred *Credential) error {
	ApplyBearerOrHeader(req, cred, "Authorization", "Bearer ")
	return nil
}

func (p *ExecutablePlugin) Login(ctx context.Context, store *Store, opts LoginOptions) (*Credential, bool, error) {
	resp, err := p.invoke(ctx, execPluginRequest{Op: "login", Options: opts.ExtraArgs})
	if err != nil {
		return nil, false, err
	}
	if resp.Credential == nil || (resp.Credential.AccessToken == "" && resp.Credential.RefreshToken == "") {
		return nil, false, &AuthError{Message: fmt.Sprintf("plugin %s returned no credential", p.info.Name)}
	}
	subj := resp.Credential.Subject
	if subj == "" {
		subj = p.info.Name
	}
	first := store != nil && store.ActivePluginCredential(p.info.Name) == nil
	if store != nil {
		if err := store.SavePluginCredential(p.info.Name, subj, resp.Credential); err != nil {
			return nil, false, err
		}
	}
	return resp.Credential, first, nil
}

func (p *ExecutablePlugin) Token(ctx context.Context, store *Store, forceRefresh bool) (*Credential, error) {
	var cur *Credential
	if store != nil {
		cur = store.ActivePluginCredential(p.info.Name)
	}
	if cur == nil {
		return nil, &NeedLoginError{Message: fmt.Sprintf("not signed in with %s; run `freehand login %s`", p.info.Label, p.info.Name)}
	}
	now := float64(time.Now().Unix())
	if !forceRefresh && cur.AccessToken != "" && (cur.ExpiresAt <= 0 || cur.ExpiresAt-RefreshMarginS > now) {
		return cur, nil
	}
	resp, err := p.invoke(ctx, execPluginRequest{Op: "refresh", Credential: cur})
	if err != nil {
		return nil, err
	}
	if resp.Credential == nil || resp.Credential.AccessToken == "" {
		return nil, &AuthError{Message: fmt.Sprintf("plugin %s refresh returned no access token", p.info.Name)}
	}
	if store != nil {
		subj := resp.Credential.Subject
		if subj == "" {
			subj = cur.Subject
		}
		_ = store.SavePluginCredential(p.info.Name, subj, resp.Credential)
	}
	return resp.Credential, nil
}

func (p *ExecutablePlugin) Logout(ctx context.Context, store *Store) (bool, error) {
	var cur *Credential
	if store != nil {
		cur = store.ActivePluginCredential(p.info.Name)
	}
	resp, err := p.invoke(ctx, execPluginRequest{Op: "logout", Credential: cur})
	if store != nil {
		_ = store.ClearPluginCredential(p.info.Name)
	}
	if err != nil {
		return false, err
	}
	return resp.Revoked, nil
}

func (p *ExecutablePlugin) invoke(ctx context.Context, req execPluginRequest) (*execPluginResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" && strings.HasSuffix(strings.ToLower(p.exe), ".ps1") {
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-File", p.exe)
	} else {
		cmd = exec.CommandContext(ctx, p.exe)
	}
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, &AuthError{Message: fmt.Sprintf("auth plugin %s failed: %s", p.info.Name, msg)}
	}
	var resp execPluginResponse
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil {
		return nil, &AuthError{Message: fmt.Sprintf("auth plugin %s returned invalid JSON: %v", p.info.Name, err)}
	}
	if resp.Error != "" {
		if resp.NeedLogin {
			return nil, &NeedLoginError{Message: resp.Error}
		}
		return nil, &AuthError{Message: resp.Error}
	}
	return &resp, nil
}
