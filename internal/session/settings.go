package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"nowt/internal/auth"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
)

type SettingsError struct {
	Message string
}

func (e *SettingsError) Error() string { return e.Message }

// ServiceSpec describes a built-in model service preset.
type ServiceSpec struct {
	ID         string
	Label      string
	Provider   string
	APIBase    string
	APIKeyEnv  string
	Auth       string // "", "google", "chatgpt"
	PlaceParam string // "", "region", "resource", "project"
	NeedsDep   bool   // Azure deployment
}

// Built-in 21 KEY_SERVICES + 2 GOOGLE_SERVICES matching upstream Nowt.
var Services = map[string]ServiceSpec{
	"openai":         {ID: "openai", Label: "OpenAI", Provider: fhruntime.ProviderResponses, APIBase: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"},
	"anthropic":      {ID: "anthropic", Label: "Anthropic", Provider: fhruntime.ProviderAnthropic, APIBase: "https://api.anthropic.com", APIKeyEnv: "ANTHROPIC_API_KEY"},
	"openrouter":     {ID: "openrouter", Label: "OpenRouter", Provider: fhruntime.ProviderChat, APIBase: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY"},
	"opencode-go":    {ID: "opencode-go", Label: "OpenCode Go", Provider: fhruntime.ProviderChat, APIBase: "https://opencode.ai/zen/go/v1", APIKeyEnv: "OPENCODE_API_KEY"},
	"aimlapi":        {ID: "aimlapi", Label: "AI/ML API", Provider: fhruntime.ProviderChat, APIBase: "https://api.aimlapi.com/v1", APIKeyEnv: "AIMLAPI_API_KEY"},
	"gemini":         {ID: "gemini", Label: "Gemini", Provider: fhruntime.ProviderChat, APIBase: "https://generativelanguage.googleapis.com/v1beta/openai", APIKeyEnv: "GEMINI_API_KEY"},
	"deepseek":       {ID: "deepseek", Label: "DeepSeek", Provider: fhruntime.ProviderChat, APIBase: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"},
	"kimi":           {ID: "kimi", Label: "Kimi", Provider: fhruntime.ProviderChat, APIBase: "https://api.moonshot.ai/v1", APIKeyEnv: "MOONSHOT_API_KEY"},
	"kimi-cn":        {ID: "kimi-cn", Label: "Kimi (China)", Provider: fhruntime.ProviderChat, APIBase: "https://api.moonshot.cn/v1", APIKeyEnv: "MOONSHOT_API_KEY"},
	"qwen":           {ID: "qwen", Label: "Qwen", Provider: fhruntime.ProviderChat, APIBase: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", APIKeyEnv: "DASHSCOPE_API_KEY"},
	"qwen-cn":        {ID: "qwen-cn", Label: "Qwen (China)", Provider: fhruntime.ProviderChat, APIBase: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKeyEnv: "DASHSCOPE_API_KEY"},
	"zai":            {ID: "zai", Label: "Z.ai", Provider: fhruntime.ProviderChat, APIBase: "https://api.z.ai/api/paas/v4", APIKeyEnv: "ZAI_API_KEY"},
	"zhipu":          {ID: "zhipu", Label: "Zhipu", Provider: fhruntime.ProviderChat, APIBase: "https://open.bigmodel.cn/api/paas/v4", APIKeyEnv: "ZHIPU_API_KEY"},
	"minimax":        {ID: "minimax", Label: "MiniMax", Provider: fhruntime.ProviderChat, APIBase: "https://api.minimax.io/v1", APIKeyEnv: "MINIMAX_API_KEY"},
	"minimax-cn":     {ID: "minimax-cn", Label: "MiniMax (China)", Provider: fhruntime.ProviderChat, APIBase: "https://api.minimaxi.com/v1", APIKeyEnv: "MINIMAX_API_KEY"},
	"xai":            {ID: "xai", Label: "xAI", Provider: fhruntime.ProviderChat, APIBase: "https://api.x.ai/v1", APIKeyEnv: "XAI_API_KEY"},
	"groq":           {ID: "groq", Label: "Groq", Provider: fhruntime.ProviderChat, APIBase: "https://api.groq.com/openai/v1", APIKeyEnv: "GROQ_API_KEY"},
	"mistral":        {ID: "mistral", Label: "Mistral", Provider: fhruntime.ProviderChat, APIBase: "https://api.mistral.ai/v1", APIKeyEnv: "MISTRAL_API_KEY"},
	"bedrock":        {ID: "bedrock", Label: "Amazon Bedrock (Anthropic)", Provider: fhruntime.ProviderAnthropic, APIBase: "https://bedrock-runtime.{region}.amazonaws.com", APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK", PlaceParam: "region"},
	"bedrock-openai": {ID: "bedrock-openai", Label: "Amazon Bedrock (OpenAI)", Provider: fhruntime.ProviderChat, APIBase: "https://bedrock-mantle.{region}.api.aws/v1", APIKeyEnv: "AWS_BEARER_TOKEN_BEDROCK", PlaceParam: "region"},
	"azure":          {ID: "azure", Label: "Azure OpenAI", Provider: fhruntime.ProviderResponses, APIBase: "https://{resource}.openai.azure.com/openai/v1", APIKeyEnv: "AZURE_OPENAI_API_KEY", PlaceParam: "resource", NeedsDep: true},
	"azure-claude":   {ID: "azure-claude", Label: "Azure Foundry (Claude)", Provider: fhruntime.ProviderAnthropic, APIBase: "https://{resource}.services.ai.azure.com/anthropic", APIKeyEnv: "ANTHROPIC_FOUNDRY_API_KEY", PlaceParam: "resource", NeedsDep: true},
	"vertex":         {ID: "vertex", Label: "Google Vertex AI", Provider: fhruntime.ProviderChat, APIBase: "https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}/endpoints/openapi", Auth: "google", PlaceParam: "project"},
	"vertex-claude":  {ID: "vertex-claude", Label: "Google Vertex AI (Claude)", Provider: fhruntime.ProviderAnthropic, APIBase: "https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}", Auth: "google", PlaceParam: "project"},
}

var DefaultModels = map[string]string{
	fhruntime.ProviderResponses: "gpt-6.1-sol",
	fhruntime.ProviderAnthropic: "claude-opus-5-5",
	fhruntime.ProviderChat:      "gpt-6.1-sol",
	fhruntime.ProviderCopilot:   "gpt-6.1-sol",
}

func SettingsPath() string {
	return filepath.Join(platform.NowtHome(), "config.yaml")
}

func LegacySettingsPath() string {
	return filepath.Join(platform.NowtHome(), "config.json")
}

func SettingsLockPath() string {
	return filepath.Join(platform.NowtHome(), "config.lock")
}

func WithSettingsLock(fn func() error) error {
	return platform.WithFileLock(SettingsLockPath(), fn)
}

// ReadSettings strictly reads and validates ~/.nowt/config.yaml (falling back to legacy config.json).
func ReadSettings() (map[string]any, error) {
	p := SettingsPath()
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			lp := LegacySettingsPath()
			if lraw, lerr := os.ReadFile(lp); lerr == nil {
				p = lp
				raw = lraw
				err = nil
			} else {
				return map[string]any{}, nil
			}
		} else {
			return nil, &SettingsError{Message: fmt.Sprintf("could not read %s: %v", p, err)}
		}
	}
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]any{}, nil
	}
	m, uErr := fhruntime.UnmarshalYAMLMap(raw)
	if uErr != nil {
		return nil, &SettingsError{Message: fmt.Sprintf("invalid config in %s: %v", p, uErr)}
	}
	if m == nil {
		return nil, &SettingsError{Message: fmt.Sprintf("%s must contain a mapping", p)}
	}
	if comp, ok := m["compaction"]; ok {
		if _, _, cErr := fhruntime.ValidateCompaction(comp); cErr != nil {
			return nil, &SettingsError{Message: cErr.Error()}
		}
	}
	return m, nil
}

// LoadSettings reads config.yaml, returning an empty map if unreadable (for recovery UIs).
func LoadSettings() map[string]any {
	m, err := ReadSettings()
	if err != nil {
		return map[string]any{}
	}
	return m
}

// WriteSettings atomically writes config.yaml.
func WriteSettings(data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	b, err := fhruntime.MarshalYAML2(data)
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(SettingsPath(), b, 0o600)
}

func SaveSetting(key string, val any) error {
	return WithSettingsLock(func() error {
		s, err := ReadSettings()
		if err != nil {
			return err
		}
		if val == nil {
			delete(s, key)
		} else {
			s[key] = val
		}
		return WriteSettings(s)
	})
}

func SetDefaultProvider(provider string, preset map[string]any) error {
	return WithSettingsLock(func() error {
		s, err := ReadSettings()
		if err != nil {
			return err
		}
		s["provider"] = provider
		for _, k := range []string{"model", "api_base", "api_key_env", "auth", "request_extra", "service_tier"} {
			delete(s, k)
		}
		for k, v := range preset {
			if v == nil {
				delete(s, k)
			} else {
				s[k] = v
			}
		}
		if _, hasModel := s["model"]; !hasModel {
			if dm, ok := DefaultModels[provider]; ok {
				s["model"] = dm
			}
		}
		SyncConnection(s)
		return WriteSettings(s)
	})
}

// SyncConnection keeps the active connection profile in sync with top-level flat settings if present.
func SyncConnection(s map[string]any) {
	cid, _ := s["active_connection"].(string)
	if cid == "" {
		return
	}
	conns, _ := s["connections"].(map[string]any)
	if conns == nil {
		return
	}
	prof, _ := conns[cid].(map[string]any)
	if prof == nil {
		return
	}
	cfg, _ := prof["config"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
		prof["config"] = cfg
	}
	for _, k := range ConnectionSettingsKeys {
		if v, ok := s[k]; ok {
			cfg[k] = v
		} else {
			delete(cfg, k)
		}
	}
}

var ConnectionSettingsKeys = []string{
	"provider", "gateway", "reasoning_effort", "model", "api_base", "auth",
	"api_key_env", "request_extra", "context_window", "max_output_tokens",
	"image_max_bytes", "model_options", "service_tier", "shell",
}

// GitRoot returns the repository root for cwd using core.fsmonitor=false, or "".
func GitRoot(cwd string) string {
	if cwd == "" {
		return ""
	}
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "rev-parse", "--show-toplevel")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return ""
	}
	if abs, err := filepath.EvalSymlinks(root); err == nil {
		return abs
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

// ProjectKey returns the canonical trust key (git root or resolved cwd).
func ProjectKey(cwd string) string {
	if cwd == "" {
		return ""
	}
	resolved := cwd
	if abs, err := filepath.EvalSymlinks(cwd); err == nil {
		resolved = abs
	} else if abs, err := filepath.Abs(cwd); err == nil {
		resolved = abs
	}
	if gr := GitRoot(resolved); gr != "" {
		return gr
	}
	return resolved
}

// Trust returns pointer to bool (*true=trusted, *false=untrusted, nil=unasked).
func Trust(cwd string) *bool {
	key := ProjectKey(cwd)
	if key == "" {
		return nil
	}
	s := LoadSettings()
	projects, _ := s["projects"].(map[string]any)
	if projects == nil {
		return nil
	}
	val, ok := projects[key].(string)
	if !ok {
		return nil
	}
	if val == "trusted" {
		b := true
		return &b
	}
	if val == "untrusted" {
		b := false
		return &b
	}
	return nil
}

func SetTrust(cwd string, trusted bool) error {
	key := ProjectKey(cwd)
	if key == "" {
		return nil
	}
	val := "untrusted"
	if trusted {
		val = "trusted"
	}
	return WithSettingsLock(func() error {
		s, err := ReadSettings()
		if err != nil {
			return err
		}
		projects, _ := s["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		projects[key] = val
		s["projects"] = projects
		return WriteSettings(s)
	})
}

func AutoTitles() bool {
	s := LoadSettings()
	if v, _ := s["session_titles"].(string); v == "off" {
		return false
	}
	return true
}

// ServiceSettings builds preset config fields for a built-in service ID.
func ServiceSettings(serviceID, region, resource, deployment, project string) (map[string]any, error) {
	spec, ok := Services[serviceID]
	if !ok {
		return nil, fmt.Errorf("unknown service %q", serviceID)
	}
	base := spec.APIBase
	switch spec.PlaceParam {
	case "region":
		r := region
		if r == "" {
			r = os.Getenv("AWS_REGION")
		}
		if r == "" {
			r = os.Getenv("AWS_DEFAULT_REGION")
		}
		if r == "" {
			r = "us-east-1"
		}
		base = strings.ReplaceAll(base, "{region}", r)
	case "resource":
		if resource == "" {
			return nil, fmt.Errorf("%s requires --resource", spec.Label)
		}
		base = strings.ReplaceAll(base, "{resource}", resource)
	case "project":
		proj := project
		if proj == "" {
			proj = os.Getenv("GOOGLE_CLOUD_PROJECT")
		}
		if proj == "" {
			proj = os.Getenv("CLOUDSDK_CORE_PROJECT")
		}
		if proj == "" {
			proj = os.Getenv("GCLOUD_PROJECT")
		}
		if proj == "" {
			return nil, fmt.Errorf("%s requires --project", spec.Label)
		}
		reg := region
		if reg == "" {
			reg = "global"
		}
		base = strings.ReplaceAll(strings.ReplaceAll(base, "{project}", proj), "{region}", reg)
	}
	if spec.NeedsDep && deployment == "" {
		return nil, fmt.Errorf("%s requires --deployment", spec.Label)
	}

	out := map[string]any{
		"provider": spec.Provider,
		"api_base": base,
	}
	if spec.APIKeyEnv != "" {
		out["api_key_env"] = spec.APIKeyEnv
		out["auth"] = "api_key"
	}
	if spec.Auth != "" {
		out["auth"] = spec.Auth
	}
	if spec.ID == "openai" {
		out["auth"] = "api_key"
	}
	if deployment != "" {
		out["model"] = deployment
	}
	return out, nil
}

// CredentialsProblem returns a human-readable message if cfg has no usable credentials, or "".
func CredentialsProblem(cfg map[string]any) string {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	authMode := fhruntime.CfgString(cfg, "auth", "auto")

	if prov == fhruntime.ProviderCopilot {
		if p, ok := reg.Get("copilot"); ok && p.HasLogin(store) {
			return ""
		}
		return "Not signed in to GitHub Copilot. Run `nowt login copilot` or set COPILOT_GITHUB_TOKEN."
	}
	if prov == fhruntime.ProviderCodex {
		if p, ok := reg.Get("codex"); ok && p.HasLogin(store) {
			return ""
		}
		return "Not signed in with OpenAI Codex. Run `nowt login codex`."
	}
	if prov == fhruntime.ProviderClaudeCode {
		bin := fhruntime.ClaudeBin(cfg)
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Sprintf("Claude Code CLI %q not found on PATH (install claude or set claude_bin).", bin)
		}
		return ""
	}
	if authMode == "none" {
		return ""
	}
	if authMode == "google" {
		return auth.GoogleProblem()
	}
	if strings.HasPrefix(authMode, "oauth:") {
		plugName := strings.TrimPrefix(authMode, "oauth:")
		p, ok := reg.Get(plugName)
		if !ok {
			return fmt.Sprintf("OAuth plugin %q is not installed.", plugName)
		}
		if !p.HasLogin(store) {
			return fmt.Sprintf("Not signed in with %s. Run `nowt login %s`.", p.Info().Label, plugName)
		}
		return ""
	}
	if authMode != "auto" && authMode != "chatgpt" && authMode != "api_key" {
		if p, ok := reg.Get(authMode); ok {
			if !p.HasLogin(store) {
				return fmt.Sprintf("Not signed in with %s. Run `nowt login %s`.", p.Info().Label, authMode)
			}
			return ""
		}
	}
	if fhruntime.PlanSigns(cfg, store) {
		if store.HasChatGPTLogin() {
			return ""
		}
		return "Not signed in with ChatGPT. Run `nowt login`."
	}
	if authMode == "chatgpt" {
		return "Not signed in with ChatGPT. Run `nowt login`."
	}
	envName := fhruntime.KeyEnv(cfg, prov)
	if envName != "" {
		if strings.TrimSpace(os.Getenv(envName)) != "" {
			return ""
		}
		if store.APIKeys()[envName] != "" {
			return ""
		}
		return fmt.Sprintf("Missing credentials (%s). Run `nowt login` or set %s.", envName, envName)
	}
	if prov == fhruntime.ProviderChat && fhruntime.CfgString(cfg, "api_base", "") != "" {
		// OpenAI-compatible local server without key_env
		return ""
	}
	return "Missing credentials. Run `nowt login` or set an API key."
}

// ServiceOf infers the built-in service ID for a provider + api_base, or "".
func ServiceOf(provider, apiBase string) string {
	base := strings.TrimRight(apiBase, "/")
	for id, spec := range Services {
		if spec.Provider == provider && strings.TrimRight(spec.APIBase, "/") == base {
			return id
		}
	}
	if provider == fhruntime.ProviderCopilot {
		return "copilot"
	}
	_ = runtime.GOOS
	return ""
}

func UserFile() string {
	p := filepath.Join(platform.NowtHome(), "AGENTS.md")
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p
	}
	return ""
}
