package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	anthropicVersion       = "2023-06-01"
	anthropicDefaultMaxTok = 128_000
	anthropicLegacyMaxTok  = 64_000
	anthropicCachePoints   = 3
)

var (
	vertexURLRe        = regexp.MustCompile(`^(https?://[^/]+/v1)/projects/([^/]+)/locations/([^/]+)/?$`)
	claudeV6PlusRe     = regexp.MustCompile(`^claude-(?:opus|sonnet|haiku|fable)-(?:[6-9]|\d{2,})(?:\b|-)`)
	noAdaptiveModels   = []string{"claude-haiku-4-5", "claude-sonnet-4-5", "claude-opus-4-5", "claude-opus-4-1", "claude-opus-4-0", "claude-sonnet-4-0", "claude-3"}
	takesSystemModels  = []string{"claude-opus-5-5", "claude-opus-5", "claude-opus-4-8", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2", "claude-fable-5-1", "claude-fable-5", "mythos"}
)

type AnthropicProvider struct {
	mu      sync.Mutex
	abortFn func()
}

func NewAnthropicProvider() *AnthropicProvider {
	return &AnthropicProvider{}
}

func (p *AnthropicProvider) Name() string           { return ProviderAnthropic }
func (p *AnthropicProvider) DefaultAPIBase() string { return DefaultAPIBases[ProviderAnthropic] }
func (p *AnthropicProvider) ImagePart() string      { return "an image block" }

func (p *AnthropicProvider) UserMessage(parts []map[string]any) json.RawMessage {
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		if part["type"] == "input_image" {
			u, _ := part["image_url"].(string)
			blocks = append(blocks, map[string]any{
				"type":   "image",
				"source": map[string]any{"type": "url", "url": u},
			})
		} else {
			txt, _ := part["text"].(string)
			blocks = append(blocks, map[string]any{
				"type": "text",
				"text": txt,
			})
		}
	}
	b, _ := json.Marshal(map[string]any{
		"role":    "user",
		"content": blocks,
	})
	return b
}

func (p *AnthropicProvider) ToolResultMessage(callID, output string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type":        "tool_result",
			"tool_use_id": callID,
			"content":     output,
		}},
	})
	return b
}

