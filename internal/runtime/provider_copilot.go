package runtime

import (
	"context"
	"encoding/json"
	"strings"
)

// CopilotProvider runs GitHub Copilot natively via auth.CopilotPlugin + Copilot Chat Completions endpoint.
type CopilotProvider struct {
	chat *ChatProvider
}

func NewCopilotProvider() *CopilotProvider {
	return &CopilotProvider{chat: NewChatProvider()}
}

func (p *CopilotProvider) Name() string           { return ProviderCopilot }
func (p *CopilotProvider) DefaultAPIBase() string { return DefaultAPIBases[ProviderCopilot] }
func (p *CopilotProvider) ImagePart() string      { return "an image_url part" }

func (p *CopilotProvider) UserMessage(parts []map[string]any) json.RawMessage {
	return p.chat.UserMessage(parts)
}

func (p *CopilotProvider) ToolResultMessage(callID, output string) json.RawMessage {
	return p.chat.ToolResultMessage(callID, output)
}

func (p *CopilotProvider) Digest(resp *Response, keepReasoning bool) ([]json.RawMessage, []ToolCall, string) {
	return p.chat.Digest(resp, keepReasoning)
}

func (p *CopilotProvider) OpenCalls(items []json.RawMessage) []string {
	return p.chat.OpenCalls(items)
}

func (p *CopilotProvider) StripImages(items []json.RawMessage) ([]json.RawMessage, bool) {
	return p.chat.StripImages(items)
}

func (p *CopilotProvider) StripReasoning(items []json.RawMessage) ([]json.RawMessage, bool) {
	return p.chat.StripReasoning(items)
}

func (p *CopilotProvider) Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	if CfgString(agent.Cfg, "gateway", "") != "" || agent.Cfg["gateway"] != nil {
		return nil, &ModelError{Status: 400, Body: "copilot does not support custom gateway", Code: "invalid_request_error", Kind: "http"}
	}
	base := strings.TrimRight(p.DefaultAPIBase(), "/")
	if cred.OAuthCred != nil && cred.OAuthCred.Extra != nil {
		if ep, ok := cred.OAuthCred.Extra["api_base"].(string); ok && ep != "" {
			base = strings.TrimRight(ep, "/")
		}
	}
	return p.chat.SendToEndpoint(ctx, agent, cred, base+"/chat/completions", map[string]string{
		"Openai-Intent": "conversation-panel",
	})
}

func (p *CopilotProvider) Close() error {
	return p.chat.Close()
}
