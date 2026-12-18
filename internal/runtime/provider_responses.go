package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"nowt/internal/auth"
)

var gpt6FamilyRe = regexp.MustCompile(`^gpt-(?:[6-9]|\d{2,})(?:[.\-]|$)`)

type ResponsesProvider struct {
	mu          sync.Mutex
	wsConn      *websocket.Conn
	abortFn     func()
	name        string
	defaultBase string
	noWS        bool
}

func NewResponsesProvider() *ResponsesProvider {
	return &ResponsesProvider{
		name:        ProviderResponses,
		defaultBase: DefaultAPIBases[ProviderResponses],
	}
}

type CodexProvider struct {
	*ResponsesProvider
}

func NewCodexProvider() *CodexProvider {
	return &CodexProvider{
		ResponsesProvider: &ResponsesProvider{
			name:        ProviderCodex,
			defaultBase: DefaultAPIBases[ProviderCodex],
			noWS:        true,
		},
	}
}

func (p *ResponsesProvider) Name() string {
	if p.name != "" {
		return p.name
	}
	return ProviderResponses
}

func (p *ResponsesProvider) DefaultAPIBase() string {
	if p.defaultBase != "" {
		return p.defaultBase
	}
	return DefaultAPIBases[ProviderResponses]
}

func (p *ResponsesProvider) ImagePart() string { return "an input_image part" }

func (p *ResponsesProvider) UserMessage(parts []map[string]any) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"type":    "message",
		"role":    "user",
		"content": parts,
	})
	return b
}

func (p *ResponsesProvider) ToolResultMessage(callID, output string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"type":    "function_call_output",
		"call_id": callID,
		"output":  output,
	})
	return b
}

func (p *ResponsesProvider) OpenCalls(items []json.RawMessage) []string {
	var order []string
	open := map[string]bool{}
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		cid, _ := m["call_id"].(string)
		if cid == "" {
			continue
		}
		if typ == "function_call" {
			if !open[cid] {
				order = append(order, cid)
			}
			open[cid] = true
		} else if typ == "function_call_output" {
			delete(open, cid)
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

func (p *ResponsesProvider) StripImages(items []json.RawMessage) ([]json.RawMessage, bool) {
	changed := false
	out := make([]json.RawMessage, len(items))
	for i, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			out[i] = raw
			continue
		}
		parts, ok := m["content"].([]any)
		if !ok {
			out[i] = raw
			continue
		}
		var kept []any
		itemMod := false
		for _, part := range parts {
			pm, ok := part.(map[string]any)
			if ok && (pm["type"] == "input_image" || pm["type"] == "image_url" || pm["type"] == "image") {
				itemMod = true
				changed = true
				continue
			}
			kept = append(kept, part)
		}
		if itemMod {
			if len(kept) == 0 {
				kept = []any{map[string]any{"type": "input_text", "text": "[image removed]"}}
			}
			m["content"] = kept
			b, _ := json.Marshal(m)
			out[i] = b
			continue
		}
		out[i] = raw
	}
	return out, changed
}

func (p *ResponsesProvider) StripReasoning(items []json.RawMessage) ([]json.RawMessage, bool) {
	var out []json.RawMessage
	changed := false
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m["type"] == "reasoning" {
			changed = true
			continue
		}
		out = append(out, raw)
	}
	return out, changed
}

