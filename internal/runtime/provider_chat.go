package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

type ChatProvider struct {
	mu      sync.Mutex
	abortFn func()
}

func NewChatProvider() *ChatProvider {
	return &ChatProvider{}
}

func (p *ChatProvider) Name() string           { return ProviderChat }
func (p *ChatProvider) DefaultAPIBase() string { return "" }
func (p *ChatProvider) ImagePart() string      { return "an image_url part" }

func (p *ChatProvider) UserMessage(parts []map[string]any) json.RawMessage {
	converted := make([]any, 0, len(parts))
	for _, part := range parts {
		if part["type"] == "input_image" {
			u, _ := part["image_url"].(string)
			converted = append(converted, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": u},
			})
		} else {
			txt, _ := part["text"].(string)
			converted = append(converted, map[string]any{
				"type": "text",
				"text": txt,
			})
		}
	}
	b, _ := json.Marshal(map[string]any{
		"role":    "user",
		"content": converted,
	})
	return b
}

func (p *ChatProvider) ToolResultMessage(callID, output string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"role":         "tool",
		"tool_call_id": callID,
		"content":      output,
	})
	return b
}

func (p *ChatProvider) OpenCalls(items []json.RawMessage) []string {
	var order []string
	open := map[string]bool{}
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "assistant":
			if tcs, ok := m["tool_calls"].([]any); ok {
				for _, rawTC := range tcs {
					if tc, ok := rawTC.(map[string]any); ok {
						if id, _ := tc["id"].(string); id != "" {
							if !open[id] {
								order = append(order, id)
							}
							open[id] = true
						}
					}
				}
			}
		case "tool":
			if id, _ := m["tool_call_id"].(string); id != "" {
				delete(open, id)
			}
		}
	}
	var out []string
	for _, id := range order {
		if open[id] {
			out = append(out, id)
		}
	}
	return out
}

func (p *ChatProvider) StripImages(items []json.RawMessage) ([]json.RawMessage, bool) {
	return (&ResponsesProvider{}).StripImages(items)
}

func (p *ChatProvider) StripReasoning(items []json.RawMessage) ([]json.RawMessage, bool) {
	changed := false
	out := make([]json.RawMessage, len(items))
	for i, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			out[i] = raw
			continue
		}
		mod := false
		for _, k := range []string{"reasoning", "reasoning_content", "reasoning_details"} {
			if _, ok := m[k]; ok {
				delete(m, k)
				mod = true
				changed = true
			}
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			for _, rawTC := range tcs {
				if tc, ok := rawTC.(map[string]any); ok {
					if _, hasExtra := tc["extra_content"]; hasExtra {
						delete(tc, "extra_content")
						mod = true
						changed = true
					}
				}
			}
		}
		if mod {
			b, _ := json.Marshal(m)
			out[i] = b
		} else {
			out[i] = raw
		}
	}
	return out, changed
}

func (p *ChatProvider) Digest(resp *Response, keepReasoning bool) ([]json.RawMessage, []ToolCall, string) {
	var newItems []json.RawMessage
	var calls []ToolCall
	var replyParts []string
	for _, raw := range resp.Output {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if !keepReasoning {
			delete(m, "reasoning")
			delete(m, "reasoning_content")
			delete(m, "reasoning_details")
		}
		b, _ := json.Marshal(m)
		newItems = append(newItems, b)
		if txt, _ := m["content"].(string); txt != "" {
			replyParts = append(replyParts, txt)
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			for _, rawTC := range tcs {
				tc, _ := rawTC.(map[string]any)
				if tc == nil {
					continue
				}
				fn, _ := tc["function"].(map[string]any)
				id, _ := tc["id"].(string)
				name, _ := fn["name"].(string)
				args, _ := fn["arguments"].(string)
				calls = append(calls, ToolCall{ID: id, Name: name, Arguments: args})
			}
		}
	}
	return newItems, calls, strings.Join(replyParts, "")
}

