package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelperClaudeCLI(t *testing.T) {
	if os.Getenv("GO_WANT_CLAUDE_HELPER") != "1" {
		return
	}

	args := os.Args[1:]
	var mcpCfgRaw, model, effort, resumeID string
	var hasSafeMode, hasStrictMCP, hasPartial, hasEmptyTools bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--safe-mode":
			hasSafeMode = true
		case "--strict-mcp-config":
			hasStrictMCP = true
		case "--include-partial-messages":
			hasPartial = true
		case "--tools":
			if i+1 < len(args) && args[i+1] == "" {
				hasEmptyTools = true
			}
			i++
		case "--mcp-config":
			if i+1 < len(args) {
				mcpCfgRaw = args[i+1]
				i++
			}
		case "--model":
			if i+1 < len(args) {
				model = args[i+1]
				i++
			}
		case "--effort":
			if i+1 < len(args) {
				effort = args[i+1]
				i++
			}
		case "--resume":
			if i+1 < len(args) {
				resumeID = args[i+1]
				i++
			}
		}
	}

	stdinBytes, _ := io.ReadAll(os.Stdin)
	if !hasSafeMode || !hasStrictMCP || !hasPartial || !hasEmptyTools {
		fmt.Fprintf(os.Stderr, "missing expected safety/stream flags: %v", args)
		os.Exit(2)
	}
	if model != "claude-sonnet-4-6" || effort != "max" {
		fmt.Fprintf(os.Stderr, "unexpected model=%q effort=%q", model, effort)
		os.Exit(3)
	}

	var mcpCfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(mcpCfgRaw), &mcpCfg); err != nil {
		fmt.Fprintf(os.Stderr, "bad mcp-config: %v", err)
		os.Exit(4)
	}
	srv := mcpCfg.MCPServers["nowt"]
	if srv.URL == "" {
		fmt.Fprintln(os.Stderr, "missing nowt mcp server")
		os.Exit(5)
	}

	callMCP := func(id int, method string, params any) map[string]any {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range srv.Headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp call %s error: %v", method, err)
			os.Exit(6)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	_ = callMCP(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	toolsResp := callMCP(2, "tools/list", map[string]any{})
	resMap, _ := toolsResp["result"].(map[string]any)
	toolsList, _ := resMap["tools"].([]any)
	if len(toolsList) != 1 {
		fmt.Fprintf(os.Stderr, "expected 1 MCP tool, got %+v", toolsList)
		os.Exit(7)
	}

	var reply string
	if resumeID == "" {
		callOut := callMCP(3, "tools/call", map[string]any{
			"name":      "run",
			"arguments": map[string]any{"command": "echo hello-from-nowt-mcp"},
		})
		planBlockOut := callMCP(4, "tools/call", map[string]any{
			"name":      "run",
			"arguments": map[string]any{"command": "rm -rf /"},
		})
		_, _ = planBlockOut, callOut
		reply = fmt.Sprintf("turn1 stdin=%s", strings.TrimSpace(string(stdinBytes)))
	} else {
		reply = fmt.Sprintf("resumed(%s) stdin=%s", resumeID, strings.TrimSpace(string(stdinBytes)))
	}

	fmt.Println(`{"type":"system","subtype":"init","session_id":"cc-sess-xyz"}`)
	delta1, _ := json.Marshal(map[string]any{
		"type":  "stream_event",
		"event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": reply}},
	})
	fmt.Println(string(delta1))
	resLine, _ := json.Marshal(map[string]any{
		"type":           "result",
		"session_id":     "cc-sess-xyz",
		"is_error":       false,
		"result":         reply,
		"total_cost_usd": 0.0042,
		"usage": map[string]any{
			"input_tokens":                10,
			"cache_creation_input_tokens": 120,
			"cache_read_input_tokens":     800,
			"output_tokens":               25,
		},
	})
	fmt.Println(string(resLine))
	os.Exit(0)
}