func (p *ResponsesProvider) Digest(resp *Response, keepReasoning bool) ([]json.RawMessage, []ToolCall, string) {
	var newItems []json.RawMessage
	var calls []ToolCall
	var replyParts []string
	for _, raw := range resp.Output {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		switch typ {
		case "reasoning":
			if keepReasoning {
				newItems = append(newItems, raw)
			}
		case "function_call":
			newItems = append(newItems, raw)
			cid, _ := m["call_id"].(string)
			name, _ := m["name"].(string)
			args, _ := m["arguments"].(string)
			calls = append(calls, ToolCall{ID: cid, Name: name, Arguments: args})
		case "message":
			newItems = append(newItems, raw)
			if parts, ok := m["content"].([]any); ok {
				for _, part := range parts {
					pm, _ := part.(map[string]any)
					if pm != nil && (pm["type"] == "output_text" || pm["type"] == "text") {
						if txt, _ := pm["text"].(string); txt != "" {
							replyParts = append(replyParts, txt)
						}
					}
				}
			}
		default:
			newItems = append(newItems, raw)
		}
	}
	return newItems, calls, strings.Join(replyParts, "")
}

func (p *ResponsesProvider) Steerable(agent *Agent) bool {
	if p.noWS || agent == nil || !agent.Steerable || agent.WSOff {
		return false
	}
	mode := agent.Cfg["mid_turn_steering"]
	if mode == false || mode == "off" {
		return false
	}
	if mode == true || mode == "on" {
		return true
	}
	base := strings.TrimRight(CfgString(agent.Cfg, "api_base", p.DefaultAPIBase()), "/")
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	model := BaseModel(CfgString(agent.Cfg, "model", ""))
	return host == "api.openai.com" && gpt6FamilyRe.MatchString(model)
}

func (p *ResponsesProvider) buildRequestBody(agent *Agent, cred ResolvedCred) map[string]any {
	prepared := OutgoingImages(agent.Items, agent.Root, ProviderResponses)
	var input []any
	for _, raw := range prepared {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		if typ == "reasoning" {
			if enc, _ := m["encrypted_content"].(string); enc == "" {
				continue
			}
		}
		if typ == "message" || typ == "reasoning" || typ == "function_call" {
			delete(m, "id")
		}
		input = append(input, m)
	}
	if input == nil {
		input = []any{}
	}

	model := DeploymentModel(CfgString(agent.Cfg, "model", "gpt-6.1-sol"), agent.Cfg)
	effort := CfgString(agent.Cfg, "reasoning_effort", "medium")
	reasoning := map[string]any{"effort": effort}
	if rs := CfgString(agent.Cfg, "reasoning_summary", ""); rs != "" {
		reasoning["summary"] = rs
	}

	plan := cred.Kind == "chatgpt" || cred.Kind == "codex" || cred.Kind == "oauth:codex"
	stream := CfgBool(agent.Cfg, "stream", true) || plan

	body := map[string]any{
		"model":               model,
		"instructions":        agent.Prompt,
		"input":               input,
		"tools":               agent.Tools,
		"parallel_tool_calls": CfgBool(agent.Cfg, "parallel_tool_calls", true),
		"reasoning":           reasoning,
		"store":               false,
		"include":             []string{"reasoning.encrypted_content"},
		"stream":              stream,
	}
	if tier := CfgString(agent.Cfg, "service_tier", ""); tier != "" {
		body["service_tier"] = tier
	}
	if CfgBool(agent.Cfg, "prompt_cache_key", true) {
		if sid, _ := agent.MetaValue("session_id").(string); sid != "" {
			body["prompt_cache_key"] = sid
		}
	}
	if !plan {
		if mot := CfgInt(agent.Cfg, "max_output_tokens", 0); mot > 0 {
			body["max_output_tokens"] = mot
		}
	}
	return body
}

func (p *ResponsesProvider) Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	if p.Steerable(agent) {
		resp, wsErr := p.sendWS(ctx, agent, cred)
		if wsErr == nil {
			agent.LastTransport = "websocket"
			return resp, nil
		}
		// 401, 429, >=500 should retry normally; handshake/protocol failures fall back to HTTPS.
		if me, ok := wsErr.(*ModelError); ok && (me.Status == 401 || me.Status == 429 || me.Status >= 500) {
			return nil, me
		}
		agent.FallbackHTTP(wsErr.Error())
	}
	agent.LastTransport = "https"
	return p.sendHTTP(ctx, agent, cred)
}

