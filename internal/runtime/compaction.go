package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	CompactionPrefix = "The conversation history before this point was compacted into the following summary:\n\n<summary>\n"
	CompactionSuffix = "\n</summary>"
	CompactionSystem = `You are a context compaction assistant. Summarize the conversation history concisely and accurately so the coding agent can continue seamlessly.
Preserve:
- User goals, constraints, and decisions made.
- File paths, symbols, commands, and edits already performed or verified.
- Failing tests, error messages, and remaining open tasks.
Do not invent details. Be factual and structured.`
)

func IsCompactionOverflow(err error) bool {
	me, ok := err.(*ModelError)
	if !ok {
		return false
	}
	return me.IsContextFull()
}

// EffectiveThreshold returns the token count above which compaction should run (0 means disabled/no threshold).
func EffectiveThreshold(cfg map[string]any, model, provider string, contextWindow int) (threshold int, enabled bool, reserve int, keepRecent int) {
	_, settings, err := ValidateCompaction(cfg["compaction"])
	if err != nil {
		return 0, false, 16384, 20000
	}
	reserve = settings.ReserveTokens
	keepRecent = settings.KeepRecentTokens
	enabled = settings.Enabled

	key := provider + "/" + model
	if ov, ok := settings.ModelOverrides[key]; ok {
		if ov.ThresholdTokens != nil {
			settings.ThresholdTokens = ov.ThresholdTokens
		}
		if ov.ReserveTokens != nil {
			reserve = *ov.ReserveTokens
		}
		if ov.KeepRecentTokens != nil {
			keepRecent = *ov.KeepRecentTokens
		}
	}

	limit := 0
	if contextWindow > 0 {
		limit = contextWindow - reserve
		if limit < 1 {
			limit = 1
		}
	}
	if !enabled {
		// Fallback mode ignores threshold_tokens; triggers only when exceeding window - reserve.
		return limit, false, reserve, keepRecent
	}
	if settings.ThresholdTokens != nil {
		if limit > 0 && *settings.ThresholdTokens > limit {
			return limit, true, reserve, keepRecent
		}
		return *settings.ThresholdTokens, true, reserve, keepRecent
	}
	return limit, true, reserve, keepRecent
}

// EstimateContextTokens estimates total tokens of prompt + tools + items, using compaction_usage checkpoint when valid.
func EstimateContextTokens(agent *Agent) int {
	if cu, ok := agent.MetaValue("compaction_usage").(map[string]any); ok {
		if fp, _ := cu["fingerprint"].(string); fp == agent.requestFingerprint() {
			cnt := int(jsonFloat(cu["items"]))
			tok := int(jsonFloat(cu["tokens"]))
			if cnt >= 0 && cnt <= len(agent.Items) {
				if sha, _ := cu["prefix_sha"].(string); sha == itemsPrefixSHA(agent.Items[:cnt]) {
					return tok + EstimateItemsTokens(agent.Items[cnt:])
				}
			}
		}
	}
	toolsBytes, _ := json.Marshal(agent.Tools)
	return (len(agent.Prompt)+3)/4 + (len(toolsBytes)+3)/4 + EstimateItemsTokens(agent.Items)
}

func itemsPrefixSHA(items []json.RawMessage) string {
	b, _ := json.Marshal(items)
	return sha256Hex(b)
}

// PrepareCompactionCut finds a safe cut boundary leaving ~keepTokens recent items with no split tool calls.
// Returns (previousSummary, historyToSummarize, splitTurnPrefix, keptItems, ok).
func PrepareCompactionCut(items []json.RawMessage, keepTokens int) (prevSummary string, history []json.RawMessage, splitPrefix []json.RawMessage, kept []json.RawMessage, ok bool) {
	if len(items) < 2 {
		return "", nil, nil, nil, false
	}
	start := 0
	if firstTxt := ExtractUserItemText(items[0]); strings.HasPrefix(firstTxt, CompactionPrefix) && strings.HasSuffix(strings.TrimSpace(firstTxt), "</summary>") {
		inner := strings.TrimPrefix(firstTxt, CompactionPrefix)
		inner = strings.TrimSuffix(strings.TrimSpace(inner), "</summary>")
		prevSummary = strings.TrimSpace(inner)
		start = 1
	}
	if start >= len(items)-1 {
		return "", nil, nil, nil, false
	}

	// Scan forward tracking open tool call IDs across all 3 provider formats.
	pending := map[string]bool{}
	validCuts := []int{}
	lastUserStart := start

	for i := 0; i < len(items); i++ {
		var m map[string]any
		if json.Unmarshal(items[i], &m) != nil {
			continue
		}
		hasResult := itemHasToolResult(m)
		if i >= start && len(pending) == 0 && !hasResult {
			if isUserTurnStart(m) {
				validCuts = append(validCuts, i)
				lastUserStart = i
			} else if isGroupStart(m, items, i) {
				validCuts = append(validCuts, i)
			}
		}
		updatePendingCalls(m, pending)
	}
	// Never compact if open tool calls remain at the end.
	if len(pending) > 0 {
		return "", nil, nil, nil, false
	}

	// Walk backward from end accumulating tokens until >= keepTokens.
	acc := 0
	target := len(items) - 1
	for i := len(items) - 1; i >= start; i-- {
		acc += EstimateItemTokens(items[i])
		target = i
		if acc >= keepTokens {
			break
		}
	}

	cut := -1
	for _, idx := range validCuts {
		if idx > start && idx <= target {
			cut = idx
		}
	}
	if cut <= start || cut >= len(items) {
		return "", nil, nil, nil, false
	}

	var cutMap map[string]any
	_ = json.Unmarshal(items[cut], &cutMap)
	if !isUserTurnStart(cutMap) && lastUserStart > start && lastUserStart < cut {
		return prevSummary, items[start:lastUserStart], items[lastUserStart:cut], items[cut:], true
	}
	return prevSummary, items[start:cut], nil, items[cut:], true
}

