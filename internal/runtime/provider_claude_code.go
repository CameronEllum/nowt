package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// claudeCmdBuilder is overridden in unit tests to run a helper binary instead of `claude`.
var claudeCmdBuilder func(ctx context.Context, bin string, args []string) *exec.Cmd

// ClaudeCodeProvider executes turns via the local `claude` CLI in `--safe-mode`
// with `--strict-mcp-config`, `--tools ""`, `--output-format stream-json`, and
// `--resume <session_id>` for cross-turn prompt caching, exposing Nowt's shell
// tool over an authenticated localhost HTTP MCP endpoint.
type ClaudeCodeProvider struct {
	*ResponsesProvider
}

func NewClaudeCodeProvider() *ClaudeCodeProvider {
	return &ClaudeCodeProvider{
		ResponsesProvider: &ResponsesProvider{
			name:        ProviderClaudeCode,
			defaultBase: "",
			noWS:        true,
		},
	}
}

func (p *ClaudeCodeProvider) Digest(resp *Response, keepReasoning bool) ([]json.RawMessage, []ToolCall, string) {
	if resp == nil {
		return nil, nil, ""
	}
	var replyParts []string
	for _, raw := range resp.Output {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m["type"] == "message" && m["role"] == "assistant" {
			if parts, ok := m["content"].([]any); ok {
				for _, part := range parts {
					pm, _ := part.(map[string]any)
					if pm["type"] == "output_text" {
						if txt, _ := pm["text"].(string); txt != "" {
							replyParts = append(replyParts, txt)
						}
					}
				}
			}
		}
	}
	return resp.Output, nil, strings.Join(replyParts, "")
}

// ClaudeBin returns the configured `claude` CLI binary path or command name.
func ClaudeBin(cfg map[string]any) string {
	if b := CfgString(cfg, "claude_bin", ""); b != "" {
		return b
	}
	if b := strings.TrimSpace(os.Getenv("NOWT_CLAUDE_BIN")); b != "" {
		return b
	}
	return "claude"
}

func mapClaudeEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "max":
		return "max"
	default:
		return ""
	}
}

func randomHexToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func extractMessageText(m map[string]any) string {
	switch c := m["content"].(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, part := range c {
			pm, _ := part.(map[string]any)
			if pm == nil {
				continue
			}
			typ, _ := pm["type"].(string)
			if typ == "input_text" || typ == "output_text" || typ == "text" {
				if txt, _ := pm["text"].(string); txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractLastUserText(items []json.RawMessage) string {
	if len(items) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(items[len(items)-1], &m) != nil {
		return ""
	}
	if m["role"] != "user" {
		return ""
	}
	return strings.TrimSpace(extractMessageText(m))
}

func buildClaudeCodePrompt(items []json.RawMessage) string {
	if len(items) == 1 {
		if single := extractLastUserText(items); single != "" {
			return single
		}
	}
	var sections []string
	for _, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		typ, _ := m["type"].(string)
		switch typ {
		case "message":
			role, _ := m["role"].(string)
			txt := strings.TrimSpace(extractMessageText(m))
			if txt == "" {
				continue
			}
			switch role {
			case "user":
				sections = append(sections, "User:\n"+txt)
			case "assistant":
				sections = append(sections, "Assistant:\n"+txt)
			}
		case "function_call":
			name, _ := m["name"].(string)
			args, _ := m["arguments"].(string)
			sections = append(sections, fmt.Sprintf("Tool call (%s):\n%s", name, args))
		case "function_call_output":
			out, _ := m["output"].(string)
			sections = append(sections, "Tool result:\n"+out)
		}
	}
	return strings.Join(sections, "\n\n")
}

func startNowtMCPServer(ctx context.Context, agent *Agent, recorded *[]json.RawMessage, recMu *sync.Mutex) (mcpURL, token string, toolCalls *atomic.Int32, closeFn func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", nil, nil, err
	}
	token = randomHexToken(24)
	toolCalls = &atomic.Int32{}

	writeRPC := func(w http.ResponseWriter, id any, result any, rpcErr map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
		}
		if rpcErr != nil {
			resp["error"] = rpcErr
		} else {
			resp["result"] = result
		}
		_ = json.NewEncoder(w).Encode(resp)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		var req struct {
			JSONRPC string         `json:"jsonrpc"`
			ID      any            `json:"id"`
			Method  string         `json:"method"`
			Params  map[string]any `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeRPC(w, nil, nil, map[string]any{"code": -32700, "message": "parse error"})
			return
		}

		switch req.Method {
		case "initialize":
			proto, _ := req.Params["protocolVersion"].(string)
			if proto == "" {
				proto = "2025-03-26"
			}
			writeRPC(w, req.ID, map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "nowt", "version": Version},
			}, nil)

		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(http.StatusAccepted)

		case "ping":
			writeRPC(w, req.ID, map[string]any{}, nil)

		case "tools/list":
			desc := "Execute a shell command in the workspace."
			writeRPC(w, req.ID, map[string]any{
				"tools": []map[string]any{
					{
						"name":        "run",
						"description": desc,
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"command": map[string]any{
									"type":        "string",
									"description": "The shell command to run.",
								},
								"timeout_s": map[string]any{
									"type":        "integer",
									"description": "Optional timeout in seconds (1-86400).",
								},
							},
							"required": []string{"command"},
						},
					},
				},
			}, nil)

		case "tools/call":
			tName, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			if tName != "run" {
				writeRPC(w, req.ID, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("unknown tool %s", tName)}},
				}, nil)
				return
			}
			n := int(toolCalls.Add(1))
			callID := fmt.Sprintf("cc_call_%d", n)
			toolLabel := "run"
			if agent != nil && agent.Shell.ToolName != "" {
				toolLabel = agent.Shell.ToolName
			}

			var result string
			var cancelled bool
			if errMsg := invalidToolArgs(toolLabel, args, toolLabel); errMsg != "" {
				result = "tool error: " + errMsg
			} else if agent != nil {
				agent.addMetaInt("tool_calls", 1)
				k := agent.metaInt("tool_calls")
				agent.Journal("tool_call", map[string]any{"tool": toolLabel, "args": args})
				outPath := agent.toolOutputPath(k)
				agent.Observe("tool_start", map[string]any{"name": toolLabel, "args": args, "output": outPath})
				result, cancelled = agent.runShellTool(ctx, args, k)
				if cancelled {
					result = "[cancelled]"
				}
				agent.Observe("tool_end", map[string]any{"name": toolLabel, "args": args, "result": result})
			}

			argsJSON, _ := json.Marshal(args)
			fcItem, _ := json.Marshal(map[string]any{
				"type":      "function_call",
				"call_id":   callID,
				"name":      toolLabel,
				"arguments": string(argsJSON),
			})
			fcoItem, _ := json.Marshal(map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  result,
			})
			recMu.Lock()
			*recorded = append(*recorded, fcItem, fcoItem)
			recMu.Unlock()

			writeRPC(w, req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": result}},
			}, nil)

		default:
			if req.ID == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			writeRPC(w, req.ID, nil, map[string]any{"code": -32601, "message": "method not found: " + req.Method})
		}
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = srv.Serve(ln)
	}()
	mcpURL = "http://" + ln.Addr().String() + "/mcp"
	closeFn = func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
		_ = ln.Close()
	}
	return mcpURL, token, toolCalls, closeFn, nil
}

func hashItemsPrefix(items []json.RawMessage) string {
	h := sha256.New()
	for _, it := range items {
		_, _ = h.Write(it)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (p *ClaudeCodeProvider) Send(ctx context.Context, agent *Agent, cred ResolvedCred) (*Response, error) {
	allowResume := CfgBool(agent.Cfg, "claude_resume", true)
	prevSID, _ := agent.MetaValue("claude_session_id").(string)
	synced := int(jsonFloat(agent.MetaValue("claude_synced_items")))
	prevHash, _ := agent.MetaValue("claude_synced_hash").(string)
	prefixMatches := allowResume && prevSID != "" && !agent.EditedPending && synced > 0 && len(agent.Items) > synced &&
		(prevHash == "" || hashItemsPrefix(agent.Items[:synced]) == prevHash)

	resumeID := ""
	prompt := ""
	if prefixMatches {
		resumeID = prevSID
		if len(agent.Items) == synced+1 {
			if last := extractLastUserText(agent.Items); last != "" {
				prompt = last
			}
		}
		if prompt == "" {
			delta := buildClaudeCodePrompt(agent.Items[synced:])
			if delta != "" {
				prompt = "[Intervening turns handled by another model; continuing session:]\n\n" + delta
			} else {
				resumeID = ""
				prompt = buildClaudeCodePrompt(agent.Items)
			}
		}
	} else {
		prompt = buildClaudeCodePrompt(agent.Items)
	}

	resp, toolRuns, err := p.runOnce(ctx, agent, prompt, resumeID, allowResume)
	if err != nil && resumeID != "" && toolRuns == 0 {
		// Stale/missing claude session on disk — clear and seed a fresh session from full transcript.
		agent.SetMeta("claude_session_id", "")
		agent.SetMeta("claude_synced_items", 0)
		agent.SetMeta("claude_synced_hash", "")
		resp, _, err = p.runOnce(ctx, agent, buildClaudeCodePrompt(agent.Items), "", allowResume)
	}
	return resp, err
}

func (p *ClaudeCodeProvider) runOnce(ctx context.Context, agent *Agent, prompt, resumeID string, allowResume bool) (*Response, int, error) {
	var recorded []json.RawMessage
	var recMu sync.Mutex

	mcpURL, token, toolCalls, closeMCP, err := startNowtMCPServer(ctx, agent, &recorded, &recMu)
	if err != nil {
		return nil, 0, fmt.Errorf("start Nowt MCP bridge: %w", err)
	}
	defer closeMCP()

	mcpCfgBytes, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"nowt": map[string]any{
				"type":    "http",
				"url":     mcpURL,
				"headers": map[string]any{"Authorization": "Bearer " + token},
			},
		},
	})

	args := []string{}
	if CfgBool(agent.Cfg, "claude_safe_mode", true) {
		args = append(args, "--safe-mode")
	}
	args = append(args,
		"--print",
		"--system-prompt", agent.Prompt,
		"--tools", "",
		"--strict-mcp-config",
		"--mcp-config", string(mcpCfgBytes),
		"--allowedTools", "mcp__nowt__run",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	)
	if !allowResume {
		args = append(args, "--no-session-persistence")
	} else if resumeID != "" {
		args = append(args, "--resume", resumeID)
	}
	if model := CfgString(agent.Cfg, "model", ""); model != "" {
		args = append(args, "--model", model)
	}
	if eff := mapClaudeEffort(CfgString(agent.Cfg, "reasoning_effort", "")); eff != "" {
		args = append(args, "--effort", eff)
	}

	bin := ClaudeBin(agent.Cfg)
	var cmd *exec.Cmd
	if claudeCmdBuilder != nil {
		cmd = claudeCmdBuilder(ctx, bin, args)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
	}
	if wd := CfgString(agent.Cfg, "workdir", ""); wd != "" {
		cmd.Dir = wd
	}
	cmd.Stdin = strings.NewReader(prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if reqBytes, mErr := json.Marshal(map[string]any{
		"provider": ProviderClaudeCode,
		"model":    CfgString(agent.Cfg, "model", ""),
		"resume":   resumeID,
		"prompt":   prompt,
	}); mErr == nil {
		_ = agent.recordTraceRequest(reqBytes, "input", nil)
	}

	if err := cmd.Start(); err != nil {
		return nil, 0, &ModelError{Status: 500, Kind: "http", Body: fmt.Sprintf("failed to launch %s: %v", bin, err)}
	}
	p.setAbort(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	defer p.setAbort(nil)

	agent.LastTransport = "claude-cli"

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var streamedReply strings.Builder
	var assistantFallback strings.Builder
	var resultText string
	var gotSessionID string
	var isError bool
	var gotResult bool
	var usage Usage
	var totalCost float64

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if sid, _ := msg["session_id"].(string); sid != "" {
			gotSessionID = sid
		}
		typ, _ := msg["type"].(string)
		switch typ {
		case "stream_event":
			agent.MarkResponseStarted()
			ev, _ := msg["event"].(map[string]any)
			if ev == nil {
				continue
			}
			if ev["type"] == "content_block_delta" {
				delta, _ := ev["delta"].(map[string]any)
				if delta == nil {
					continue
				}
				switch delta["type"] {
				case "text_delta":
					if d, _ := delta["text"].(string); d != "" {
						streamedReply.WriteString(d)
						agent.EmitStream("response.output_text.delta", map[string]any{"delta": d})
					}
				case "thinking_delta":
					if d, _ := delta["thinking"].(string); d != "" {
						agent.EmitStream("response.reasoning_summary_text.delta", map[string]any{"delta": d})
					}
				}
			}
		case "assistant":
			agent.MarkResponseStarted()
			if inner, _ := msg["message"].(map[string]any); inner != nil {
				if content, ok := inner["content"].([]any); ok {
					for _, block := range content {
						bm, _ := block.(map[string]any)
						if bm != nil && bm["type"] == "text" {
							if txt, _ := bm["text"].(string); txt != "" {
								assistantFallback.WriteString(txt)
							}
						}
					}
				}
			}
		case "result":
			gotResult = true
			if ie, ok := msg["is_error"].(bool); ok {
				isError = ie
			}
			if rt, _ := msg["result"].(string); rt != "" {
				resultText = rt
			}
			if tc := jsonFloat(msg["total_cost_usd"]); tc > 0 {
				totalCost = tc
			}
			if u, _ := msg["usage"].(map[string]any); u != nil {
				in := int(jsonFloat(u["input_tokens"]))
				cc := int(jsonFloat(u["cache_creation_input_tokens"]))
				cr := int(jsonFloat(u["cache_read_input_tokens"]))
				out := int(jsonFloat(u["output_tokens"]))
				usage = Usage{
					InputTokens:      in + cc + cr,
					CachedTokens:     cr,
					CacheWriteTokens: cc,
					OutputTokens:     out,
				}
			}
		}
	}

	waitErr := cmd.Wait()
	runs := int(toolCalls.Load())

	if waitErr != nil || isError || !gotResult {
		detail := strings.TrimSpace(resultText)
		if detail == "" {
			detail = strings.TrimSpace(stderrBuf.String())
		}
		if detail == "" && waitErr != nil {
			detail = waitErr.Error()
		}
		if detail == "" {
			detail = "claude CLI exited without returning a result"
		}
		return nil, runs, &ModelError{Status: 500, Kind: "http", Body: detail}
	}

	if totalCost > 0 {
		usage.CostUSD = &totalCost
	}

	finalReply := streamedReply.String()
	if finalReply == "" {
		finalReply = resultText
	}
	if finalReply == "" {
		finalReply = assistantFallback.String()
	}

	recMu.Lock()
	outputItems := append([]json.RawMessage(nil), recorded...)
	recMu.Unlock()

	if finalReply != "" {
		msgRaw, _ := json.Marshal(map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []map[string]any{
				{"type": "output_text", "text": finalReply},
			},
		})
		outputItems = append(outputItems, msgRaw)
	}

	if allowResume && gotSessionID != "" {
		syncedAll := make([]json.RawMessage, 0, len(agent.Items)+len(outputItems))
		syncedAll = append(syncedAll, agent.Items...)
		syncedAll = append(syncedAll, outputItems...)
		agent.SetMeta("claude_session_id", gotSessionID)
		agent.SetMeta("claude_synced_items", len(syncedAll))
		agent.SetMeta("claude_synced_hash", hashItemsPrefix(syncedAll))
	}

	return &Response{
		Output: outputItems,
		Usage:  usage,
		Status: "completed",
	}, runs, nil
}
