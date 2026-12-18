package connections

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"nowt/internal/auth"
	"nowt/internal/models"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
)

var (
	cidRe         = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	placeRe       = regexp.MustCompile(`\{[a-z]+\}`)
	envNameRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type Profile struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Config map[string]any `json:"config"`
	Models []string       `json:"models,omitempty"`
}

func Materialize(settings map[string]any) (string, map[string]Profile) {
	out := map[string]Profile{}
	active, _ := settings["active_connection"].(string)
	if rawConns, ok := settings["connections"].(map[string]any); ok {
		for cid, raw := range rawConns {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			cfg, _ := m["config"].(map[string]any)
			var mods []string
			if arr, ok := m["models"].([]any); ok {
				for _, item := range arr {
					if s, ok := item.(string); ok && s != "" {
						mods = append(mods, s)
					}
				}
			}
			out[cid] = Profile{ID: cid, Name: name, Config: fhruntime.CloneMap(cfg), Models: mods}
		}
	}
	if len(out) == 0 {
		flat := map[string]any{}
		for _, k := range session.ConnectionSettingsKeys {
			if v, ok := settings[k]; ok {
				flat[k] = v
			}
		}
		if _, ok := flat["provider"]; !ok {
			flat["provider"] = fhruntime.ProviderResponses
		}
		out["current"] = Profile{ID: "current", Name: "Default", Config: flat}
		active = "current"
	}
	if active == "" || out[active].ID == "" {
		for k := range out {
			active = k
			break
		}
	}
	return active, out
}

func Overview() map[string]any {
	s := session.LoadSettings()
	active, profs := Materialize(s)
	ids := make([]string, 0, len(profs))
	for k := range profs {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		p := profs[id]
		items = append(items, map[string]any{
			"id":         p.ID,
			"name":       p.Name,
			"active":     p.ID == active,
			"config":     p.Config,
			"models":     p.Models,
			"credential": CredentialStatus(p.Config),
		})
	}
	return map[string]any{
		"active":      active,
		"connections": items,
	}
}

func CredentialStatus(cfg map[string]any) map[string]any {
	prob := session.CredentialsProblem(cfg)
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	authMode := fhruntime.CfgString(cfg, "auth", "auto")
	envName := fhruntime.KeyEnv(cfg, prov)
	source := ""
	if prob == "" {
		if authMode == "google" {
			source = "google"
		} else if strings.HasPrefix(authMode, "oauth:") {
			source = authMode
		} else if fhruntime.PlanSigns(cfg, auth.NewStore("")) {
			source = "chatgpt"
		} else if envName != "" && os.Getenv(envName) != "" {
			source = "environment"
		} else if envName != "" {
			source = "saved"
		} else if prov == fhruntime.ProviderCopilot {
			source = "copilot"
		} else if prov == fhruntime.ProviderCodex {
			source = "codex"
		} else if prov == fhruntime.ProviderClaudeCode {
			source = "claude-code"
		} else {
			source = "none"
		}
	}
	return map[string]any{
		"ready":   prob == "",
		"problem": prob,
		"source":  source,
		"env":     envName,
	}
}