func (p *ChatProvider) Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	base := strings.TrimRight(CfgString(agent.Cfg, "api_base", ""), "/")
	if base == "" {
		return nil, &ModelError{Status: 400, Body: "openai-chat requires api_base to be configured", Code: "invalid_request_error", Kind: "http"}
	}
	return p.SendToEndpoint(ctx, agent, cred, base+"/chat/completions", nil)
}

func (p *ChatProvider) SendToEndpoint(ctx context.Context, agent *Agent, cred ResolvedCred, endpoint string, extraHeaders map[string]string) (*Response, error) {
	bodyMap := p.buildRequestBody(agent, endpoint)
	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}

	traceN := agent.recordTraceRequest(rawBody, "messages", nil)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", agent.UserAgent)
	u, _ := url.Parse(endpoint)
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "openrouter.ai") {
		if sid, _ := agent.Meta["session_id"].(string); sid != "" {
			req.Header.Set("x-session-id", sid)
		}
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	applyCredAuth(req, cred)

	client := newHTTPClientForURL(endpoint)
	idleTimeout := time.Duration(CfgInt(agent.Cfg, "stream_idle_timeout_ms", 300_000)) * time.Millisecond
	if idleTimeout <= 0 {
		idleTimeout = 300 * time.Second
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		agent.recordTraceError(traceN, time.Since(start).Seconds(), err)
		return nil, err
	}
	defer resp.Body.Close()
	agent.MarkResponseStarted()

	p.setAbort(func() { _ = resp.Body.Close() })
	defer p.setAbort(nil)

	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		bodyStr := string(b)
		if resp.StatusCode == 400 && strings.Contains(bodyStr, "stream_options") && !agent.NoStreamOptions {
			agent.NoStreamOptions = true
			return p.SendToEndpoint(ctx, agent, cred, endpoint, extraHeaders)
		}
		me := parseHTTPError(resp.StatusCode, bodyStr, resp.Header.Get("Retry-After"))
		agent.recordTraceHTTPError(traceN, time.Since(start).Seconds(), me)
		return nil, me
	}

	isStream, _ := bodyMap["stream"].(bool)
	if !isStream {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return nil, &ModelError{Status: 200, Body: err.Error(), Kind: "stream_interrupted"}
		}
		var obj map[string]any
		if err := json.Unmarshal(b, &obj); err != nil {
			return nil, &ModelError{Status: 200, Body: "invalid JSON response: " + err.Error(), Kind: "json"}
		}
		outResp, err := normalizeChatCompletionObject(obj)
		if err != nil {
			return nil, err
		}
		agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), outResp)
		return outResp, nil
	}

	// Streamed Chat Completions SSE
	watch := newStallWatch(idleTimeout, idleTimeout*4, func() { _ = resp.Body.Close() })
	defer watch.Stop()

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	reasoningField := ""
	reasoningStarted := false
	var reasoningDetails []map[string]any
	toolCalls := map[int]map[string]any{}
	var finishReason string
	var refusal any
	var usage Usage
	var respModel string

	sseErr := ReadSSE(ctx, resp.Body, func(line string) {
		watch.FeedLine(line)
	}, func(ev SSEEvent) error {
		if ev.Data == "" || ev.Data == "[DONE]" {
			return nil
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(ev.Data), &chunk) != nil {
			return nil
		}
		if errObj, ok := chunk["error"].(map[string]any); ok && errObj != nil {
			return parseStreamFailure(chunk)
		}
		if m := jsonString(chunk["model"]); m != "" {
			respModel = m
		}
		if uMap, ok := chunk["usage"].(map[string]any); ok && uMap != nil {
			usage = parseCommonUsage(uMap)
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			return nil
		}
		c0, _ := choices[0].(map[string]any)
		if c0 == nil {
			return nil
		}
		if fr := jsonString(c0["finish_reason"]); fr != "" {
			finishReason = fr
		}
		delta, _ := c0["delta"].(map[string]any)
		if delta == nil {
			return nil
		}
		if rf := delta["refusal"]; rf != nil {
			refusal = rf
		}
		for _, rKey := range []string{"reasoning_content", "reasoning"} {
			if rDelta, _ := delta[rKey].(string); rDelta != "" {
				if reasoningField == "" {
					reasoningField = rKey
				}
				if !reasoningStarted {
					reasoningStarted = true
					agent.EmitStream("response.reasoning_summary_part.added", map[string]any{})
				}
				reasoningBuf.WriteString(rDelta)
				agent.EmitStream("response.reasoning_summary_text.delta", map[string]any{"delta": rDelta})
			}
		}
		if rdArr, ok := delta["reasoning_details"].([]any); ok {
			for _, rawRD := range rdArr {
				if rd, ok := rawRD.(map[string]any); ok {
					reasoningDetails = append(reasoningDetails, rd)
				}
			}
		}
		if txt, _ := delta["content"].(string); txt != "" {
			if reasoningStarted {
				reasoningStarted = false
				agent.EmitStream("response.reasoning_summary_part.done", map[string]any{})
			}
			contentBuf.WriteString(txt)
			agent.EmitStream("response.output_text.delta", map[string]any{"delta": txt})
		}
		if tcArr, ok := delta["tool_calls"].([]any); ok {
			for _, rawTC := range tcArr {
				tcDelta, _ := rawTC.(map[string]any)
				if tcDelta == nil {
					continue
				}
				idx := int(jsonFloat(tcDelta["index"]))
				cur := toolCalls[idx]
				if cur == nil {
					cur = map[string]any{
						"id":       "",
						"type":     "function",
						"function": map[string]any{"name": "", "arguments": ""},
					}
					toolCalls[idx] = cur
				}
				if id := jsonString(tcDelta["id"]); id != "" {
					cur["id"] = id
				}
				if ec, ok := tcDelta["extra_content"]; ok {
					cur["extra_content"] = ec
				}
				if fnDelta, ok := tcDelta["function"].(map[string]any); ok {
					curFn := cur["function"].(map[string]any)
					if n := jsonString(fnDelta["name"]); n != "" {
						curFn["name"] = curFn["name"].(string) + n
					}
					if a := jsonString(fnDelta["arguments"]); a != "" {
						curFn["arguments"] = curFn["arguments"].(string) + a
					}
				}
			}
		}
		return nil
	})

	if watch.Stalled() {
		return nil, &ModelError{Status: 504, Body: "stream stalled without response data", Kind: "stalled"}
	}
	if sseErr != nil {
		if me, ok := sseErr.(*ModelError); ok {
			return nil, me
		}
		return nil, &ModelError{Status: 200, Body: sseErr.Error(), Kind: "stream_interrupted"}
	}
	if reasoningStarted {
		agent.EmitStream("response.reasoning_summary_part.done", map[string]any{})
	}
	if finishReason == "" && contentBuf.Len() == 0 && len(toolCalls) == 0 && reasoningBuf.Len() == 0 {
		return nil, &ModelError{Status: 200, Body: "stream ended without any completion data", Kind: "stream_interrupted"}
	}

	msgObj := map[string]any{
		"role":    "assistant",
		"content": contentBuf.String(),
	}
	if reasoningBuf.Len() > 0 {
		if reasoningField == "" {
			reasoningField = "reasoning_content"
		}
		msgObj[reasoningField] = reasoningBuf.String()
	}
	if len(reasoningDetails) > 0 {
		msgObj["reasoning_details"] = reasoningDetails
	}
	if len(toolCalls) > 0 {
		idxs := make([]int, 0, len(toolCalls))
		for k := range toolCalls {
			idxs = append(idxs, k)
		}
		sort.Ints(idxs)
		tcs := make([]any, 0, len(idxs))
		for _, idx := range idxs {
			tcs = append(tcs, toolCalls[idx])
		}
		msgObj["tool_calls"] = tcs
	}
	rawMsg, _ := json.Marshal(msgObj)
	status := "completed"
	incReason := ""
	if finishReason == "length" {
		status = "incomplete"
		incReason = "max_output_tokens"
	}
	if finishReason == "content_filter" && refusal == nil {
		refusal = map[string]any{"type": "content_filter"}
	}
	out := &Response{
		Output:           []json.RawMessage{rawMsg},
		Usage:            usage,
		Status:           status,
		IncompleteReason: incReason,
		Refusal:          refusal,
		Model:            respModel,
	}
	agent.EmitStream("response."+status, map[string]any{})
	agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), out)
	return out, nil
}

