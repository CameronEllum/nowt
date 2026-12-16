package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"freehand/internal/platform"
	fhruntime "freehand/internal/runtime"
	"os/exec"
)

const (
	ProtocolVersion = "2025-06-18"
	DefaultTimeout  = 120 * time.Second
	MaxToolPages    = 50
)

var (
	ServerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	extSanitize  = regexp.MustCompile(`[^a-z0-9]`)
	envVarRe     = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

type McpError struct {
	Message string
}

func (e *McpError) Error() string { return e.Message }

// Servers returns configured mcp_servers from settings map.
func Servers(settings map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	raw, _ := settings["mcp_servers"].(map[string]any)
	for k, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out
}

// Describe returns a human-readable summary of a server spec.
func Describe(spec map[string]any) string {
	if u, _ := spec["url"].(string); u != "" {
		return u
	}
	cmd, _ := spec["command"].(string)
	var args []string
	if rawArgs, ok := spec["args"].([]any); ok {
		for _, a := range rawArgs {
			if s, ok := a.(string); ok {
				args = append(args, s)
			}
		}
	}
	if len(args) > 0 {
		return cmd + " " + strings.Join(args, " ")
	}
	return cmd
}

// ExpandString substitutes ${VAR} from os.Environ unless literal is true.
func ExpandString(s string, literal bool) string {
	if literal {
		return s
	}
	return envVarRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := envVarRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		return os.Getenv(sub[1])
	})
}

type Client interface {
	Tools(ctx context.Context) ([]map[string]any, error)
	Call(ctx context.Context, tool string, args map[string]any) (map[string]any, error)
	Close() error
}

// OpenClient connects to an MCP server (HTTP, persistent daemon, or stdio).
func OpenClient(ctx context.Context, name string, spec map[string]any, timeout time.Duration) (Client, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if sock, _ := spec["_acp_socket"].(string); sock != "" {
		srvName, _ := spec["_acp_name"].(string)
		if srvName == "" {
			srvName = name
		}
		return &acpBrokerClient{sockPath: sock, name: srvName, timeout: timeout}, nil
	}
	if u, _ := spec["url"].(string); u != "" {
		return openHTTPClient(ctx, name, spec, timeout)
	}
	if pers, _ := spec["persistent"].(bool); pers {
		return openPersistentClient(ctx, name, spec, timeout)
	}
	return openStdioClient(ctx, name, spec, timeout)
}

// ---- Stdio Client ----

type stdioClient struct {
	name    string
	cmd     *exec.Cmd
	pg      *platform.ProcessGroup
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	mu      sync.Mutex
	nextID  atomic.Int64
	pending map[int64]chan jsonRPCMsg
	pendMu  sync.Mutex
	stderr  []string
	errMu   sync.Mutex
	closed  chan struct{}
}

type jsonRPCMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func openStdioClient(ctx context.Context, name string, spec map[string]any, timeout time.Duration) (*stdioClient, error) {
	cmdName, _ := spec["command"].(string)
	if cmdName == "" {
		return nil, &McpError{Message: "missing command"}
	}
	var args []string
	switch v := spec["args"].(type) {
	case []string:
		args = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				args = append(args, s)
			}
		}
	}
	literal, _ := spec["_literal"].(bool)
	envMap := fhruntime.EnvironMap()
	if rawEnv, ok := spec["env"].(map[string]any); ok {
		for k, v := range rawEnv {
			if s, ok := v.(string); ok {
				envMap[k] = ExpandString(s, literal)
			}
		}
	} else if strEnv, ok := spec["env"].(map[string]string); ok {
		for k, v := range strEnv {
			envMap[k] = ExpandString(v, literal)
		}
	}
	var envList []string
	for k, v := range envMap {
		envList = append(envList, k+"="+v)
	}

	cmd := exec.Command(cmdName, args...)
	cmd.Env = envList
	if cwd, _ := spec["cwd"].(string); cwd != "" {
		cmd.Dir = cwd
	}
	platform.PrepareProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return nil, &McpError{Message: fmt.Sprintf("could not start %s: %v", cmdName, err)}
	}
	pg, _ := platform.AttachProcessGroup(cmd)

	c := &stdioClient{
		name:    name,
		cmd:     cmd,
		pg:      pg,
		stdin:   stdin,
		stdout:  bufio.NewReaderSize(stdoutPipe, 1024*1024),
		pending: map[int64]chan jsonRPCMsg{},
		closed:  make(chan struct{}),
	}
	go c.drainStderr(stderrPipe)
	go c.readLoop()

	initCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := c.rpc(initCtx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "freehand", "version": fhruntime.Version},
	}); err != nil {
		_ = c.Close()
		return nil, err
	}
	_ = c.notify("notifications/initialized", map[string]any{})
	return c, nil
}

