package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"freehand/internal/attachments"
	"freehand/internal/export"
	"freehand/internal/hooks"
	"freehand/internal/mcp"
	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
)

const (
	MaxFrameBytes = 16 * 1024 * 1024
	MaxSessions   = 64
)

type acpSession struct {
	id         string
	dir        string
	cwd        string
	agent      *fhruntime.Agent
	broker     *Broker
	mcpNames   []string
	fresh      bool
	mcpRefresh bool
	busy       bool
	cancelFn   context.CancelFunc
	mu         sync.Mutex
}

// Server implements ACP v1 over newline-delimited JSON-RPC 2.0 on in/out streams.
type Server struct {
	Overrides map[string]any
	In        io.Reader
	Out       io.Writer

	outMu    sync.Mutex
	sessMu   sync.Mutex
	sessions map[string]*acpSession
}

func NewServer(overrides map[string]any, in io.Reader, out io.Writer) *Server {
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stdout
	}
	return &Server{
		Overrides: overrides,
		In:        in,
		Out:       out,
		sessions:  map[string]*acpSession{},
	}
}

func (s *Server) Run(ctx context.Context) error {
	defer s.closeAll()
	sc := bufio.NewScanner(s.In)
	sc.Buffer(make([]byte, 0, 64*1024), MaxFrameBytes)

	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req map[string]any
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.writeError(nil, -32700, "parse error")
			continue
		}
		s.dispatch(ctx, req)
	}
	return sc.Err()
}

func (s *Server) closeAll() {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	for _, sess := range s.sessions {
		if sess.cancelFn != nil {
			sess.cancelFn()
		}
		if sess.broker != nil {
			_ = sess.broker.Close()
		}
	}
}

func (s *Server) writeJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.outMu.Lock()
	_, _ = s.Out.Write(append(b, '\n'))
	s.outMu.Unlock()
}

func (s *Server) writeResult(id any, result any) {
	if id == nil {
		return
	}
	s.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *Server) writeError(id any, code int, msg string) {
	if id == nil {
		return
	}
	s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": msg},
	})
}

func (s *Server) notifyUpdate(sessionID string, update map[string]any) {
	s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": sessionID,
			"update":    update,
		},
	})
}

func (s *Server) dispatch(ctx context.Context, req map[string]any) {
	id := req["id"]
	method, _ := req["method"].(string)
	params, _ := req["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	switch method {
	case "initialize":
		s.writeResult(id, map[string]any{
			"protocolVersion": 1,
			"agentInfo":       map[string]any{"name": "freehand", "version": fhruntime.Version},
			"agentCapabilities": map[string]any{
				"loadSession": true,
				"promptCapabilities": map[string]any{
					"image":           true,
					"embeddedContext": true,
				},
				"mcpCapabilities": map[string]any{
					"http": true,
					"sse":  false,
				},
			},
			"authMethods": []any{},
		})

	case "session/new":
		s.handleSessionNew(id, params)

	case "session/load":
		s.handleSessionLoad(id, params)

	case "session/prompt":
		// Run prompt asynchronously so session/cancel can arrive while prompt executes.
		go s.handleSessionPrompt(ctx, id, params)

	case "session/cancel":
		sid, _ := params["sessionId"].(string)
		s.sessMu.Lock()
		sess := s.sessions[sid]
		s.sessMu.Unlock()
		if sess != nil {
			sess.mu.Lock()
			if sess.cancelFn != nil {
				sess.cancelFn()
			}
			sess.agent.Cancel()
			if sess.broker != nil {
				sess.broker.CancelActive()
			}
			sess.mu.Unlock()
		}
		if id != nil {
			s.writeResult(id, map[string]any{})
		}

	default:
		s.writeError(id, -32601, fmt.Sprintf("method not found: %s", method))
	}
}

