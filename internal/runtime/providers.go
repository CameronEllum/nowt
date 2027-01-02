package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nowt/internal/auth"
)

const (
	ProviderResponses  = "openai-responses"
	ProviderCodex      = "openai-codex"
	ProviderChat       = "openai-chat"
	ProviderAnthropic  = "anthropic"
	ProviderCopilot    = "copilot"
	ProviderClaudeCode = "claude-code"
)

var DefaultAPIBases = map[string]string{
	ProviderResponses:  "https://api.openai.com/v1",
	ProviderCodex:      "https://chatgpt.com/backend-api/codex",
	ProviderChat:       "",
	ProviderAnthropic:  "https://api.anthropic.com",
	ProviderCopilot:    "https://api.githubcopilot.com",
	ProviderClaudeCode: "",
}

var DefaultKeyEnvs = map[string]string{
	ProviderResponses:  "OPENAI_API_KEY",
	ProviderCodex:      "",
	ProviderChat:       "OPENAI_API_KEY",
	ProviderAnthropic:  "ANTHROPIC_API_KEY",
	ProviderCopilot:    "COPILOT_GITHUB_TOKEN",
	ProviderClaudeCode: "",
}

var NonRetryableCodes = map[string]bool{
	"subscription_sharing_usage_limit_exceeded": true,
	"subscription_sharing_user_not_eligible":    true,
	"subscription_sharing_unsupported_capability": true,
	"subscription_sharing_route_not_supported":  true,
	"subscription_sharing_invalid_user":         true,
	"chatpass_v2_scope_not_authorized":          true,
	"chatpass_v2_invalid_authorization_context": true,
	"insufficient_quota":                        true,
	"quota_exceeded":                            true,
	"usage_limit_reached":                       true,
	"billing_hard_limit_reached":                true,
	"invalid_api_key":                           true,
	"authentication_error":                      true,
	"permission_error":                          true,
	"invalid_request_error":                     true,
	"context_length_exceeded":                   true,
	"model_not_found":                           true,
	"content_policy_violation":                  true,
}

var (
	editReject422PrefixRe = regexp.MustCompile(`(?i)\b(?:messages|input)(?:\[\d+\]|\.\d+)(?:\.content)?(?:\s|:|$)`)
	editReject422DetailRe = regexp.MustCompile(`(?i)\b(?:missing field|invalid type|unknown variant|unknown field)\b`)
	imageInputErrRe       = regexp.MustCompile(`(?i)input_image image_url normalization error|\binvalid_image(?:_[a-z]+)?\b|\binvalid image\b|\bimage data\b.*\b(?:invalid|valid image|decode)\b`)
	imageWordRe           = regexp.MustCompile(`(?i)\b(?:image|vision|multimodal)\b`)
	reasoningErrRe        = regexp.MustCompile(`(?i)reasoning|encrypted|thinking|signature|thought`)
	effortErrRe           = regexp.MustCompile(`(?i)\beffort\b|\breasoning_effort\b`)
	contextFullRe         = regexp.MustCompile(`(?i)context[_ ](?:length|window).*(?:exceed|limit)|exceeds.*context (?:window|length)|maximum context|prompt (?:is )?too long|input token count.*exceeds|maximum prompt length|prompt token limit exceeded|exceeded model token limit|context window exceeds|reduce the length of the messages|exceeds the available context size|exceeded the model's context size`)
	rateLimitBodyRe       = regexp.MustCompile(`(?i)rate limit|too many requests|throttl`)
	anthropicToolIDRe     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// ModelError represents an HTTP/API/stream failure from a model provider.
type ModelError struct {
	Status     int
	Body       string
	Code       string
	RetryAfter float64
	HasRetry   bool
	Kind       string // "http", "stream_failure", "stream_interrupted", "stalled"
}

func (e *ModelError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d (%s): %s", e.Status, e.Code, truncateStr(e.Body, 400))
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, truncateStr(e.Body, 400))
}

func (e *ModelError) RejectsTranscriptEdit() bool {
	if e.Status == 400 {
		return true
	}
	if e.Status == 422 {
		return editReject422PrefixRe.MatchString(e.Body) && editReject422DetailRe.MatchString(e.Body)
	}
	if e.Status == 200 && (e.Code == "validation_error" || e.Code == "invalid_request_error") {
		return strings.Contains(strings.ToLower(e.Body), "no tool call found for function call output") ||
			unpairedRegex.MatchString(e.Body)
	}
	return false
}