func (p *ResponsesProvider) sendHTTP(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	base := strings.TrimRight(CfgString(agent.Cfg, "api_base", p.DefaultAPIBase()), "/")
	endpoint := base + "/responses"
	bodyMap := p.buildRequestBody(agent, cred)
	rawBody, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}

	traceN := agent.recordTraceRequest(rawBody, "input", nil)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", agent.UserAgent)
	if CfgBool(agent.Cfg, "prompt_cache_key", true) {
		if sid, _ := agent.MetaValue("session_id").(string); sid != "" {
			req.Header.Set("session_id", sid)
		}
	}
	applyVendorSessionHeaders(req, endpoint, agent)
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
		me := parseHTTPError(resp.StatusCode, string(b), resp.Header.Get("Retry-After"))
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
		outResp, err := normalizeResponsesObject(obj)
		if err != nil {
			return nil, err
		}
		agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), outResp)
		return outResp, nil
	}

	// SSE stream with stall watchdog.
	watch := newStallWatch(idleTimeout, idleTimeout*4, func() { _ = resp.Body.Close() })
	defer watch.Stop()

	collected := map[int]json.RawMessage{}
	maxIdx := -1
	var finalObj map[string]any

	sseErr := ReadSSE(ctx, resp.Body, func(line string) {
		watch.FeedLine(line)
	}, func(ev SSEEvent) error {
		if ev.Data == "" || ev.Data == "[DONE]" {
			return nil
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(ev.Data), &msg); err != nil {
			return nil
		}
		typ, _ := msg["type"].(string)
		if typ == "" {
			typ = ev.Event
		}
		switch typ {
		case "response.reasoning_summary_part.added":
			agent.EmitStream(typ, map[string]any{})
		case "response.reasoning_summary_text.delta":
			d, _ := msg["delta"].(string)
			agent.EmitStream(typ, map[string]any{"delta": d})
		case "response.reasoning_summary_part.done":
			agent.EmitStream(typ, map[string]any{})
		case "response.output_text.delta":
			d, _ := msg["delta"].(string)
			agent.EmitStream(typ, map[string]any{"delta": d})
		case "response.output_item.done":
			idx := int(jsonFloat(msg["output_index"]))
			if rawItem, ok := msg["item"]; ok {
				b, _ := json.Marshal(rawItem)
				collected[idx] = b
				if idx > maxIdx {
					maxIdx = idx
				}
			}
			agent.EmitStream(typ, msg)
		case "response.completed", "response.incomplete":
			if rMap, ok := msg["response"].(map[string]any); ok {
				finalObj = rMap
			} else {
				finalObj = msg
			}
			agent.EmitStream(typ, msg)
		case "response.failed", "error":
			return parseStreamFailure(msg)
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
	if finalObj == nil {
		return nil, &ModelError{Status: 200, Body: "stream ended before response.completed", Kind: "stream_interrupted"}
	}
	if maxIdx >= 0 {
		var items []any
		for i := 0; i <= maxIdx; i++ {
			if raw, ok := collected[i]; ok {
				var v any
				if json.Unmarshal(raw, &v) == nil {
					items = append(items, v)
				}
			}
		}
		if len(items) > 0 {
			finalObj["output"] = items
		}
	}
	outResp, err := normalizeResponsesObject(finalObj)
	if err != nil {
		return nil, err
	}
	agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), outResp)
	return outResp, nil
}