func (p *ChatProvider) buildRequestBody(agent *Agent, endpoint string) map[string]any {
	u, _ := url.Parse(endpoint)
	host := strings.ToLower(u.Hostname())
	rawModel := CfgString(agent.Cfg, "model", "")
	model := DeploymentModel(rawModel, agent.Cfg)
	lowModel := strings.ToLower(BaseModel(rawModel))
	isMistral := strings.HasSuffix(host, "mistral.ai") ||
		strings.HasPrefix(lowModel, "mistral") ||
		strings.HasPrefix(lowModel, "codestral") ||
		strings.HasPrefix(lowModel, "devstral") ||
		strings.HasPrefix(lowModel, "ministral") ||
		strings.HasPrefix(lowModel, "pixtral")

	prepared := OutgoingImages(agent.Items, agent.Root, ProviderChat)
	sendReason, fillEmpty := chatSendsReasoning(agent.Cfg, host, prepared)

	msgs := []any{map[string]any{"role": "system", "content": agent.Prompt}}
	mistralIDs := map[string]string{}
	mapMistralID := func(id string) string {
		if v, ok := mistralIDs[id]; ok {
			return v
		}
		sum := sha256.Sum256([]byte(id))
		short := hex.EncodeToString(sum[:])[:9]
		mistralIDs[id] = short
		return short
	}

	prevRole := "system"
	for _, raw := range prepared {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role, _ := m["role"].(string)
		if role == "assistant" {
			if m["content"] == nil {
				m["content"] = ""
			}
			hasContent := jsonString(m["content"]) != ""
			tcs, _ := m["tool_calls"].([]any)
			hasReason := sendReason && (jsonString(m["reasoning_content"]) != "" || jsonString(m["reasoning"]) != "" || m["reasoning_details"] != nil)
			if !hasContent && len(tcs) == 0 && !hasReason {
				continue
			}
			if !sendReason {
				delete(m, "reasoning")
				delete(m, "reasoning_content")
				delete(m, "reasoning_details")
			} else if fillEmpty && len(tcs) > 0 && m["reasoning_content"] == nil && m["reasoning"] == nil {
				m["reasoning_content"] = ""
			}
			if isMistral && len(tcs) > 0 {
				for _, rawTC := range tcs {
					if tc, ok := rawTC.(map[string]any); ok {
						if id, _ := tc["id"].(string); id != "" {
							tc["id"] = mapMistralID(id)
						}
					}
				}
			}
		} else if role == "tool" {
			if isMistral {
				if id, _ := m["tool_call_id"].(string); id != "" {
					m["tool_call_id"] = mapMistralID(id)
				}
			}
		} else {
			if parts, ok := m["content"].([]any); ok {
				for _, part := range parts {
					if pm, ok := part.(map[string]any); ok {
						if pm["type"] == "input_text" || pm["type"] == "output_text" {
							pm["type"] = "text"
						} else if pm["type"] == "input_image" {
							uStr, _ := pm["image_url"].(string)
							pm["type"] = "image_url"
							pm["image_url"] = map[string]any{"url": uStr}
						}
					}
				}
			}
		}
		if isMistral && prevRole == "tool" && role == "user" {
			msgs = append(msgs, map[string]any{"role": "assistant", "content": "Done."})
		}
		msgs = append(msgs, m)
		prevRole = role
	}

	// OpenRouter Anthropic prompt caching breakpoints
	if strings.Contains(host, "openrouter.ai") && (strings.HasPrefix(strings.ToLower(rawModel), "anthropic/") || strings.HasPrefix(lowModel, "claude-")) {
		if sys, ok := msgs[0].(map[string]any); ok {
			sys["content"] = []any{map[string]any{"type": "text", "text": agent.Prompt, "cache_control": map[string]any{"type": "ephemeral"}}}
		}
		if len(msgs) > 1 {
			if last, ok := msgs[len(msgs)-1].(map[string]any); ok {
				if parts, ok := last["content"].([]any); ok && len(parts) > 0 {
					if pm, ok := parts[len(parts)-1].(map[string]any); ok {
						pm["cache_control"] = map[string]any{"type": "ephemeral"}
					}
				} else if s, ok := last["content"].(string); ok {
					last["content"] = []any{map[string]any{"type": "text", "text": s, "cache_control": map[string]any{"type": "ephemeral"}}}
				}
			}
		}
	}

	tools := make([]any, 0, len(agent.Tools))
	for _, t := range agent.Tools {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t["name"],
				"description": t["description"],
				"parameters":  t["parameters"],
			},
		})
	}

	stream := CfgBool(agent.Cfg, "stream", true)
	body := map[string]any{
		"model":    model,
		"messages": msgs,
		"tools":    tools,
		"stream":   stream,
	}
	if !CfgBool(agent.Cfg, "parallel_tool_calls", true) {
		body["parallel_tool_calls"] = false
	}
	if stream && !agent.NoStreamOptions {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if mot := CfgInt(agent.Cfg, "max_output_tokens", 0); mot > 0 {
		if strings.HasPrefix(lowModel, "o1") || strings.HasPrefix(lowModel, "o3") || strings.HasPrefix(lowModel, "o4") ||
			strings.HasPrefix(lowModel, "gpt-5") || strings.HasPrefix(lowModel, "gpt-6") {
			body["max_completion_tokens"] = mot
		} else {
			body["max_tokens"] = mot
		}
	}

	for k, v := range chatEffortParams(host, lowModel, CfgString(agent.Cfg, "reasoning_effort", "high")) {
		body[k] = v
	}
	if extra, ok := agent.Cfg["request_extra"].(map[string]any); ok {
		for k, v := range extra {
			body[k] = v
		}
	}
	return body
}