func (e *ModelError) IsImageError() bool {
	if (e.Status == 400 || e.Status == 422) && (imageWordRe.MatchString(e.Body) || imageInputErrRe.MatchString(e.Body)) {
		return true
	}
	return e.Status == 200 && imageInputErrRe.MatchString(e.Body)
}

func (e *ModelError) IsReasoningError() bool {
	return e.Status == 400 && reasoningErrRe.MatchString(e.Body)
}

func (e *ModelError) IsContextFull() bool {
	// FreeHand's overflow(): rate-limit / throttle bodies are never context overflow.
	if rateLimitBodyRe.MatchString(e.Body) {
		return false
	}
	return e.Code == "context_length_exceeded" || contextFullRe.MatchString(e.Body)
}

func (e *ModelError) IsEffortError() bool {
	return e.Status == 400 && effortErrRe.MatchString(e.Body)
}

// ToolCall represents a single model-issued tool invocation.
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
	Invalid   string // Non-empty when provider rejected/truncated this tool call (e.g. max_tokens/refusal)
}

// Usage captures normalized token and cost metadata from a provider response.
type Usage struct {
	InputTokens      int
	CachedTokens     int
	CacheWriteTokens int
	OutputTokens     int
	ReasoningTokens  int
	CostUSD          *float64
}

// Response is the normalized response returned by every Provider.
type Response struct {
	Raw                   map[string]any
	Output                []json.RawMessage
	Usage                 Usage
	Status                string // "completed" | "incomplete"
	IncompleteReason      string
	Refusal               any
	Model                 string
	StopReason            string
	InputTransformations  any
	Steered               []string
	ProviderContextWindow int
	ProviderContextTokens int
}

// ResolvedCred holds the active token/API key, auth kind, and optional OAuth plugin.
type ResolvedCred struct {
	Token       string
	Kind        string // "chatgpt" | "google" | "api_key" | "copilot" | "none" | "oauth:<name>"
	Plugin      auth.Plugin
	OAuthCred   *auth.Credential
}

// Provider defines the wire adapter contract for an LLM API family.
type Provider interface {
	Name() string
	DefaultAPIBase() string
	ImagePart() string
	UserMessage(parts []map[string]any) json.RawMessage
	ToolResultMessage(callID, output string) json.RawMessage
	Digest(resp *Response, keepReasoning bool) (newItems []json.RawMessage, calls []ToolCall, reply string)
	OpenCalls(items []json.RawMessage) []string
	StripImages(items []json.RawMessage) ([]json.RawMessage, bool)
	StripReasoning(items []json.RawMessage) ([]json.RawMessage, bool)
	Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error)
	Close() error
}

// GetProvider returns a new Provider instance for name.
func GetProvider(name string) (Provider, error) {
	switch name {
	case "", ProviderResponses:
		return NewResponsesProvider(), nil
	case ProviderCodex:
		return NewCodexProvider(), nil
	case ProviderChat:
		return NewChatProvider(), nil
	case ProviderAnthropic:
		return NewAnthropicProvider(), nil
	case ProviderCopilot:
		return NewCopilotProvider(), nil
	case ProviderClaudeCode:
		return NewClaudeCodeProvider(), nil
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
}

// PlanSigns reports whether ChatGPT plan OAuth should sign requests for cfg.
func PlanSigns(cfg map[string]any, store *auth.Store) bool {
	prov := CfgString(cfg, "provider", ProviderResponses)
	if prov != ProviderResponses {
		return false
	}
	authMode := CfgString(cfg, "auth", "auto")
	if authMode == "chatgpt" {
		return true
	}
	if authMode != "auto" {
		return false
	}
	base := strings.TrimRight(CfgString(cfg, "api_base", DefaultAPIBases[ProviderResponses]), "/")
	if base != DefaultAPIBases[ProviderResponses] {
		return false
	}
	customEnv := CfgString(cfg, "api_key_env", "")
	if customEnv != "" && lookupAPIKey(customEnv, store) != "" {
		return false
	}
	return store != nil && store.HasChatGPTLogin()
}

// KeyEnv returns the API key env var name to check for cfg/provider, respecting the custom-endpoint security invariant.
func KeyEnv(cfg map[string]any, provName string) string {
	if explicit := CfgString(cfg, "api_key_env", ""); explicit != "" {
		return explicit
	}
	defBase := strings.TrimRight(DefaultAPIBases[provName], "/")
	base := strings.TrimRight(CfgString(cfg, "api_base", defBase), "/")
	if defBase != "" && base == defBase {
		return DefaultKeyEnvs[provName]
	}
	return ""
}

func lookupAPIKey(envName string, store *auth.Store) string {
	if envName == "" {
		return ""
	}
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v
	}
	if store != nil {
		return store.APIKeys()[envName]
	}
	return ""
}