func (p *ResponsesProvider) sendWS(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	base := strings.TrimRight(CfgString(agent.Cfg, "api_base", p.DefaultAPIBase()), "/")
	wsBase := strings.Replace(strings.Replace(base, "https://", "wss://", 1), "http://", "ws://", 1)
	wsURL := wsBase + "/responses"

	hdr := http.Header{}
	hdr.Set("User-Agent", agent.UserAgent)
	if CfgBool(agent.Cfg, "prompt_cache_key", true) {
		if sid, _ := agent.MetaValue("session_id").(string); sid != "" {
			hdr.Set("session_id", sid)
		}
	}
	if cred.Plugin != nil && cred.OAuthCred != nil {
		dummy := &http.Request{Header: hdr}
		_ = cred.Plugin.ApplyAuth(dummy, cred.OAuthCred)
	} else if cred.Token != "" {
		hdr.Set("Authorization", "Bearer "+cred.Token)
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		Proxy:            http.ProxyFromEnvironment,
	}
	if isLoopbackHost(wsURL) {
		dialer.Proxy = nil
	}
	conn, httpResp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if httpResp != nil {
			b, _ := io.ReadAll(io.LimitReader(httpResp.Body, 1<<20))
			_ = httpResp.Body.Close()
			return nil, parseHTTPError(httpResp.StatusCode, string(b), httpResp.Header.Get("Retry-After"))
		}
		return nil, err
	}
	defer conn.Close()
	agent.MarkResponseStarted()

	p.mu.Lock()
	p.wsConn = conn
	p.mu.Unlock()
	p.setAbort(func() { _ = conn.Close() })
	defer func() {
		p.setAbort(nil)
		p.mu.Lock()
		p.wsConn = nil
		p.mu.Unlock()
	}()

	bodyMap := p.buildRequestBody(agent, cred)
	delete(bodyMap, "stream")
	delete(bodyMap, "background")
	bodyMap["type"] = "response.create"
	rawReq, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	traceN := agent.recordTraceRequest(rawReq, "input", nil)
	start := time.Now()

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteJSON(v)
	}
	if err := writeJSON(bodyMap); err != nil {
		return nil, err
	}

	var steerMu sync.Mutex
	var currentID string
	var early []string
	var pending []string
	var accepted []string
	var consumed []string

	agent.SetSteerFunc(func(text string) {
		steerMu.Lock()
		defer steerMu.Unlock()
		if currentID == "" {
			early = append(early, text)
			return
		}
		pending = append(pending, text)
		_ = writeJSON(map[string]any{
			"type":                 "response.steer",
			"previous_response_id": currentID,
			"input":                text,
		})
	})
	defer agent.SetSteerFunc(nil)

	var accumulatedOutput []json.RawMessage
	var lastResp *Response
	collected := map[int]json.RawMessage{}
	maxIdx := -1
	streaming := true

	idleTimeout := time.Duration(CfgInt(agent.Cfg, "stream_idle_timeout_ms", 300_000)) * time.Millisecond
	if idleTimeout <= 0 {
		idleTimeout = 300 * time.Second
	}

	for {
		_ = conn.SetReadDeadline(time.Now().Add(idleTimeout))
		_, msgBytes, err := conn.ReadMessage()
		if err != nil {
			return nil, &ModelError{Status: 200, Body: err.Error(), Kind: "stream_interrupted"}
		}
		var msg map[string]any
		if json.Unmarshal(msgBytes, &msg) != nil {
			continue
		}
		typ, _ := msg["type"].(string)
		switch typ {
		case "response.created":
			respMap, _ := msg["response"].(map[string]any)
			newID, _ := respMap["id"].(string)
			steerMu.Lock()
			if currentID != "" && len(accepted) > 0 {
				for _, txt := range accepted {
					uMsg := p.UserMessage([]map[string]any{{"type": "input_text", "text": txt}})
					accumulatedOutput = append(accumulatedOutput, uMsg)
					consumed = append(consumed, txt)
				}
				accepted = nil
			}
			if newID != "" {
				currentID = newID
			}
			if len(early) > 0 && currentID != "" {
				for _, txt := range early {
					pending = append(pending, txt)
					_ = writeJSON(map[string]any{
						"type":                 "response.steer",
						"previous_response_id": currentID,
						"input":                txt,
					})
				}
				early = nil
			}
			steerMu.Unlock()
			collected = map[int]json.RawMessage{}
			maxIdx = -1
			streaming = true

		case "response.steer.accepted":
			steerMu.Lock()
			if len(pending) > 0 {
				accepted = append(accepted, pending[0])
				pending = pending[1:]
			}
			steerMu.Unlock()

		case "response.steer.failed":
			steerMu.Lock()
			if len(pending) > 0 {
				pending = pending[1:]
			}
			steerMu.Unlock()

		case "response.reasoning_summary_part.added":
			agent.EmitStream(typ, map[string]any{})
		case "response.reasoning_summary_text.delta":
			d, _ := msg["delta"].(string)
			agent.EmitStream(typ, map[string]any{"delta": d})
		case "response.reasoning_summary_part.done":
			agent.EmitStream(typ, map[string]any{})
		case "response.output_text.delta":
			d, _ := msg["delta"].(string)
			agent.EmitStream(typ, map[string]any{"delta": d})
		case "response.output_item.done":
			idx := int(jsonFloat(msg["output_index"]))
			if rawItem, ok := msg["item"]; ok {
				b, _ := json.Marshal(rawItem)
				collected[idx] = b
				if idx > maxIdx {
					maxIdx = idx
				}
			}
			agent.EmitStream(typ, msg)

		case "response.completed", "response.incomplete":
			finalObj, _ := msg["response"].(map[string]any)
			if finalObj == nil {
				finalObj = msg
			}
			if maxIdx >= 0 {
				var items []any
				for i := 0; i <= maxIdx; i++ {
					if raw, ok := collected[i]; ok {
						var v any
						if json.Unmarshal(raw, &v) == nil {
							items = append(items, v)
						}
					}
				}
				if len(items) > 0 {
					finalObj["output"] = items
				}
			}
			norm, err := normalizeResponsesObject(finalObj)
			if err != nil {
				return nil, err
			}
			if lastResp != nil {
				agent.Account(lastResp)
			}
			accumulatedOutput = append(accumulatedOutput, norm.Output...)
			lastResp = norm
			streaming = false
			agent.EmitStream(typ, msg)

			hasCall := false
			for _, rawItem := range norm.Output {
				var it map[string]any
				if json.Unmarshal(rawItem, &it) == nil && it["type"] == "function_call" {
					hasCall = true
					break
				}
			}
			steerMu.Lock()
			rem := len(pending) + len(accepted)
			steerMu.Unlock()
			if !streaming && (hasCall || rem == 0) {
				lastResp.Output = accumulatedOutput
				lastResp.Steered = consumed
				agent.recordTraceSuccess(traceN, time.Since(start).Seconds(), lastResp)
				return lastResp, nil
			}

		case "response.failed", "error":
			return nil, parseStreamFailure(msg)
		}
	}
}