func (c *stdioClient) drainStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if len(line) > 2000 {
			line = line[:2000]
		}
		c.errMu.Lock()
		c.stderr = append(c.stderr, line)
		if len(c.stderr) > 40 {
			c.stderr = c.stderr[len(c.stderr)-40:]
		}
		c.errMu.Unlock()
	}
}

func (c *stdioClient) readLoop() {
	defer close(c.closed)
	for {
		line, err := c.stdout.ReadBytes('\n')
		if len(line) > 0 {
			var msg jsonRPCMsg
			if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil {
				if msg.Method != "" && msg.ID != nil {
					// Server-to-client request: reply {} to ping, -32601 to everything else.
					c.handleServerRequest(msg)
				} else if msg.ID != nil {
					if idNum, ok := msg.ID.(float64); ok {
						c.pendMu.Lock()
						ch := c.pending[int64(idNum)]
						delete(c.pending, int64(idNum))
						c.pendMu.Unlock()
						if ch != nil {
							ch <- msg
						}
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (c *stdioClient) handleServerRequest(msg jsonRPCMsg) {
	var reply map[string]any
	if msg.Method == "ping" {
		reply = map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}}
	} else {
		reply = map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"error":   map[string]any{"code": -32601, "message": "method not supported"},
		}
	}
	b, _ := json.Marshal(reply)
	c.mu.Lock()
	_, _ = c.stdin.Write(append(b, '\n'))
	c.mu.Unlock()
}

func (c *stdioClient) notify(method string, params any) error {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	c.mu.Lock()
	_, wErr := c.stdin.Write(append(b, '\n'))
	c.mu.Unlock()
	return wErr
}

func (c *stdioClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan jsonRPCMsg, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	_, wErr := c.stdin.Write(append(b, '\n'))
	c.mu.Unlock()
	if wErr != nil {
		return nil, &McpError{Message: fmt.Sprintf("write to MCP server %s failed: %v", c.name, wErr)}
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, &McpError{Message: fmt.Sprintf("%s (%d)", resp.Error.Message, resp.Error.Code)}
		}
		return resp.Result, nil
	case <-c.closed:
		c.errMu.Lock()
		tail := strings.Join(c.stderr, "\n")
		c.errMu.Unlock()
		if tail != "" {
			return nil, &McpError{Message: fmt.Sprintf("MCP server %s closed stdout:\n%s", c.name, tail)}
		}
		return nil, &McpError{Message: fmt.Sprintf("MCP server %s exited unexpectedly", c.name)}
	case <-ctx.Done():
		return nil, &McpError{Message: fmt.Sprintf("MCP %s timed out: %v", method, ctx.Err())}
	}
}

func (c *stdioClient) Tools(ctx context.Context) ([]map[string]any, error) {
	return paginateTools(ctx, func(cursor string) (json.RawMessage, error) {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		return c.rpc(ctx, "tools/list", params)
	})
}

func (c *stdioClient) Call(ctx context.Context, tool string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *stdioClient) Close() error {
	_ = c.stdin.Close()
	if c.pg != nil {
		_ = c.pg.Terminate(time.Second)
		_ = c.pg.Close()
	}
	_ = c.cmd.Wait()
	return nil
}

// ---- HTTP Streamable Client ----

type httpClient struct {
	name      string
	url       string
	headers   map[string]string
	sessionID string
	client    *http.Client
	nextID    atomic.Int64
}

func openHTTPClient(ctx context.Context, name string, spec map[string]any, timeout time.Duration) (*httpClient, error) {
	rawURL, _ := spec["url"].(string)
	literal, _ := spec["_literal"].(bool)
	hdrs := map[string]string{}
	if rawH, ok := spec["headers"].(map[string]any); ok {
		for k, v := range rawH {
			if s, ok := v.(string); ok {
				hdrs[k] = ExpandString(s, literal)
			}
		}
	} else if strH, ok := spec["headers"].(map[string]string); ok {
		for k, v := range strH {
			hdrs[k] = ExpandString(v, literal)
		}
	}
	c := &httpClient{
		name:    name,
		url:     rawURL,
		headers: hdrs,
		client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("MCP HTTP client refuses redirects to protect authorization headers")
			},
		},
	}
	if _, err := c.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "freehand", "version": fhruntime.Version},
	}); err != nil {
		return nil, err
	}
	_ = c.notify(ctx, "notifications/initialized", map[string]any{})
	return c, nil
}

func (c *httpClient) notify(ctx context.Context, method string, params any) error {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	c.setHeaders(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *httpClient) setHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
}