// ResolveCredentials resolves the credential for cfg using env vars, auth.json, and registered OAuth plugins.
func ResolveCredentials(ctx context.Context, cfg map[string]any, store *auth.Store, reg *auth.Registry, forceRefresh bool) (ResolvedCred, error) {
	if store == nil {
		store = auth.NewStore("")
	}
	if reg == nil {
		reg = auth.DefaultRegistry()
	}
	provName := CfgString(cfg, "provider", ProviderResponses)
	authMode := CfgString(cfg, "auth", "auto")

	if provName == ProviderCopilot {
		if p, ok := reg.Get("copilot"); ok {
			cred, err := p.Token(ctx, store, forceRefresh)
			if err != nil {
				return ResolvedCred{Kind: "copilot"}, err
			}
			return ResolvedCred{Token: cred.AccessToken, Kind: "copilot", Plugin: p, OAuthCred: cred}, nil
		}
		return ResolvedCred{Kind: "copilot"}, nil
	}

	if provName == ProviderCodex {
		if p, ok := reg.Get("codex"); ok {
			cred, err := p.Token(ctx, store, forceRefresh)
			if err != nil {
				return ResolvedCred{Kind: "codex", Plugin: p}, err
			}
			return ResolvedCred{Token: cred.AccessToken, Kind: "codex", Plugin: p, OAuthCred: cred}, nil
		}
		return ResolvedCred{Kind: "codex"}, &auth.NeedLoginError{Message: "not signed in with Codex; run `nowt login codex`"}
	}

	if provName == ProviderClaudeCode {
		return ResolvedCred{Kind: "claude-code"}, nil
	}

	if authMode == "none" {
		return ResolvedCred{Kind: "none"}, nil
	}

	if authMode == "google" {
		p, ok := reg.Get("google")
		if !ok {
			return ResolvedCred{Kind: "google"}, &auth.NeedLoginError{Message: auth.GoogleLoginMsg}
		}
		cred, err := p.Token(ctx, store, forceRefresh)
		if err != nil {
			return ResolvedCred{Kind: "google"}, err
		}
		return ResolvedCred{Token: cred.AccessToken, Kind: "google", Plugin: p, OAuthCred: cred}, nil
	}

	if strings.HasPrefix(authMode, "oauth:") {
		plugName := strings.TrimPrefix(authMode, "oauth:")
		p, ok := reg.Get(plugName)
		if !ok {
			return ResolvedCred{}, &auth.NeedLoginError{Message: fmt.Sprintf("OAuth plugin %q not found", plugName)}
		}
		cred, err := p.Token(ctx, store, forceRefresh)
		if err != nil {
			return ResolvedCred{Kind: authMode, Plugin: p}, err
		}
		return ResolvedCred{Token: cred.AccessToken, Kind: authMode, Plugin: p, OAuthCred: cred}, nil
	}

	// Also allow bare plugin name in authMode (for non-standard registered OAuth plugins).
	if authMode != "auto" && authMode != "chatgpt" && authMode != "api_key" {
		if p, ok := reg.Get(authMode); ok {
			cred, err := p.Token(ctx, store, forceRefresh)
			if err != nil {
				return ResolvedCred{Kind: "oauth:" + authMode, Plugin: p}, err
			}
			return ResolvedCred{Token: cred.AccessToken, Kind: "oauth:" + authMode, Plugin: p, OAuthCred: cred}, nil
		}
	}

	if PlanSigns(cfg, store) {
		p, _ := reg.Get("chatgpt")
		cred, err := p.Token(ctx, store, forceRefresh)
		if err != nil {
			return ResolvedCred{Kind: "chatgpt", Plugin: p}, err
		}
		return ResolvedCred{Token: cred.AccessToken, Kind: "chatgpt", Plugin: p, OAuthCred: cred}, nil
	}

	if authMode == "auto" || authMode == "api_key" {
		envName := KeyEnv(cfg, provName)
		if key := lookupAPIKey(envName, store); key != "" {
			return ResolvedCred{Token: key, Kind: "api_key"}, nil
		}
	}

	return ResolvedCred{Kind: "none"}, nil
}