func (p *ResponsesProvider) setAbort(fn func()) {
	p.mu.Lock()
	p.abortFn = fn
	p.mu.Unlock()
}

func (p *ResponsesProvider) Close() error {
	p.mu.Lock()
	fn := p.abortFn
	ws := p.wsConn
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
	if ws != nil {
		_ = ws.Close()
	}
	return nil
}

func normalizeResponsesObject(obj map[string]any) (*Response, error) {
	if obj["error"] != nil && obj["status"] == "failed" {
		return nil, parseStreamFailure(obj)
	}
	resp := &Response{
		Raw:   obj,
		Model: jsonString(obj["model"]),
	}
	resp.Status = jsonString(obj["status"])
	if resp.Status == "" {
		resp.Status = "completed"
	}
	if inc, ok := obj["incomplete_details"].(map[string]any); ok {
		resp.IncompleteReason = jsonString(inc["reason"])
	}
	resp.Refusal = obj["refusal"]

	if outArr, ok := obj["output"].([]any); ok {
		for _, item := range outArr {
			b, _ := json.Marshal(item)
			resp.Output = append(resp.Output, b)
			if m, ok := item.(map[string]any); ok && m["role"] == "assistant" {
				if parts, ok := m["content"].([]any); ok {
					for _, part := range parts {
						if pm, ok := part.(map[string]any); ok && pm["type"] == "refusal" && resp.Refusal == nil {
							resp.Refusal = pm
						}
					}
				}
			}
		}
	}
	if uMap, ok := obj["usage"].(map[string]any); ok {
		resp.Usage = parseCommonUsage(uMap)
	}
	return resp, nil
}