func (p *AnthropicProvider) OpenCalls(items []json.RawMessage) []string {
	var order []string
	open := map[string]bool{}
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		parts, _ := m["content"].([]any)
		for _, rawPart := range parts {
			pm, _ := rawPart.(map[string]any)
			if pm == nil {
				continue
			}
			switch pm["type"] {
			case "tool_use":
				if id, _ := pm["id"].(string); id != "" {
					if !open[id] {
						order = append(order, id)
					}
					open[id] = true
				}
			case "tool_result":
				if id, _ := pm["tool_use_id"].(string); id != "" {
					delete(open, id)
				}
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

func (p *AnthropicProvider) StripImages(items []json.RawMessage) ([]json.RawMessage, bool) {
	return (&ResponsesProvider{}).StripImages(items)
}

func (p *AnthropicProvider) StripReasoning(items []json.RawMessage) ([]json.RawMessage, bool) {
	changed := false
	var out []json.RawMessage
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			out = append(out, raw)
			continue
		}
		parts, ok := m["content"].([]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		var kept []any
		mod := false
		for _, part := range parts {
			pm, _ := part.(map[string]any)
			if pm != nil && (pm["type"] == "thinking" || pm["type"] == "redacted_thinking") {
				mod = true
				changed = true
				continue
			}
			kept = append(kept, part)
		}
		if mod {
			if len(kept) == 0 {
				continue
			}
			m["content"] = kept
			b, _ := json.Marshal(m)
			out = append(out, b)
		} else {
			out = append(out, raw)
		}
	}
	return out, changed
}

func (p *AnthropicProvider) Digest(resp *Response, keepReasoning bool) ([]json.RawMessage, []ToolCall, string) {
	var newItems []json.RawMessage
	var calls []ToolCall
	var replyParts []string
	invalid := resp.StopReason == "max_tokens" || resp.StopReason == "refusal"

	for _, raw := range resp.Output {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		parts, _ := m["content"].([]any)
		var kept []any
		for _, rawPart := range parts {
			pm, _ := rawPart.(map[string]any)
			if pm == nil {
				continue
			}
			switch pm["type"] {
			case "thinking", "redacted_thinking":
				if keepReasoning {
					kept = append(kept, pm)
				}
			case "text":
				if txt, _ := pm["text"].(string); txt != "" {
					replyParts = append(replyParts, txt)
				}
				kept = append(kept, pm)
			case "tool_use":
				kept = append(kept, pm)
				id, _ := pm["id"].(string)
				name, _ := pm["name"].(string)
				argBytes, _ := json.Marshal(pm["input"])
				tc := ToolCall{ID: id, Name: name, Arguments: string(argBytes)}
				if invalid {
					tc.Invalid = fmt.Sprintf("tool call invalid due to stop_reason=%s", resp.StopReason)
				}
				calls = append(calls, tc)
			default:
				kept = append(kept, pm)
			}
		}
		if len(kept) > 0 {
			m["content"] = kept
			b, _ := json.Marshal(m)
			newItems = append(newItems, b)
		}
	}
	return newItems, calls, strings.Join(replyParts, "")
}

func anthropicTakesSystem(model string) bool {
	low := strings.ToLower(BaseModel(model))
	if claudeV6PlusRe.MatchString(low) {
		return true
	}
	for _, m := range takesSystemModels {
		if strings.HasPrefix(low, m) || strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func anthropicNoAdaptive(model string) bool {
	low := strings.ToLower(BaseModel(model))
	for _, prefix := range noAdaptiveModels {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func (p *AnthropicProvider) prepareMessages(agent *Agent, model string) ([]map[string]any, []int) {
	prepared := OutgoingImages(agent.Items, agent.Root, ProviderAnthropic)

	// 1. sendable: drop unsigned thinking, empty redacted_thinking, empty text, empty messages
	var sendable []map[string]any
	for _, raw := range prepared {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		role, _ := m["role"].(string)
		switch c := m["content"].(type) {
		case string:
			if c == "" {
				continue
			}
			m["content"] = []any{map[string]any{"type": "text", "text": c}}
		case []any:
			var kept []any
			for _, rawPart := range c {
				pm, _ := rawPart.(map[string]any)
				if pm == nil {
					continue
				}
				switch pm["type"] {
				case "thinking":
					if sig, _ := pm["signature"].(string); sig == "" {
						continue
					}
				case "redacted_thinking":
					if d, _ := pm["data"].(string); d == "" {
						continue
					}
				case "text":
					if txt, _ := pm["text"].(string); txt == "" {
						continue
					}
				case "input_text", "output_text":
					if txt, _ := pm["text"].(string); txt != "" {
						pm["type"] = "text"
					} else {
						continue
					}
				}
				kept = append(kept, pm)
			}
			if len(kept) == 0 {
				continue
			}
			m["content"] = kept
		default:
			continue
		}
		if role == "" {
			role = "user"
			m["role"] = role
		}
		sendable = append(sendable, m)
	}

	// 2. joined_results: merge consecutive tool-result-only user messages
	var joined []map[string]any
	for _, m := range sendable {
		if len(joined) > 0 && m["role"] == "user" && joined[len(joined)-1]["role"] == "user" &&
			onlyToolResults(m) && onlyToolResults(joined[len(joined)-1]) {
			prev := joined[len(joined)-1]["content"].([]any)
			cur := m["content"].([]any)
			joined[len(joined)-1]["content"] = append(prev, cur...)
			continue
		}
		joined = append(joined, m)
	}

	// 3. system note role handling
	allowSys := anthropicTakesSystem(model)
	for i, m := range joined {
		if m["role"] == "system" {
			beforeAsst := i+1 < len(joined) && joined[i+1]["role"] == "assistant"
			atEnd := i == len(joined)-1
			if !allowSys || (!beforeAsst && !atEnd) {
				m["role"] = "user"
			}
		}
	}

	// 4. cache_points: place up to 3 explicit ephemeral breakpoints at ends of last 3 requests
	var cachePoints []int
	used := 0
	// Also count top-level cache_control as 1 when supported; place up to 3 breakpoints in messages.
	seen := map[int]bool{}
	for idx := len(agent.RequestEnds) - 1; idx >= 0 && used < anthropicCachePoints; idx-- {
		pos := agent.RequestEnds[idx] - 1
		if pos >= 0 && pos < len(joined) && !seen[pos] {
			seen[pos] = true
			if parts, ok := joined[pos]["content"].([]any); ok && len(parts) > 0 {
				if lastPart, ok := parts[len(parts)-1].(map[string]any); ok {
					lastPart["cache_control"] = map[string]any{"type": "ephemeral"}
					cachePoints = append(cachePoints, pos)
					used++
				}
			}
		}
	}
	sort.Ints(cachePoints)
	return joined, cachePoints
}

func onlyToolResults(m map[string]any) bool {
	parts, ok := m["content"].([]any)
	if !ok || len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if pm, ok := p.(map[string]any); !ok || pm["type"] != "tool_result" {
			return false
		}
	}
	return true
}

func (p *AnthropicProvider) Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	base := strings.TrimRight(CfgString(agent.Cfg, "api_base", p.DefaultAPIBase()), "/")
	rawModel := CfgString(agent.Cfg, "model", "claude-opus-5-5")
	model := DeploymentModel(rawModel, agent.Cfg)

	isVertex := cred.Kind == "google" && vertexURLRe.MatchString(base+"/")
	var endpoint string
	if isVertex {
		m := vertexURLRe.FindStringSubmatch(base + "/")
		endpoint = fmt.Sprintf("%s/projects/%s/locations/%s/publishers/anthropic/models/%s:streamRawPredict", m[1], m[2], m[3], model)
	} else {
		endpoint = base + "/v1/messages"
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/messages"
		}
	}

	msgs, cachePoints := p.prepareMessages(agent, rawModel)
	tools := make([]any, 0, len(agent.Tools))
	for _, t := range agent.Tools {
		tools = append(tools, map[string]any{
			"name":                   t["name"],
			"description":            t["description"],
			"input_schema":           t["parameters"],
			"eager_input_streaming":  true,
		})
	}

	noAdaptive := anthropicNoAdaptive(rawModel)
	maxTok := CfgInt(agent.Cfg, "max_output_tokens", 0)
	if maxTok <= 0 {
		if noAdaptive {
			maxTok = anthropicLegacyMaxTok
		} else {
			maxTok = anthropicDefaultMaxTok
		}
	}

	stream := CfgBool(agent.Cfg, "stream", true)
	body := map[string]any{
		"max_tokens":    maxTok,
		"system":        agent.Prompt,
		"messages":      msgs,
		"tools":         tools,
		"stream":        stream,
		"cache_control": map[string]any{"type": "ephemeral"},
	}
	if isVertex {
		body["anthropic_version"] = "vertex-2023-10-16"
	} else {
		body["model"] = model
	}
	if !CfgBool(agent.Cfg, "parallel_tool_calls", true) {
		body["tool_choice"] = map[string]any{"type": "auto", "disable_parallel_tool_use": true}
	}
	if !noAdaptive {
		eff := CfgString(agent.Cfg, "reasoning_effort", "high")
		if eff == "none" || eff == "off" {
			body["thinking"] = map[string]any{"type": "disabled"}
		} else {
			thinking := map[string]any{"type": "adaptive"}
			if rs := CfgString(agent.Cfg, "reasoning_summary", ""); rs != "" {
				thinking["display"] = "summarized"
			}
			body["thinking"] = thinking
			body["output_config"] = map[string]any{"effort": eff}
		}
	}

	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	traceN := agent.recordTraceRequest(rawBody, "messages", cachePoints)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", agent.UserAgent)
	req.Header.Set("anthropic-version", anthropicVersion)
	applyVendorSessionHeaders(req, endpoint, agent)
	if cred.Kind == "google" || cred.Plugin != nil {
		applyCredAuth(req, cred)
	} else if cred.Token != "" {
		req.Header.Set("x-api-key", cred.Token)
	}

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
		me := parseHTTPError(resp.StatusCode, string(b), resp.Header.Get("Retry-After"))
		agent.recordTraceHTTPError(traceN, time.Since(start).Seconds(), me)
		return nil, me
	}

	if !stream {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return nil, &ModelError{Status: 200, Body: err.Error(), Kind: "stream_interrupted"}
		}
		var obj map[string]any
		if err := json.Unmarshal(b, &obj); err != nil {
			return nil, &ModelError{Status: 200, Body: err.Error(), Kind: "json"}
		}
		outResp, err := normalizeAnthropicObject(obj)
		if err != nil {
			return nil, err
		}
		agent.UpdateRequestEnds(len(msgs))
		agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), outResp)
		return outResp, nil
	}

	watch := newStallWatch(idleTimeout, idleTimeout*4, func() { _ = resp.Body.Close() })
	defer watch.Stop()

	type blockAcc struct {
		typ       string
		id        string
		name      string
		text      strings.Builder
		thinking  strings.Builder
		signature strings.Builder
		inputJSON strings.Builder
		data      string
	}
	blocks := map[int]*blockAcc{}
	var blockOrder []int
	var stopReason string
	var respModel string
	var usage Usage
	var rawInputTok, cacheReadTok, cacheCreateTok int

	sseErr := ReadSSE(ctx, resp.Body, func(line string) {
		watch.FeedLine(line)
	}, func(ev SSEEvent) error {
		if ev.Data == "" {
			return nil
		}
		var msg map[string]any
		if json.Unmarshal([]byte(ev.Data), &msg) != nil {
			return nil
		}
		typ := jsonString(msg["type"])
		if typ == "" {
			typ = ev.Event
		}
		switch typ {
		case "error":
			return parseStreamFailure(msg)
		case "message_start":
			if mObj, ok := msg["message"].(map[string]any); ok {
				if rm := jsonString(mObj["model"]); rm != "" {
					respModel = rm
				}
				if uMap, ok := mObj["usage"].(map[string]any); ok {
					rawInputTok = int(jsonFloat(uMap["input_tokens"]))
					cacheReadTok = int(jsonFloat(uMap["cache_read_input_tokens"]))
					cacheCreateTok = int(jsonFloat(uMap["cache_creation_input_tokens"]))
					usage.OutputTokens = int(jsonFloat(uMap["output_tokens"]))
				}
			}
		case "content_block_start":
			idx := int(jsonFloat(msg["index"]))
			cb, _ := msg["content_block"].(map[string]any)
			if cb == nil {
				return nil
			}
			bType := jsonString(cb["type"])
			acc := &blockAcc{
				typ:  bType,
				id:   jsonString(cb["id"]),
				name: jsonString(cb["name"]),
				data: jsonString(cb["data"]),
			}
			blocks[idx] = acc
			blockOrder = append(blockOrder, idx)
			if bType == "thinking" {
				agent.EmitStream("response.reasoning_summary_part.added", map[string]any{})
			}
		case "content_block_delta":
			idx := int(jsonFloat(msg["index"]))
			acc := blocks[idx]
			delta, _ := msg["delta"].(map[string]any)
			if acc == nil || delta == nil {
				return nil
			}
			switch jsonString(delta["type"]) {
			case "text_delta":
				t := jsonString(delta["text"])
				acc.text.WriteString(t)
				agent.EmitStream("response.output_text.delta", map[string]any{"delta": t})
			case "thinking_delta":
				t := jsonString(delta["thinking"])
				acc.thinking.WriteString(t)
				agent.EmitStream("response.reasoning_summary_text.delta", map[string]any{"delta": t})
			case "signature_delta":
				acc.signature.WriteString(jsonString(delta["signature"]))
			case "input_json_delta":
				acc.inputJSON.WriteString(jsonString(delta["partial_json"]))
			}
		case "content_block_stop":
			idx := int(jsonFloat(msg["index"]))
			if acc := blocks[idx]; acc != nil && acc.typ == "thinking" {
				agent.EmitStream("response.reasoning_summary_part.done", map[string]any{})
			}
			agent.EmitStream("response.output_item.done", map[string]any{})
		case "message_delta":
			if d, ok := msg["delta"].(map[string]any); ok {
				if sr := jsonString(d["stop_reason"]); sr != "" {
					stopReason = sr
				}
			}
			if uMap, ok := msg["usage"].(map[string]any); ok {
				if ot := int(jsonFloat(uMap["output_tokens"])); ot > 0 {
					usage.OutputTokens = ot
				}
				if rt := int(jsonFloat(uMap["input_tokens"])); rt > 0 {
					rawInputTok = rt
				}
				if cr := int(jsonFloat(uMap["cache_read_input_tokens"])); cr > 0 {
					cacheReadTok = cr
				}
				if cc := int(jsonFloat(uMap["cache_creation_input_tokens"])); cc > 0 {
					cacheCreateTok = cc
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
	if stopReason == "" {
		return nil, &ModelError{Status: 200, Body: "Anthropic stream ended without stop_reason", Kind: "stream_interrupted"}
	}

	sort.Ints(blockOrder)
	var contentBlocks []any
	for _, idx := range blockOrder {
		acc := blocks[idx]
		switch acc.typ {
		case "text":
			contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": acc.text.String()})
		case "thinking":
			contentBlocks = append(contentBlocks, map[string]any{
				"type":      "thinking",
				"thinking":  acc.thinking.String(),
				"signature": acc.signature.String(),
			})
		case "redacted_thinking":
			contentBlocks = append(contentBlocks, map[string]any{"type": "redacted_thinking", "data": acc.data})
		case "tool_use":
			var inp map[string]any
			rawJSON := strings.TrimSpace(acc.inputJSON.String())
			if rawJSON != "" {
				_ = json.Unmarshal([]byte(rawJSON), &inp)
			}
			if inp == nil {
				inp = map[string]any{}
			}
			contentBlocks = append(contentBlocks, map[string]any{
				"type":  "tool_use",
				"id":    acc.id,
				"name":  acc.name,
				"input": inp,
			})
		}
	}

	usage.InputTokens = rawInputTok + cacheReadTok + cacheCreateTok
	usage.CachedTokens = cacheReadTok
	usage.CacheWriteTokens = cacheCreateTok

	rawMsg, _ := json.Marshal(map[string]any{
		"role":    "assistant",
		"content": contentBlocks,
	})
	status := "completed"
	incReason := ""
	var refusal any
	if stopReason == "max_tokens" || stopReason == "model_context_window_exceeded" {
		status = "incomplete"
		incReason = stopReason
	}
	if stopReason == "refusal" {
		refusal = map[string]any{"type": "refusal"}
	}

	out := &Response{
		Output:           []json.RawMessage{rawMsg},
		Usage:            usage,
		Status:           status,
		IncompleteReason: incReason,
		Refusal:          refusal,
		Model:            respModel,
		StopReason:       stopReason,
	}
	agent.UpdateRequestEnds(len(msgs))
	agent.EmitStream("response."+status, map[string]any{})
	agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), out)
	return out, nil
}

func normalizeAnthropicObject(obj map[string]any) (*Response, error) {
	if obj["type"] == "error" {
		return nil, parseStreamFailure(obj)
	}
	stopReason := jsonString(obj["stop_reason"])
	uMap, _ := obj["usage"].(map[string]any)
	var usage Usage
	if uMap != nil {
		rawIn := int(jsonFloat(uMap["input_tokens"]))
		cr := int(jsonFloat(uMap["cache_read_input_tokens"]))
		cc := int(jsonFloat(uMap["cache_creation_input_tokens"]))
		usage.InputTokens = rawIn + cr + cc
		usage.CachedTokens = cr
		usage.CacheWriteTokens = cc
		usage.OutputTokens = int(jsonFloat(uMap["output_tokens"]))
	}
	rawMsg, _ := json.Marshal(map[string]any{
		"role":    "assistant",
		"content": obj["content"],
	})
	status := "completed"
	incReason := ""
	var refusal any
	if stopReason == "max_tokens" || stopReason == "model_context_window_exceeded" {
		status = "incomplete"
		incReason = stopReason
	}
	if stopReason == "refusal" {
		refusal = map[string]any{"type": "refusal"}
	}
	return &Response{
		Raw:              obj,
		Output:           []json.RawMessage{rawMsg},
		Usage:            usage,
		Status:           status,
		IncompleteReason: incReason,
		Refusal:          refusal,
		Model:            jsonString(obj["model"]),
		StopReason:       stopReason,
	}, nil
}

func (p *AnthropicProvider) setAbort(fn func()) {
	p.mu.Lock()
	p.abortFn = fn
	p.mu.Unlock()
}

func (p *AnthropicProvider) Close() error {
	p.mu.Lock()
	fn := p.abortFn
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}