// DeploymentModel rewrites model using cfg["accounts"] prefix routing.
func DeploymentModel(model string, cfg map[string]any) string {
	accounts, ok := cfg["accounts"].(map[string]any)
	if !ok || len(accounts) == 0 {
		return model
	}
	for prefix, acctVal := range accounts {
		acct, _ := acctVal.(string)
		if prefix != "" && acct != "" && strings.HasPrefix(model, prefix) {
			trimmed := strings.TrimRight(prefix, "-")
			rest := strings.TrimPrefix(model, prefix)
			return fmt.Sprintf("%s/%s@%s", trimmed, rest, acct)
		}
	}
	return model
}

// IterSSE reads SSE events from body, calling onEvent(eventName, dataStr).
type SSEEvent struct {
	Event string
	Data  string
}

func ReadSSE(ctx context.Context, r io.Reader, onLine func(rawLine string), onEvent func(SSEEvent) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	var eventName string
	var dataLines []string

	flush := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		ev := SSEEvent{
			Event: eventName,
			Data:  strings.Join(dataLines, "\n"),
		}
		eventName = ""
		dataLines = dataLines[:0]
		return onEvent(ev)
	}

	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSuffix(sc.Text(), "\r")
		if onLine != nil {
			onLine(line)
		}
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return flush()
}

// ConvertTranscript converts items from srcProvider format to dstProvider format via Responses as hub.
func ConvertTranscript(items []json.RawMessage, srcProvider, dstProvider string) []json.RawMessage {
	if srcProvider == dstProvider {
		return items
	}
	// Normalize codex/claude-code -> openai-responses and chat/copilot -> openai-chat
	if srcProvider == ProviderCodex || srcProvider == ProviderClaudeCode {
		srcProvider = ProviderResponses
	}
	if dstProvider == ProviderCodex || dstProvider == ProviderClaudeCode {
		dstProvider = ProviderResponses
	}
	if srcProvider == ProviderCopilot {
		srcProvider = ProviderChat
	}
	if dstProvider == ProviderCopilot {
		dstProvider = ProviderChat
	}
	if srcProvider == dstProvider {
		return items
	}
	hub := toResponsesHub(items, srcProvider)
	switch dstProvider {
	case ProviderResponses:
		return hub
	case ProviderAnthropic:
		return fromResponsesToAnthropic(hub)
	default: // openai-chat
		return fromResponsesToChat(hub)
	}
}