func chatSendsReasoning(cfg map[string]any, host string, items []json.RawMessage) (send bool, fillEmpty bool) {
	switch cfg["send_reasoning"] {
	case true, "true":
		return true, strings.Contains(host, "deepseek") || strings.Contains(host, "moonshot") || strings.Contains(host, "bigmodel") || strings.Contains(host, "z.ai")
	case false, "false":
		return false, false
	}
	if strings.Contains(host, "deepseek") || strings.Contains(host, "moonshot") || strings.Contains(host, "z.ai") ||
		strings.Contains(host, "bigmodel") || strings.Contains(host, "minimax") || strings.Contains(host, "dashscope") ||
		strings.Contains(host, "aliyuncs") || strings.Contains(host, "qwencloud") || strings.Contains(host, "openrouter") {
		fill := strings.Contains(host, "deepseek") || strings.Contains(host, "moonshot") || strings.Contains(host, "z.ai") || strings.Contains(host, "bigmodel")
		return true, fill
	}
	for _, raw := range items {
		if bytes.Contains(raw, []byte(`"reasoning_details"`)) {
			return true, false
		}
	}
	return false, false
}

func chatEffortParams(host, lowModel, eff string) map[string]any {
	off := eff == "none" || eff == "off"
	out := map[string]any{}
	switch {
	case strings.Contains(host, "openrouter.ai"):
		if off {
			out["reasoning"] = map[string]any{"effort": "none"}
		} else {
			out["reasoning"] = map[string]any{"effort": eff}
		}
	case strings.HasSuffix(host, "mistral.ai") && strings.HasPrefix(lowModel, "deepseek-v4"):
		if off {
			out["reasoning_effort"] = "none"
		} else {
			out["reasoning_effort"] = eff
		}
	case strings.Contains(host, "deepseek.com") || strings.HasPrefix(lowModel, "deepseek-reasoner") || strings.HasPrefix(lowModel, "deepseek-v3.2") || strings.HasPrefix(lowModel, "deepseek-v4"):
		if off {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			out["thinking"] = map[string]any{"type": "enabled"}
			if strings.HasPrefix(lowModel, "deepseek-v4") || strings.HasPrefix(lowModel, "deepseek-flash") {
				out["reasoning_effort"] = eff
			}
		}
	case strings.HasPrefix(lowModel, "kimi-k3"):
		if !off {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "kimi-k2.7"):
		if !off {
			out["thinking"] = map[string]any{"type": "enabled"}
		}
	case strings.HasPrefix(lowModel, "kimi-k2.5") || strings.HasPrefix(lowModel, "kimi-k2.6"):
		if off {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			out["thinking"] = map[string]any{"type": "enabled"}
		}
	case strings.HasPrefix(lowModel, "glm-5.3") || strings.HasPrefix(lowModel, "glm-5.2"):
		out["thinking"] = map[string]any{"type": "enabled"}
		if !off {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "glm-"):
		if off {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			out["thinking"] = map[string]any{"type": "enabled"}
		}
	case strings.HasPrefix(lowModel, "minimax-m4") && strings.Contains(host, "minimax"):
		if !off {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "minimax-m3.1"):
		if !off {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "minimax-m3"):
		if off {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			out["thinking"] = map[string]any{"type": "adaptive"}
		}
	case strings.Contains(host, "aliyuncs.com") || strings.Contains(host, "qwencloud.com"):
		out["enable_thinking"] = !off
		if !off && (strings.HasPrefix(lowModel, "qwen3.8") || strings.HasPrefix(lowModel, "qwen4")) {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "mistral-large-4"):
		if !off {
			out["reasoning_effort"] = eff
		}
	case strings.HasPrefix(lowModel, "mistral-medium-"):
		if off {
			out["reasoning_effort"] = "none"
		} else {
			out["reasoning_effort"] = eff
		}
	case strings.Contains(host, "groq.com") && strings.HasPrefix(lowModel, "qwen3"):
		if off {
			out["reasoning_effort"] = "none"
		} else {
			out["reasoning_effort"] = eff
		}
	case strings.Contains(host, "generativelanguage.googleapis.com"):
		if !off {
			out["reasoning_effort"] = eff
		}
	default:
		if !off {
			out["reasoning_effort"] = eff
		}
	}
	return out
}

