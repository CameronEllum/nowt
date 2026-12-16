package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"freehand/internal/mcp"
	"freehand/internal/platform"
)

const MaxSessionServers = 64

// Broker hosts session-scoped ACP MCP servers in-memory without writing secrets to disk.
type Broker struct {
	SessionDir string
	Endpoint   *platform.LocalEndpoint
	Lock       *platform.FileLock
	Names      []string
	Removed    []string

	mu      sync.Mutex
	servers map[string]map[string]any
	busy    map[string]bool
	active  map[string]context.CancelFunc
}

func StartBroker(sessionDir string, clientServers []map[string]any, globalNames map[string]bool) (*Broker, error) {
	if len(clientServers) > MaxSessionServers {
		return nil, fmt.Errorf("too many MCP servers (%d > %d)", len(clientServers), MaxSessionServers)
	}
	lockPath := filepath.Join(sessionDir, ".state", "acp.lock")
	lock, err := platform.LockFile(lockPath, false, true)
	if err != nil {
		return nil, fmt.Errorf("session ACP lock busy: %w", err)
	}

	sockDir, err := os.MkdirTemp("", "freehand-acp-*")
	if err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	sockPath := filepath.Join(sockDir, "mcp.sock")
	ep, err := platform.ListenLocal(sockPath)
	if err != nil {
		_ = os.RemoveAll(sockDir)
		_ = lock.Unlock()
		return nil, err
	}

	b := &Broker{
		SessionDir: sessionDir,
		Endpoint:   ep,
		Lock:       lock,
		servers:    map[string]map[string]any{},
		busy:       map[string]bool{},
		active:     map[string]context.CancelFunc{},
	}

	for _, raw := range clientServers {
		name, _ := raw["name"].(string)
		if !mcp.ServerNameRe.MatchString(name) {
			_ = b.Close()
			return nil, fmt.Errorf("invalid ACP MCP server name %q", name)
		}
		if globalNames[name] {
			_ = b.Close()
			return nil, fmt.Errorf("ACP MCP server name %q collides with global MCP server", name)
		}
		typ, _ := raw["type"].(string)
		spec := map[string]any{"_literal": true}
		switch typ {
		case "stdio", "":
			cmd, _ := raw["command"].(string)
			if cmd == "" {
				_ = b.Close()
				return nil, fmt.Errorf("MCP server %q missing command", name)
			}
			spec["command"] = cmd
			if args, ok := raw["args"].([]any); ok {
				spec["args"] = args
			}
			if env, ok := raw["env"].(map[string]any); ok {
				spec["env"] = env
			} else if envArr, ok := raw["env"].([]any); ok {
				envMap := map[string]any{}
				for _, item := range envArr {
					if em, ok := item.(map[string]any); ok {
						if ek, _ := em["name"].(string); ek != "" {
							envMap[ek] = em["value"]
						}
					}
				}
				spec["env"] = envMap
			}
		case "http":
			u, _ := raw["url"].(string)
			if u == "" {
				_ = b.Close()
				return nil, fmt.Errorf("MCP server %q missing url", name)
			}
			spec["url"] = u
			if hdrs, ok := raw["headers"].(map[string]any); ok {
				spec["headers"] = hdrs
			}
		case "sse":
			_ = b.Close()
			return nil, fmt.Errorf("legacy sse MCP transport is not supported in ACP (use http or stdio)")
		default:
			_ = b.Close()
			return nil, fmt.Errorf("unsupported ACP MCP transport %q", typ)
		}
		b.servers[name] = spec
		b.Names = append(b.Names, name)
	}

	// Write non-secret metadata only (.state/acp-mcp.json).
	meta := map[string]any{
		"socket":  sockPath,
		"names":   b.Names,
		"removed": b.Removed,
	}
	rawMeta, _ := json.MarshalIndent(meta, "", " ")
	_ = platform.AtomicWriteFile(filepath.Join(sessionDir, ".state", "acp-mcp.json"), append(rawMeta, '\n'), 0o600)

	go b.serve()
	return b, nil
}

func (b *Broker) serve() {
	sem := make(chan struct{}, 32)
	for {
		conn, err := b.Endpoint.Listener.Accept()
		if err != nil {
			return
		}
		sem <- struct{}{}
		go func(c net.Conn) {
			defer func() {
				<-sem
				_ = c.Close()
			}()
			b.handleConn(c)
		}(conn)
	}
}

func (b *Broker) handleConn(c net.Conn) {
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		Server string         `json:"server"`
		Op     string         `json:"op"`
		Tool   string         `json:"tool"`
		Args   map[string]any `json:"args"`
	}
	if err := json.Unmarshal(line, &req); err != nil {
		writeBrokerJSON(c, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	b.mu.Lock()
	spec, ok := b.servers[req.Server]
	if !ok {
		b.mu.Unlock()
		writeBrokerJSON(c, map[string]any{"ok": false, "error": fmt.Sprintf("unknown ACP MCP server %q", req.Server)})
		return
	}
	if b.busy[req.Server] {
		b.mu.Unlock()
		writeBrokerJSON(c, map[string]any{"ok": false, "error": fmt.Sprintf("MCP server %q is busy", req.Server)})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcp.DefaultTimeout)
	b.busy[req.Server] = true
	b.active[req.Server] = cancel
	b.mu.Unlock()

	defer func() {
		cancel()
		b.mu.Lock()
		delete(b.busy, req.Server)
		delete(b.active, req.Server)
		b.mu.Unlock()
	}()

	client, err := mcp.OpenClient(ctx, req.Server, spec, mcp.DefaultTimeout)
	if err != nil {
		writeBrokerJSON(c, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer client.Close()

	switch req.Op {
	case "tools":
		tools, err := client.Tools(ctx)
		if err != nil {
			writeBrokerJSON(c, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeBrokerJSON(c, map[string]any{"ok": true, "tools": tools})
	case "call":
		res, err := client.Call(ctx, req.Tool, req.Args)
		if err != nil {
			writeBrokerJSON(c, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeBrokerJSON(c, map[string]any{"ok": true, "result": res})
	default:
		writeBrokerJSON(c, map[string]any{"ok": false, "error": "unknown op"})
	}
}

func writeBrokerJSON(c net.Conn, v any) {
	b, _ := json.Marshal(v)
	_, _ = c.Write(append(b, '\n'))
}

// CancelActive cancels any running MCP server calls.
func (b *Broker) CancelActive() {
	if b == nil {
		return
	}
	b.mu.Lock()
	for _, cancel := range b.active {
		cancel()
	}
	b.mu.Unlock()
}

func (b *Broker) Close() error {
	if b == nil {
		return nil
	}
	b.CancelActive()
	if b.Endpoint != nil {
		dir := filepath.Dir(b.Endpoint.AddrPath)
		_ = b.Endpoint.Close()
		_ = os.RemoveAll(dir)
	}
	_ = os.Remove(filepath.Join(b.SessionDir, ".state", "acp-mcp.json"))
	if b.Lock != nil {
		_ = b.Lock.Unlock()
	}
	return nil
}