func toResponsesHub(items []json.RawMessage, src string) []json.RawMessage {
	if src == ProviderResponses || src == ProviderCodex || src == ProviderClaudeCode {
		var out []json.RawMessage
		for _, raw := range items {
			var m map[string]any
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			if m["type"] == "reasoning" {
				continue
			}
			out = append(out, raw)
		}
		return out
	}
	var out []json.RawMessage
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role, _ := m["role"].(string)
		switch src {
		case ProviderChat:
			switch role {
			case "user", "system":
				parts := normalizeContentToResponses(m["content"], "input_text")
				b, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": parts})
				out = append(out, b)
			case "assistant":
				if txt, ok := m["content"].(string); ok && txt != "" {
					b, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": txt}}})
					out = append(out, b)
				}
				if tcs, ok := m["tool_calls"].([]any); ok {
					for _, rawTC := range tcs {
						tc, _ := rawTC.(map[string]any)
						fn, _ := tc["function"].(map[string]any)
						b, _ := json.Marshal(map[string]any{
							"type":      "function_call",
							"call_id":   tc["id"],
							"name":      fn["name"],
							"arguments": fn["arguments"],
						})
						out = append(out, b)
					}
				}
			case "tool":
				b, _ := json.Marshal(map[string]any{
					"type":    "function_call_output",
					"call_id": m["tool_call_id"],
					"output":  m["content"],
				})
				out = append(out, b)
			}
		case ProviderAnthropic:
			parts, _ := m["content"].([]any)
			if role == "user" || role == "system" {
				var userParts []any
				for _, p := range parts {
					pm, _ := p.(map[string]any)
					if pm == nil {
						continue
					}
					switch pm["type"] {
					case "tool_result":
						if len(userParts) > 0 {
							b, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": userParts})
							out = append(out, b)
							userParts = nil
						}
						b, _ := json.Marshal(map[string]any{
							"type":    "function_call_output",
							"call_id": pm["tool_use_id"],
							"output":  anthropicToolResultToString(pm["content"]),
						})
						out = append(out, b)
					case "image":
						if srcMap, ok := pm["source"].(map[string]any); ok {
							if u, ok := srcMap["url"].(string); ok && u != "" {
								userParts = append(userParts, map[string]any{"type": "input_image", "image_url": u})
							}
						}
					default:
						if txt, _ := pm["text"].(string); txt != "" {
							userParts = append(userParts, map[string]any{"type": "input_text", "text": txt})
						}
					}
				}
				if len(userParts) > 0 {
					b, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": userParts})
					out = append(out, b)
				}
			} else if role == "assistant" {
				var textParts []any
				for _, p := range parts {
					pm, _ := p.(map[string]any)
					if pm == nil {
						continue
					}
					switch pm["type"] {
					case "text":
						if txt, _ := pm["text"].(string); txt != "" {
							textParts = append(textParts, map[string]any{"type": "output_text", "text": txt})
						}
					case "tool_use":
						if len(textParts) > 0 {
							b, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": textParts})
							out = append(out, b)
							textParts = nil
						}
						argsBytes, _ := json.Marshal(pm["input"])
						b, _ := json.Marshal(map[string]any{
							"type":      "function_call",
							"call_id":   pm["id"],
							"name":      pm["name"],
							"arguments": string(argsBytes),
						})
						out = append(out, b)
					}
				}
				if len(textParts) > 0 {
					b, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": textParts})
					out = append(out, b)
				}
			}
		}
	}
	return out
}

func fromResponsesToChat(hub []json.RawMessage) []json.RawMessage {
	var out []json.RawMessage
	for _, raw := range hub {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		role, _ := m["role"].(string)
		switch {
		case typ == "function_call":
			b, _ := json.Marshal(map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{map[string]any{
					"id":   m["call_id"],
					"type": "function",
					"function": map[string]any{
						"name":      m["name"],
						"arguments": m["arguments"],
					},
				}},
			})
			out = append(out, b)
		case typ == "function_call_output":
			b, _ := json.Marshal(map[string]any{
				"role":         "tool",
				"tool_call_id": m["call_id"],
				"content":      m["output"],
			})
			out = append(out, b)
		case role == "assistant":
			b, _ := json.Marshal(map[string]any{
				"role":    "assistant",
				"content": flattenTextContent(m["content"]),
			})
			out = append(out, b)
		default:
			parts := normalizeContentToChat(m["content"])
			b, _ := json.Marshal(map[string]any{"role": "user", "content": parts})
			out = append(out, b)
		}
	}
	return out
}

func fromResponsesToAnthropic(hub []json.RawMessage) []json.RawMessage {
	var out []json.RawMessage
	idMap := map[string]string{}
	mapID := func(id string) string {
		if v, ok := idMap[id]; ok {
			return v
		}
		if anthropicToolIDRe.MatchString(id) {
			idMap[id] = id
			return id
		}
		mapped := fmt.Sprintf("toolu_%d", len(idMap)+1)
		idMap[id] = mapped
		return mapped
	}

	for _, raw := range hub {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		role, _ := m["role"].(string)
		switch {
		case typ == "function_call":
			var inputObj map[string]any
			if argStr, _ := m["arguments"].(string); argStr != "" {
				_ = json.Unmarshal([]byte(argStr), &inputObj)
			}
			if inputObj == nil {
				inputObj = map[string]any{}
			}
			cid, _ := m["call_id"].(string)
			b, _ := json.Marshal(map[string]any{
				"role": "assistant",
				"content": []any{map[string]any{
					"type":  "tool_use",
					"id":    mapID(cid),
					"name":  m["name"],
					"input": inputObj,
				}},
			})
			out = append(out, b)
		case typ == "function_call_output":
			cid, _ := m["call_id"].(string)
			b, _ := json.Marshal(map[string]any{
				"role": "user",
				"content": []any{map[string]any{
					"type":        "tool_result",
					"tool_use_id": mapID(cid),
					"content":     m["output"],
				}},
			})
			out = append(out, b)
		case role == "assistant":
			b, _ := json.Marshal(map[string]any{
				"role": "assistant",
				"content": []any{map[string]any{
					"type": "text",
					"text": flattenTextContent(m["content"]),
				}},
			})
			out = append(out, b)
		default:
			var blocks []any
			if parts, ok := m["content"].([]any); ok {
				for _, p := range parts {
					pm, _ := p.(map[string]any)
					if pm == nil {
						continue
					}
					if pm["type"] == "input_image" {
						if u, _ := pm["image_url"].(string); u != "" {
							blocks = append(blocks, map[string]any{
								"type":   "image",
								"source": map[string]any{"type": "url", "url": u},
							})
						}
					} else if txt, _ := pm["text"].(string); txt != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": txt})
					}
				}
			} else if s, ok := m["content"].(string); ok {
				blocks = append(blocks, map[string]any{"type": "text", "text": s})
			}
			b, _ := json.Marshal(map[string]any{"role": "user", "content": blocks})
			out = append(out, b)
		}
	}
	return out
}