func isUserTurnStart(m map[string]any) bool {
	if m["role"] != "user" {
		return false
	}
	if itemHasToolResult(m) {
		return false
	}
	raw, _ := json.Marshal(m)
	txt := ExtractUserItemText(raw)
	if strings.HasPrefix(txt, "[harness]") || strings.HasPrefix(txt, CompactionPrefix) {
		return false
	}
	return true
}

func isGroupStart(m map[string]any, items []json.RawMessage, idx int) bool {
	if idx == 0 {
		return true
	}
	typ, _ := m["type"].(string)
	role, _ := m["role"].(string)
	if typ == "reasoning" || typ == "function_call" || role == "assistant" {
		return true
	}
	return false
}

func itemHasToolResult(m map[string]any) bool {
	if m["type"] == "function_call_output" || m["role"] == "tool" {
		return true
	}
	if parts, ok := m["content"].([]any); ok {
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && pm["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

func updatePendingCalls(m map[string]any, pending map[string]bool) {
	switch m["type"] {
	case "function_call":
		if id, _ := m["call_id"].(string); id != "" {
			pending[id] = true
		}
	case "function_call_output":
		if id, _ := m["call_id"].(string); id != "" {
			delete(pending, id)
		}
	}
	if tcs, ok := m["tool_calls"].([]any); ok {
		for _, rawTC := range tcs {
			if tc, ok := rawTC.(map[string]any); ok {
				if id, _ := tc["id"].(string); id != "" {
					pending[id] = true
				}
			}
		}
	}
	if m["role"] == "tool" {
		if id, _ := m["tool_call_id"].(string); id != "" {
			delete(pending, id)
		}
	}
	if parts, ok := m["content"].([]any); ok {
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok {
				switch pm["type"] {
				case "tool_use":
					if id, _ := pm["id"].(string); id != "" {
						pending[id] = true
					}
				case "tool_result":
					if id, _ := pm["tool_use_id"].(string); id != "" {
						delete(pending, id)
					}
				}
			}
		}
	}
}

func serializeForSummary(items []json.RawMessage, provName string) string {
	hub := ConvertTranscript(items, provName, ProviderResponses)
	var b strings.Builder
	for _, raw := range hub {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m["type"] {
		case "reasoning":
			continue
		case "function_call":
			fmt.Fprintf(&b, "\n[Tool Call: %s(%s)]\n", jsonString(m["name"]), jsonString(m["arguments"]))
		case "function_call_output":
			out := jsonString(m["output"])
			if len(out) > 2000 {
				out = out[:2000] + fmt.Sprintf("\n[... %d more characters truncated]", len(out)-2000)
			}
			fmt.Fprintf(&b, "[Tool Result]\n%s\n", out)
		default:
			role := jsonString(m["role"])
			txt := flattenTextContent(m["content"])
			if txt != "" {
				fmt.Fprintf(&b, "\n[%s]\n%s\n", strings.ToUpper(role), txt)
			}
		}
	}
	return b.String()
}

// CompactContext checks threshold (or runs forced on overflow) and compacts older turns via SummaryRequest.
func (a *Agent) CompactContext(ctx context.Context, force bool) bool {
	model := CfgString(a.Cfg, "model", "")
	provName := a.Provider.Name()
	cw := CfgInt(a.Cfg, "context_window", 0)
	thresh, enabled, _, keepRecent := EffectiveThreshold(a.Cfg, model, provName, cw)

	estTokens := EstimateContextTokens(a)
	if !force {
		if thresh <= 0 || estTokens <= thresh {
			return false
		}
	}

	reason := "threshold"
	if force {
		reason = "overflow"
	} else if !enabled {
		reason = "fallback"
	}

	prevSummary, historyItems, splitPrefix, keptItems, ok := PrepareCompactionCut(a.Items, keepRecent)
	if !ok {
		return false
	}

	a.Observe("compaction_start", map[string]any{
		"tokens_before": estTokens,
		"reason":        reason,
	})

	var promptBuf strings.Builder
	if prevSummary != "" {
		promptBuf.WriteString("Previous summary:\n")
		promptBuf.WriteString(prevSummary)
		promptBuf.WriteString("\n\nUpdate and incorporate the following new history:\n")
	} else {
		promptBuf.WriteString("Summarize the following conversation history:\n")
	}
	promptBuf.WriteString(serializeForSummary(historyItems, provName))
	if len(splitPrefix) > 0 {
		promptBuf.WriteString("\n\nAlso separately summarize these early messages of the current task under '## Current Task (Early Messages)':\n")
		promptBuf.WriteString(serializeForSummary(splitPrefix, provName))
	}

	summaryText, err := a.runSummaryCall(ctx, promptBuf.String(), cw)
	if err != nil || strings.TrimSpace(summaryText) == "" {
		errMsg := "empty summary"
		if err != nil {
			errMsg = err.Error()
		}
		a.Journal("compaction_failed", map[string]any{"error": errMsg})
		a.Observe("compaction_failed", map[string]any{"error": errMsg})
		return false
	}

	summaryMsg := a.Provider.UserMessage([]map[string]any{
		{"type": "input_text", "text": CompactionPrefix + strings.TrimSpace(summaryText) + CompactionSuffix},
	})
	replacement := make([]json.RawMessage, 0, 1+len(keptItems))
	replacement = append(replacement, summaryMsg)
	replacement = append(replacement, keptItems...)

	if EstimateItemsTokens(replacement) >= EstimateItemsTokens(a.Items) {
		errMsg := "compaction summary did not reduce context size"
		a.Journal("compaction_failed", map[string]any{"error": errMsg})
		a.Observe("compaction_failed", map[string]any{"error": errMsg})
		return false
	}

	// Verify transcript wasn't concurrently modified on disk.
	if onDisk, readErr := os.ReadFile(a.TranscriptPath()); readErr == nil && a.TranscriptSHA != "" {
		if sha256Hex(onDisk) != a.TranscriptSHA {
			return false
		}
	}

	// Archive original transcript before replacing.
	var randBuf [4]byte
	_, _ = rand.Read(randBuf[:])
	archiveName := fmt.Sprintf("compaction-%04d-%s.json", a.metaInt("turn"), hex.EncodeToString(randBuf[:]))
	archivePath := filepath.Join(a.OutDir, archiveName)
	if rawOrig, mErr := MarshalTranscript(a.Items); mErr == nil {
		_ = os.MkdirAll(a.OutDir, 0o700)
		_ = os.WriteFile(archivePath, rawOrig, 0o600)
	}

	oldCount := len(a.Items)
	a.Trace.RecordEdit(a.metaInt("turn"), "compaction", a.Items, replacement)
	a.Items = replacement
	a.RequestEnds = nil
	delete(a.Meta, "compaction_usage")
	a.EditedPending = true
	a.SaveTranscript(false)
	a.SaveMeta()

	afterEst := EstimateItemsTokens(a.Items)
	ev := map[string]any{
		"tokens_before":          estTokens,
		"estimated_tokens_after": afterEst,
		"old_items":              oldCount,
		"new_items":              len(a.Items),
		"archive":                archivePath,
		"reason":                 reason,
		"fallback":               !enabled,
	}
	a.Journal("compaction", ev)
	a.Observe("compaction", ev)
	return true
}

func (a *Agent) runSummaryCall(ctx context.Context, userText string, contextWindow int) (string, error) {
	maxOut := CfgInt(a.Cfg, "max_output_tokens", 16384)
	if maxOut > 16384 || maxOut <= 0 {
		maxOut = 16384
	}
	if contextWindow > 0 {
		avail := contextWindow - (len(userText)+3)/4 - (len(CompactionSystem)+3)/4 - 1024
		if avail < 256 {
			return "", fmt.Errorf("insufficient context window for compaction summary")
		}
		if avail < maxOut {
			maxOut = avail
		}
	}

	subCfg := a.CfgSnapshot()
	subCfg["mid_turn_steering"] = "off"
	subCfg["max_output_tokens"] = maxOut
	subCfg["stream"] = false
	if extra, ok := subCfg["request_extra"].(map[string]any); ok {
		delete(extra, "tools")
		delete(extra, "tool_choice")
		delete(extra, "parallel_tool_calls")
	}

	sub := &Agent{
		Root:      a.Root,
		Cfg:       subCfg,
		Meta:      map[string]any{"turn": a.metaInt("turn"), "session_id": a.MetaValue("session_id")},
		Prompt:    CompactionSystem,
		Tools:     []map[string]any{},
		Items:     []json.RawMessage{a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": userText}})},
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
	a.Journal("model_call", map[string]any{"purpose": "compaction", "model": CfgString(subCfg, "model", "")})
	resp, err := a.Provider.Send(ctx, sub, cred)
	if err != nil {
		return "", err
	}
	a.Account(resp)
	if resp.Status != "completed" || resp.Refusal != nil {
		return "", fmt.Errorf("compaction summary incomplete or refused")
	}
	_, calls, reply := a.Provider.Digest(resp, false)
	if len(calls) > 0 {
		return "", fmt.Errorf("compaction summary unexpectedly requested tools")
	}
	return reply, nil
}