func ValidateConfig(cfg map[string]any) error {
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	authMode := fhruntime.CfgString(cfg, "auth", "auto")
	base := fhruntime.CfgString(cfg, "api_base", "")
	if placeRe.MatchString(base) {
		return fmt.Errorf("endpoint %q still contains unfilled placeholders", base)
	}
	if prov == fhruntime.ProviderAnthropic && authMode == "none" {
		return fmt.Errorf("anthropic requires authentication")
	}
	if prov == fhruntime.ProviderCopilot {
		if base != "" && strings.TrimRight(base, "/") != fhruntime.DefaultAPIBases[fhruntime.ProviderCopilot] {
			return fmt.Errorf("copilot does not support custom api_base")
		}
		if cfg["gateway"] != nil || cfg["request_extra"] != nil || cfg["max_output_tokens"] != nil {
			return fmt.Errorf("copilot does not support gateway, request_extra, or max_output_tokens")
		}
		if authMode != "auto" && authMode != "" {
			return fmt.Errorf("copilot manages its own sign-in")
		}
	}
	if prov == fhruntime.ProviderCodex {
		if base != "" && strings.TrimRight(base, "/") != fhruntime.DefaultAPIBases[fhruntime.ProviderCodex] {
			return fmt.Errorf("openai-codex does not support custom api_base")
		}
		if cfg["gateway"] != nil || cfg["request_extra"] != nil || cfg["max_output_tokens"] != nil {
			return fmt.Errorf("openai-codex does not support gateway, request_extra, or max_output_tokens")
		}
		if authMode != "auto" && authMode != "" && authMode != "codex" && authMode != "oauth:codex" {
			return fmt.Errorf("openai-codex manages its own OAuth sign-in")
		}
	}
	if authMode == "google" && prov != fhruntime.ProviderChat && prov != fhruntime.ProviderAnthropic {
		return fmt.Errorf("google auth is only supported with openai-chat or anthropic")
	}
	if authMode == "chatgpt" && (prov != fhruntime.ProviderResponses || (base != "" && strings.TrimRight(base, "/") != fhruntime.DefaultAPIBases[fhruntime.ProviderResponses])) {
		return fmt.Errorf("chatgpt auth requires openai-responses at api.openai.com")
	}
	if ke := fhruntime.CfgString(cfg, "api_key_env", ""); ke != "" && !envNameRe.MatchString(ke) {
		return fmt.Errorf("invalid api_key_env %q", ke)
	}
	return nil
}

func Mutate(data map[string]any) (map[string]any, int, error) {
	action, _ := data["action"].(string)
	cid, _ := data["id"].(string)
	if !cidRe.MatchString(cid) {
		return nil, 400, fmt.Errorf("invalid connection ID")
	}

	var status int = 200
	err := session.WithSettingsLock(func() error {
		s, err := session.ReadSettings()
		if err != nil {
			status = 409
			return err
		}
		active, profs := Materialize(s)
		if len(profs) > 100 {
			status = 400
			return fmt.Errorf("maximum 100 connection profiles allowed")
		}

		connsMap := map[string]any{}
		for k, p := range profs {
			entry := map[string]any{"name": p.Name, "config": p.Config}
			if len(p.Models) > 0 {
				entry["models"] = p.Models
			}
			connsMap[k] = entry
		}

		switch action {
		case "save":
			name, _ := data["name"].(string)
			name = strings.TrimSpace(name)
			if len(name) == 0 || len(name) > 80 {
				status = 400
				return fmt.Errorf("connection name must be 1-80 characters")
			}
			cfg, _ := data["config"].(map[string]any)
			if cfg == nil {
				status = 400
				return fmt.Errorf("missing config")
			}
			if err := ValidateConfig(cfg); err != nil {
				status = 400
				return err
			}
			// Isolated custom env var if custom non-current connection omits api_key_env
			if cid != "current" && fhruntime.CfgString(cfg, "api_key_env", "") == "" &&
				cfg["gateway"] == nil && fhruntime.CfgString(cfg, "provider", "") != fhruntime.ProviderCopilot &&
				fhruntime.CfgString(cfg, "auth", "") != "google" && fhruntime.CfgString(cfg, "auth", "") != "none" {
				cfg["api_key_env"] = "NOWT_CONNECTION_" + strings.ToUpper(strings.ReplaceAll(cid, "-", "_")) + "_API_KEY"
			}
			entry := map[string]any{"name": name, "config": cfg}
			if existing, ok := profs[cid]; ok && len(existing.Models) > 0 {
				entry["models"] = existing.Models
			}
			connsMap[cid] = entry
			if data["activate"] == true || cid == active {
				active = cid
				applyProfileToTopLevel(s, cfg)
			}
		case "activate":
			p, ok := profs[cid]
			if !ok {
				status = 404
				return fmt.Errorf("no such connection")
			}
			active = cid
			applyProfileToTopLevel(s, p.Config)
		case "delete":
			if cid == active {
				status = 409
				return fmt.Errorf("cannot delete the active connection")
			}
			if data["confirm"] != true {
				status = 400
				return fmt.Errorf("confirm deletion")
			}
			delete(connsMap, cid)
		case "models":
			p, ok := profs[cid]
			if !ok {
				status = 404
				return fmt.Errorf("no such connection")
			}
			entry := connsMap[cid].(map[string]any)
			if data["models"] == nil {
				delete(entry, "models")
			} else if arr, ok := data["models"].([]any); ok {
				var list []string
				for _, item := range arr {
					if str, ok := item.(string); ok && str != "" && len(str) <= 1000 && !strings.ContainsAny(str, "\r\n") {
						list = append(list, str)
					}
				}
				if len(list) > 1000 {
					status = 400
					return fmt.Errorf("too many models")
				}
				entry["models"] = list
			}
			_ = p
		default:
			status = 400
			return fmt.Errorf("unknown connection action")
		}

		s["active_connection"] = active
		s["connections"] = connsMap
		return session.WriteSettings(s)
	})
	if err != nil {
		return nil, status, err
	}
	return Overview(), 200, nil
}