func normalizeContentToResponses(c any, textType string) []any {
	switch v := c.(type) {
	case string:
		return []any{map[string]any{"type": textType, "text": v}}
	case []any:
		var out []any
		for _, p := range v {
			pm, _ := p.(map[string]any)
			if pm == nil {
				continue
			}
			switch pm["type"] {
			case "image_url":
				u := ""
				if iu, ok := pm["image_url"].(map[string]any); ok {
					u, _ = iu["url"].(string)
				} else if s, ok := pm["image_url"].(string); ok {
					u = s
				}
				if u != "" {
					out = append(out, map[string]any{"type": "input_image", "image_url": u})
				}
			default:
				if txt, _ := pm["text"].(string); txt != "" {
					out = append(out, map[string]any{"type": textType, "text": txt})
				}
			}
		}
		return out
	}
	return nil
}

func normalizeContentToChat(c any) []any {
	switch v := c.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": v}}
	case []any:
		var out []any
		for _, p := range v {
			pm, _ := p.(map[string]any)
			if pm == nil {
				continue
			}
			if pm["type"] == "input_image" {
				if u, _ := pm["image_url"].(string); u != "" {
					out = append(out, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}})
				}
			} else if txt, _ := pm["text"].(string); txt != "" {
				out = append(out, map[string]any{"type": "text", "text": txt})
			}
		}
		return out
	}
	return nil
}

func flattenTextContent(c any) string {
	switch v := c.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, p := range v {
			if pm, ok := p.(map[string]any); ok {
				if txt, ok := pm["text"].(string); ok {
					b.WriteString(txt)
				}
			}
		}
		return b.String()
	}
	return ""
}

func anthropicToolResultToString(c any) string {
	if s, ok := c.(string); ok {
		return s
	}
	if arr, ok := c.([]any); ok {
		var parts []string
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if txt, _ := m["text"].(string); txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	b, _ := json.Marshal(c)
	return string(b)
}

func applyCredAuth(req *http.Request, cred ResolvedCred) {
	if cred.Plugin != nil && cred.OAuthCred != nil {
		_ = cred.Plugin.ApplyAuth(req, cred.OAuthCred)
		return
	}
	if cred.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cred.Token)
	}
}

func applyVendorSessionHeaders(req *http.Request, endpoint string, agent *Agent) {
	if req == nil || agent == nil {
		return
	}
	sid, _ := agent.MetaValue("session_id").(string)
	if sid == "" && agent.Root != "" {
		sid = filepath.Base(agent.Root)
	}
	u, _ := url.Parse(endpoint)
	host := strings.ToLower(u.Hostname())
	if sid != "" {
		if host == "opencode.ai" || strings.HasSuffix(host, ".opencode.ai") {
			req.Header.Set("x-opencode-session", sid)
		}
		if strings.Contains(host, "openrouter.ai") {
			req.Header.Set("x-session-id", sid)
		}
	}
	if hdrs, ok := agent.Cfg["headers"].(map[string]any); ok {
		for k, v := range hdrs {
			if s, ok := v.(string); ok && k != "" && s != "" {
				req.Header.Set(k, s)
			}
		}
	}
}

func isLoopbackHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1" || h == "0.0.0.0"
}

func newHTTPClientForURL(rawURL string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if isLoopbackHost(rawURL) {
		tr.Proxy = nil
	}
	return &http.Client{Transport: tr}
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
