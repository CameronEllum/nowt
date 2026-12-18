package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const TitleSystemPrompt = "Generate a concise 3 to 6 word title for a coding agent session based on the user's first message. Return ONLY the plain title with no quotes, markdown, prefix, or trailing period."

// CleanSessionTitle normalizes an LLM-generated or fallback session title to a concise single line.
func CleanSessionTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if line, _, ok := strings.Cut(s, "\n"); ok {
		s = strings.TrimSpace(line)
	}
	s = strings.TrimPrefix(s, "Title:")
	s = strings.TrimPrefix(s, "title:")
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, ".!?;:")
	s = strings.Trim(s, `"'`+"`")
	s = strings.TrimRight(s, ".!?;:")
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > 48 {
		return strings.TrimSpace(string(r[:47])) + "…"
	}
	return s
}

// FallbackSessionTitle builds a readable title directly from prompt text when an LLM title call fails.
func FallbackSessionTitle(prompt string) string {
	s := strings.Join(strings.Fields(prompt), " ")
	s = strings.Trim(s, `"'`+"`")
	r := []rune(s)
	if len(r) > 44 {
		return strings.TrimSpace(string(r[:43])) + "…"
	}
	return s
}

// GenerateSessionTitle runs a tiny single-turn no-tool LLM call to name the session.
func (a *Agent) GenerateSessionTitle(ctx context.Context, firstPrompt string) (string, error) {
	if a == nil || a.Provider == nil {
		return "", fmt.Errorf("agent/provider unavailable")
	}
	prompt := strings.Join(strings.Fields(firstPrompt), " ")
	if prompt == "" {
		return "", fmt.Errorf("empty prompt")
	}
	if r := []rune(prompt); len(r) > 500 {
		prompt = string(r[:500])
	}

	subCfg := a.CfgSnapshot()
	subCfg["mid_turn_steering"] = "off"
	subCfg["max_output_tokens"] = 48
	subCfg["reasoning_effort"] = "low"
	subCfg["stream"] = false
	if extra, ok := subCfg["request_extra"].(map[string]any); ok {
		cloned := CloneMap(extra)
		delete(cloned, "tools")
		delete(cloned, "tool_choice")
		delete(cloned, "parallel_tool_calls")
		subCfg["request_extra"] = cloned
	}

	sub := &Agent{
		Root:      a.Root,
		Cfg:       subCfg,
		Meta:      map[string]any{"turn": a.metaInt("turn"), "session_id": a.MetaValue("session_id")},
		Prompt:    TitleSystemPrompt,
		Tools:     []map[string]any{},
		Items:     []json.RawMessage{a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": prompt}})},
		Provider:  a.Provider,
		Trace:     a.Trace,
		Store:     a.Store,
		Registry:  a.Registry,
		UserAgent: a.UserAgent,
	}

	cred, err := ResolveCredentials(ctx, sub.Cfg, a.Store, a.Registry, false)
	if err != nil {
		return "", err
	}
	resp, err := a.Provider.Send(ctx, sub, cred)
	if err != nil {
		return "", err
	}
	a.Account(resp)
	_, calls, reply := a.Provider.Digest(resp, false)
	if len(calls) > 0 {
		return "", fmt.Errorf("unexpected tool call in title generation")
	}
	title := CleanSessionTitle(reply)
	if title == "" {
		return "", fmt.Errorf("empty generated title")
	}
	return title, nil
}