func (s *Server) handleSessionNew(id any, params map[string]any) {
	cwd, _ := params["cwd"].(string)
	if cwd == "" || !filepath.IsAbs(cwd) {
		s.writeError(id, -32602, "cwd must be an existing absolute path")
		return
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		s.writeError(id, -32602, "cwd does not exist or is not a directory")
		return
	}

	s.sessMu.Lock()
	if len(s.sessions) >= MaxSessions {
		s.sessMu.Unlock()
		s.writeError(id, -32000, "maximum sessions per ACP process reached")
		return
	}
	s.sessMu.Unlock()

	sessDir, err := session.Create(session.CreateOptions{
		CWD:         cwd,
		Interactive: false,
		Project:     false, // ACP defaults to untrusted
		Overrides:   s.Overrides,
	})
	if err != nil {
		s.writeError(id, -32000, err.Error())
		return
	}
	sid := filepath.Base(sessDir)

	var clientMCP []map[string]any
	if rawArr, ok := params["mcpServers"].([]any); ok {
		for _, item := range rawArr {
			if m, ok := item.(map[string]any); ok {
				clientMCP = append(clientMCP, m)
			}
		}
	}

	globalMap := mcp.Servers(session.LoadSettings())
	globalNames := map[string]bool{}
	var allMCPNames []string
	for k := range globalMap {
		globalNames[k] = true
		allMCPNames = append(allMCPNames, k)
	}

	var broker *Broker
	if len(clientMCP) > 0 {
		broker, err = StartBroker(sessDir, clientMCP, globalNames)
		if err != nil {
			s.writeError(id, -32602, err.Error())
			return
		}
		allMCPNames = append(allMCPNames, broker.Names...)
	}

	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	hooks.Attach(ag, sessDir, cwd)
	if _, err := ag.Start(); err != nil {
		if broker != nil {
			_ = broker.Close()
		}
		s.writeError(id, -32000, err.Error())
		return
	}

	sess := &acpSession{
		id:       sid,
		dir:      sessDir,
		cwd:      cwd,
		agent:    ag,
		broker:   broker,
		mcpNames: allMCPNames,
		fresh:    true,
	}
	s.sessMu.Lock()
	s.sessions[sid] = sess
	s.sessMu.Unlock()

	s.writeResult(id, map[string]any{"sessionId": sid})
}

func (s *Server) handleSessionLoad(id any, params map[string]any) {
	sid, _ := params["sessionId"].(string)
	cwd, _ := params["cwd"].(string)
	sessDir := filepath.Join(session.SessionsDir(), sid)
	info := session.Info(sessDir)
	if info == nil {
		s.writeError(id, -32002, "session not found")
		return
	}
	savedCWD, _ := info["cwd"].(string)
	if cwd != "" && filepath.Clean(savedCWD) != filepath.Clean(cwd) {
		s.writeError(id, -32602, "cwd does not match saved session workdir")
		return
	}

	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	hooks.Attach(ag, sessDir, savedCWD)
	if _, err := ag.Start(); err != nil {
		s.writeError(id, -32000, err.Error())
		return
	}

	sess := &acpSession{
		id:         sid,
		dir:        sessDir,
		cwd:        savedCWD,
		agent:      ag,
		fresh:      len(ag.Items) == 0,
		mcpRefresh: true,
	}
	s.sessMu.Lock()
	s.sessions[sid] = sess
	s.sessMu.Unlock()

	// Replay session history as session/update notifications.
	for _, ev := range export.Timeline(sessDir) {
		switch ev["kind"] {
		case "assistant":
			s.notifyUpdate(sid, map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": ev["text"]},
			})
		case "reasoning":
			s.notifyUpdate(sid, map[string]any{
				"sessionUpdate": "agent_thought_chunk",
				"content":       map[string]any{"type": "text", "text": ev["text"]},
			})
		}
	}
	s.writeResult(id, map[string]any{"sessionId": sid})
}