func normalizeChatCompletionObject(obj map[string]any) (*Response, error) {
	if obj["error"] != nil {
		return nil, parseStreamFailure(obj)
	}
	resp := &Response{
		Raw:   obj,
		Model: jsonString(obj["model"]),
	}
	if uMap, ok := obj["usage"].(map[string]any); ok {
		resp.Usage = parseCommonUsage(uMap)
	}
	choices, _ := obj["choices"].([]any)
	resp.Status = "completed"
	if len(choices) > 0 {
		c0, _ := choices[0].(map[string]any)
		if c0 != nil {
			fr := jsonString(c0["finish_reason"])
			if fr == "length" {
				resp.Status = "incomplete"
				resp.IncompleteReason = "max_output_tokens"
			}
			if msg, ok := c0["message"].(map[string]any); ok {
				if msg["refusal"] != nil {
					resp.Refusal = msg["refusal"]
				} else if fr == "content_filter" {
					resp.Refusal = map[string]any{"type": "content_filter"}
				}
				b, _ := json.Marshal(msg)
				resp.Output = []json.RawMessage{b}
			}
		}
	}
	return resp, nil
}

func (p *ChatProvider) setAbort(fn func()) {
	p.mu.Lock()
	p.abortFn = fn
	p.mu.Unlock()
}

func (p *ChatProvider) Close() error {
	p.mu.Lock()
	fn := p.abortFn
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}