func parseCommonUsage(uMap map[string]any) Usage {
	var u Usage
	u.InputTokens = int(jsonFloat(uMap["input_tokens"]))
	if u.InputTokens == 0 {
		u.InputTokens = int(jsonFloat(uMap["prompt_tokens"]))
	}
	u.OutputTokens = int(jsonFloat(uMap["output_tokens"]))
	if u.OutputTokens == 0 {
		u.OutputTokens = int(jsonFloat(uMap["completion_tokens"]))
	}
	if itd, ok := uMap["input_tokens_details"].(map[string]any); ok {
		u.CachedTokens = int(jsonFloat(itd["cached_tokens"]))
		u.CacheWriteTokens = int(jsonFloat(itd["cache_write_tokens"]))
	} else if ptd, ok := uMap["prompt_tokens_details"].(map[string]any); ok {
		u.CachedTokens = int(jsonFloat(ptd["cached_tokens"]))
		u.CacheWriteTokens = int(jsonFloat(ptd["cache_write_tokens"]))
	}
	if u.CachedTokens == 0 {
		u.CachedTokens = int(jsonFloat(uMap["prompt_cache_hit_tokens"]))
	}
	if otd, ok := uMap["output_tokens_details"].(map[string]any); ok {
		u.ReasoningTokens = int(jsonFloat(otd["reasoning_tokens"]))
	} else if ctd, ok := uMap["completion_tokens_details"].(map[string]any); ok {
		u.ReasoningTokens = int(jsonFloat(ctd["reasoning_tokens"]))
	}
	if c, ok := uMap["cost_usd"].(float64); ok {
		u.CostUSD = &c
	} else if c, ok := uMap["cost"].(float64); ok {
		u.CostUSD = &c
	}
	return u
}

func parseHTTPError(status int, body, retryAfterHdr string) *ModelError {
	me := &ModelError{
		Status: status,
		Body:   body,
		Code:   auth.ParseOAuthErrorCode(body),
		Kind:   "http",
	}
	if retryAfterHdr != "" {
		if sec, err := strconv.ParseFloat(strings.TrimSpace(retryAfterHdr), 64); err == nil && sec >= 0 {
			me.RetryAfter = sec
			me.HasRetry = true
		} else if t, err := http.ParseTime(retryAfterHdr); err == nil {
			d := time.Until(t).Seconds()
			if d < 0 {
				d = 0
			}
			me.RetryAfter = d
			me.HasRetry = true
		}
	}
	return me
}

func parseStreamFailure(msg map[string]any) *ModelError {
	raw, _ := json.Marshal(msg)
	errObj, _ := msg["error"].(map[string]any)
	if errObj == nil {
		if rMap, ok := msg["response"].(map[string]any); ok {
			errObj, _ = rMap["error"].(map[string]any)
		}
	}
	code := ""
	var ra float64
	hasRA := false
	if errObj != nil {
		code = jsonString(errObj["code"])
		if code == "" {
			code = jsonString(errObj["type"])
		}
		if ms := jsonFloat(errObj["retry_after_ms"]); ms > 0 {
			ra = ms / 1000.0
			hasRA = true
		}
	}
	return &ModelError{
		Status:     200,
		Body:       string(raw),
		Code:       code,
		RetryAfter: ra,
		HasRetry:   hasRA,
		Kind:       "stream_failure",
	}
}