func (c *httpClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c.setHeaders(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.sessionID = sid
	}
	if resp.StatusCode >= 400 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &McpError{Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr)))}
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		var result json.RawMessage
		var rpcErr error
		_ = fhruntime.ReadSSE(ctx, resp.Body, nil, func(ev fhruntime.SSEEvent) error {
			if ev.Data == "" {
				return nil
			}
			var msg jsonRPCMsg
			if json.Unmarshal([]byte(ev.Data), &msg) == nil && msg.ID != nil {
				if msg.Error != nil {
					rpcErr = &McpError{Message: fmt.Sprintf("%s (%d)", msg.Error.Message, msg.Error.Code)}
					return rpcErr
				}
				result = msg.Result
				return errors.New("done")
			}
			return nil
		})
		if rpcErr != nil {
			return nil, rpcErr
		}
		if len(result) == 0 {
			return nil, &McpError{Message: "SSE response ended without result"}
		}
		return result, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	var msg jsonRPCMsg
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	if msg.Error != nil {
		return nil, &McpError{Message: fmt.Sprintf("%s (%d)", msg.Error.Message, msg.Error.Code)}
	}
	return msg.Result, nil
}

func (c *httpClient) Tools(ctx context.Context) ([]map[string]any, error) {
	return paginateTools(ctx, func(cursor string) (json.RawMessage, error) {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		return c.rpc(ctx, "tools/list", params)
	})
}

func (c *httpClient) Call(ctx context.Context, tool string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *httpClient) Close() error { return nil }

func paginateTools(ctx context.Context, fetch func(cursor string) (json.RawMessage, error)) ([]map[string]any, error) {
	var all []map[string]any
	cursor := ""
	seen := map[string]bool{}
	for page := 0; page < MaxToolPages; page++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw, err := fetch(cursor)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []map[string]any `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" || seen[res.NextCursor] {
			break
		}
		seen[res.NextCursor] = true
		cursor = res.NextCursor
	}
	return all, nil
}

// ResultText formats an MCP tools/call result into human/model-readable text, saving binary image/audio parts to temp files.
func ResultText(res map[string]any) string {
	var parts []string
	if content, ok := res["content"].([]any); ok {
		for _, item := range content {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			typ, _ := m["type"].(string)
			switch typ {
			case "text":
				if txt, _ := m["text"].(string); txt != "" {
					parts = append(parts, txt)
				}
			case "image", "audio":
				b64, _ := m["data"].(string)
				mime, _ := m["mimeType"].(string)
				if data, err := base64.StdEncoding.DecodeString(b64); err == nil {
					ext := "bin"
					if _, sub, ok := strings.Cut(strings.ToLower(mime), "/"); ok {
						sub = extSanitize.ReplaceAllString(strings.SplitN(sub, "+", 2)[0], "")
						if len(sub) >= 1 && len(sub) <= 10 {
							ext = sub
						}
					}
					if f, err := os.CreateTemp("", "freehand-mcp-*."+ext); err == nil {
						_, _ = f.Write(data)
						_ = f.Close()
						parts = append(parts, fmt.Sprintf("[%s saved to %s]", typ, f.Name()))
					}
				}
			case "resource":
				if rMap, ok := m["resource"].(map[string]any); ok {
					uri, _ := rMap["uri"].(string)
					txt, _ := rMap["text"].(string)
					if txt != "" {
						parts = append(parts, fmt.Sprintf("[resource %s]\n%s", uri, txt))
					} else {
						parts = append(parts, fmt.Sprintf("[resource %s]", uri))
					}
				}
			case "resource_link":
				uri, _ := m["uri"].(string)
				name, _ := m["name"].(string)
				parts = append(parts, fmt.Sprintf("[resource_link %s %s]", name, uri))
			}
		}
	}
	if len(parts) == 0 {
		if sc, ok := res["structuredContent"]; ok && sc != nil {
			if b, err := json.MarshalIndent(sc, "", "  "); err == nil {
				parts = append(parts, string(b))
			}
		}
	}
	return strings.Join(parts, "\n")
}

func SpecSignature(spec map[string]any) string {
	literal, _ := spec["_literal"].(bool)
	norm := map[string]any{
		"command": spec["command"],
		"args":    spec["args"],
		"cwd":     spec["cwd"],
	}
	if rawEnv, ok := spec["env"].(map[string]any); ok {
		keys := make([]string, 0, len(rawEnv))
		for k := range rawEnv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		expanded := map[string]string{}
		for _, k := range keys {
			if s, ok := rawEnv[k].(string); ok {
				expanded[k] = ExpandString(s, literal)
			}
		}
		norm["env"] = expanded
	}
	b, _ := json.Marshal(norm)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

func SocketPath(name string, spec map[string]any) string {
	short := regexp.MustCompile(`[^A-Za-z0-9_-]`).ReplaceAllString(name, "-")
	if len(short) > 24 {
		short = short[:24]
	}
	sig := SpecSignature(spec)
	dir := filepath.Join(platform.FreehandHome(), "mcp")
	p := filepath.Join(dir, fmt.Sprintf("%s-%s.sock", short, sig))
	if len(p) > 96 {
		p = filepath.Join(os.TempDir(), fmt.Sprintf("fh-mcp-%d-%s.sock", os.Getuid(), sig))
	}
	return p
}