func TestClaudeCodeProviderStreamingMCPAndResume(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()

	origBuilder := claudeCmdBuilder
	claudeCmdBuilder = func(ctx context.Context, bin string, args []string) *exec.Cmd {
		all := append([]string{"-test.run=TestHelperClaudeCLI", "--"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], all...)
		cmd.Env = append(os.Environ(), "GO_WANT_CLAUDE_HELPER=1")
		return cmd
	}
	t.Cleanup(func() { claudeCmdBuilder = origBuilder })

	prov, err := GetProvider(ProviderClaudeCode)
	if err != nil {
		t.Fatalf("GetProvider(%q) failed: %v", ProviderClaudeCode, err)
	}
	if prov.Name() != ProviderClaudeCode {
		t.Fatalf("unexpected provider name: %q", prov.Name())
	}

	ag := NewAgent(t.TempDir())
	ag.Cfg["provider"] = ProviderClaudeCode
	ag.Cfg["model"] = "claude-sonnet-4-6"
	ag.Cfg["reasoning_effort"] = "xhigh"
	ag.Cfg["workdir"] = work
	ag.SetPlanMode(true) // verifies Plan Mode blocks `rm -rf /` even through MCP!

	var deltas []string
	ag.StreamListener = func(event string, data map[string]any) {
		if event == "response.output_text.delta" {
			if d, _ := data["delta"].(string); d != "" {
				deltas = append(deltas, d)
			}
		}
	}

	cred, err := ResolveCredentials(context.Background(), ag.Cfg, nil, nil, false)
	if err != nil || cred.Kind != "claude-code" {
		t.Fatalf("ResolveCredentials failed: cred=%+v err=%v", cred, err)
	}

	// Turn 1: fresh session with MCP run tool + Plan Mode check + streaming + usage.
	ag.Items = []json.RawMessage{prov.UserMessage([]map[string]any{{"type": "input_text", "text": "hello first"}})}
	resp1, err := prov.Send(context.Background(), ag, cred)
	if err != nil {
		t.Fatalf("Turn 1 Send failed: %v", err)
	}
	newItems1, calls1, reply1 := prov.Digest(resp1, false)
	if len(calls1) != 0 {
		t.Fatalf("expected Digest to return nil calls (tools ran via MCP), got %d", len(calls1))
	}
	if reply1 != "turn1 stdin=hello first" || strings.Join(deltas, "") != reply1 {
		t.Fatalf("unexpected reply/deltas: reply=%q deltas=%v", reply1, deltas)
	}
	if resp1.Usage.InputTokens != 930 || resp1.Usage.CachedTokens != 800 || resp1.Usage.CacheWriteTokens != 120 || resp1.Usage.OutputTokens != 25 {
		t.Fatalf("unexpected usage: %+v", resp1.Usage)
	}
	if resp1.Usage.CostUSD == nil || *resp1.Usage.CostUSD != 0.0042 {
		t.Fatalf("unexpected cost: %v", resp1.Usage.CostUSD)
	}
	// Verify recorded MCP outputs: first command echoed, second blocked by Plan Mode.
	outStr := ""
	for _, it := range newItems1 {
		outStr += string(it) + "\n"
	}
	if !strings.Contains(outStr, "hello-from-nowt-mcp") || !strings.Contains(strings.ToLower(outStr), "plan mode") {
		t.Fatalf("expected MCP shell output + Plan Mode block in newItems, got:\n%s", outStr)
	}
	ag.Items = append(ag.Items, newItems1...)

	// Turn 2: appends 1 user turn without edits -> uses --resume cc-sess-xyz and sends ONLY new user message.
	ag.Items = append(ag.Items, prov.UserMessage([]map[string]any{{"type": "input_text", "text": "follow up"}}))
	resp2, err := prov.Send(context.Background(), ag, cred)
	if err != nil {
		t.Fatalf("Turn 2 Send failed: %v", err)
	}
	newItems2, _, reply2 := prov.Digest(resp2, false)
	if reply2 != "resumed(cc-sess-xyz) stdin=follow up" {
		t.Fatalf("expected Turn 2 to resume cc-sess-xyz with only follow-up message, got %q", reply2)
	}
	ag.Items = append(ag.Items, newItems2...)

	// Model-switch delta test (Claude -> Codex -> Claude): preserves --resume cc-sess-xyz
	// and sends ONLY the intervening Codex turn + new user prompt (never repeats Turn 1).
	codexUser := prov.UserMessage([]map[string]any{{"type": "input_text", "text": "asked codex in between"}})
	codexReply, _ := json.Marshal(map[string]any{
		"type":    "message",
		"role":    "assistant",
		"content": []map[string]any{{"type": "output_text", "text": "codex answered 42"}},
	})
	newUser := prov.UserMessage([]map[string]any{{"type": "input_text", "text": "back to claude"}})
	ag.Items = append(ag.Items, codexUser, codexReply, newUser)
	respDelta, err := prov.Send(context.Background(), ag, cred)
	if err != nil {
		t.Fatalf("Delta resume Send failed: %v", err)
	}
	newItemsDelta, _, replyDelta := prov.Digest(respDelta, false)
	if !strings.HasPrefix(replyDelta, "resumed(cc-sess-xyz) stdin=") ||
		!strings.Contains(replyDelta, "asked codex in between") ||
		!strings.Contains(replyDelta, "codex answered 42") ||
		!strings.Contains(replyDelta, "back to claude") ||
		strings.Contains(replyDelta, "hello first") {
		t.Fatalf("expected delta resume without repeating Turn 1, got %q", replyDelta)
	}
	ag.Items = append(ag.Items, newItemsDelta...)

	// Turn 3: after /context edit (EditedPending=true) -> clears resume and sends serialized history.
	ag.EditedPending = true
	ag.Items = append(ag.Items, prov.UserMessage([]map[string]any{{"type": "input_text", "text": "after edit"}}))
	resp3, err := prov.Send(context.Background(), ag, cred)
	if err != nil {
		t.Fatalf("Turn 3 Send failed: %v", err)
	}
	_, _, reply3 := prov.Digest(resp3, false)
	if !strings.HasPrefix(reply3, "turn1 stdin=") || !strings.Contains(reply3, "User:\nhello first") || !strings.Contains(reply3, "User:\nafter edit") {
		t.Fatalf("expected Turn 3 to re-seed from full history after edit, got %q", reply3)
	}

	// Ensure Agent tool output directory was actually used cleanly inside temp dir.
	entries, _ := filepath.Glob(filepath.Join(ag.OutDir, "*"))
	if len(entries) == 0 {
		t.Fatalf("expected shell output file created in %s", ag.OutDir)
	}
}