func applyProfileToTopLevel(s, cfg map[string]any) {
	for _, k := range session.ConnectionSettingsKeys {
		delete(s, k)
		if v, ok := cfg[k]; ok {
			s[k] = v
		}
	}
}

func PickerConfig(cid, cwd string) map[string]any {
	s := session.LoadSettings()
	_, profs := Materialize(s)
	p, ok := profs[cid]
	if !ok {
		return session.NewConfig(cwd, true, nil)
	}
	cfg := fhruntime.CloneMap(p.Config)
	cfg["connection_id"] = cid
	cfg["workdir"] = cwd
	return cfg
}

// DiscoverModels queries the provider's /models endpoint for cfg.
func DiscoverModels(ctx context.Context, cfg map[string]any) ([]map[string]string, error) {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	cred, err := fhruntime.ResolveCredentials(ctx, cfg, store, reg, false)
	if err != nil {
		return nil, err
	}
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	base := strings.TrimRight(fhruntime.CfgString(cfg, "api_base", fhruntime.DefaultAPIBases[prov]), "/")
	client := &http.Client{Timeout: 10 * time.Second}

	if prov == fhruntime.ProviderAnthropic {
		endpoint := base + "/v1/models?limit=1000"
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/models?limit=1000"
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		req.Header.Set("anthropic-version", "2023-06-01")
		if cred.Kind == "google" || cred.Plugin != nil {
			if cred.Plugin != nil && cred.OAuthCred != nil {
				_ = cred.Plugin.ApplyAuth(req, cred.OAuthCred)
			} else {
				req.Header.Set("Authorization", "Bearer "+cred.Token)
			}
		} else if cred.Token != "" {
			req.Header.Set("x-api-key", cred.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		var body struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return nil, err
		}
		out := make([]map[string]string, 0, len(body.Data))
		for _, item := range body.Data {
			name := item.DisplayName
			if name == "" {
				name = item.ID
			}
			out = append(out, map[string]string{"slug": item.ID, "name": name})
		}
		return out, nil
	}

	return auth.ListOpenAIModels(ctx, client, cred.Token, base)
}

// DiscoveryError maps raw HTTP/network/auth errors to sanitized codes so third-party bodies never leak secrets.
func DiscoveryError(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	if auth.IsNeedLogin(err) {
		return "credentials", err.Error()
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "401") || strings.Contains(msg, "unauthorized"):
		return "unauthorized", "Authentication failed (HTTP 401)."
	case strings.Contains(msg, "403") || strings.Contains(msg, "forbidden"):
		return "forbidden", "Access denied by endpoint (HTTP 403)."
	case strings.Contains(msg, "404") || strings.Contains(msg, "not found"):
		return "unsupported", "This endpoint does not expose a model list."
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "timeout", "Timed out waiting for model list."
	case strings.Contains(msg, "http "):
		return "http", "Model list request returned an HTTP error."
	case strings.Contains(msg, "dial") || strings.Contains(msg, "connection") || strings.Contains(msg, "no such host"):
		return "network", "Could not connect to endpoint."
	default:
		return "unknown", "Could not load models from endpoint."
	}
}

var _ = url.Parse
var _ = models.Lookup