func (s *Server) handleSessionPrompt(parentCtx context.Context, id any, params map[string]any) {
	sid, _ := params["sessionId"].(string)
	s.sessMu.Lock()
	sess := s.sessions[sid]
	s.sessMu.Unlock()
	if sess == nil {
		s.writeError(id, -32002, "unknown sessionId")
		return
	}

	sess.mu.Lock()
	if sess.busy {
		sess.mu.Unlock()
		s.writeError(id, -32000, "session already has an active prompt")
		return
	}
	ctx, cancel := context.WithCancel(parentCtx)
	sess.busy = true
	sess.cancelFn = cancel
	sess.mu.Unlock()

	defer func() {
		cancel()
		sess.mu.Lock()
		sess.busy = false
		sess.cancelFn = nil
		sess.mu.Unlock()
	}()

	var textParts []string
	var imgParts []map[string]any
	if promptArr, ok := params["prompt"].([]any); ok {
		for _, item := range promptArr {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			switch m["type"] {
			case "text":
				if txt, _ := m["text"].(string); txt != "" {
					textParts = append(textParts, txt)
				}
			case "resource_link":
				uri, _ := m["uri"].(string)
				name, _ := m["name"].(string)
				textParts = append(textParts, fmt.Sprintf("%s (%s)", name, uri))
			case "image":
				if len(imgParts) < attachments.ImagesMax {
					b64, _ := m["data"].(string)
					if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
						if prepped, mime, pErr := attachments.Prepare(raw, "acp-image", attachments.Budget(sess.agent.Cfg)); pErr == nil {
							imgParts = append(imgParts, map[string]any{
								"type":      "input_image",
								"image_url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(prepped),
							})
						}
					}
				}
			case "resource":
				if res, ok := m["resource"].(map[string]any); ok {
					if txt, _ := res["text"].(string); txt != "" {
						uri, _ := res["uri"].(string)
						textParts = append(textParts, fmt.Sprintf("Resource %s:\n%s", uri, txt))
					}
				}
			}
		}
	}
	userText := strings.Join(textParts, "\n")
	if sess.fresh {
		userText = session.ContextBlock(sess.cwd, false, sess.mcpNames, sess.agent.Shell) + userText
		sess.fresh = false
	} else if sess.mcpRefresh && len(sess.mcpNames) > 0 {
		userText = session.MCPContextNote(sess.mcpNames, session.OwnCommand()+" mcp") + "\n\n" + userText
		sess.mcpRefresh = false
	}

	toolCallCounter := 0
	var activeCallID string
	sess.agent.Observer = func(kind string, data map[string]any) {
		switch kind {
		case "stream":
			ev, _ := data["event"].(string)
			d, _ := data["data"].(map[string]any)
			if ev == "response.output_text.delta" {
				s.notifyUpdate(sid, map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": d["delta"]},
				})
			} else if ev == "response.reasoning_summary_text.delta" {
				s.notifyUpdate(sid, map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": d["delta"]},
				})
			}
		case "tool_start":
			toolCallCounter++
			activeCallID = fmt.Sprintf("call_%d", toolCallCounter)
			name, _ := data["name"].(string)
			s.notifyUpdate(sid, map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    activeCallID,
				"title":         name,
				"kind":          "execute",
				"status":        "in_progress",
				"rawInput":      data["args"],
			})
		case "tool_end":
			s.notifyUpdate(sid, map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    activeCallID,
				"status":        "completed",
				"rawOutput":     map[string]any{"output": data["result"]},
			})
		}
	}

	status, _, err := sess.agent.Submit(ctx, userText, imgParts, true, nil)
	stopReason := mapStopReason(status, err)
	s.writeResult(id, map[string]any{"stopReason": stopReason})
}

func mapStopReason(status string, err error) string {
	if err != nil || status == "interrupted" {
		return "cancelled"
	}
	switch status {
	case "replied", "done":
		return "end_turn"
	case "stopped_refusal":
		return "refusal"
	case "stopped_max_turns":
		return "max_turn_requests"
	case "context_full":
		return "max_tokens"
	default:
		return "end_turn"
	}
}
