package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"freehand/internal/platform"
	"freehand/internal/session"
)

const DaemonIdleTimeout = 300 * time.Second

type daemonReq struct {
	Op   string         `json:"op"` // "ping" | "tools" | "call" | "stop"
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
}

type daemonResp struct {
	OK     bool             `json:"ok"`
	Tools  []map[string]any `json:"tools,omitempty"`
	Result map[string]any   `json:"result,omitempty"`
	Error  string           `json:"error,omitempty"`
}

// ServeDaemon runs a persistent stdio MCP daemon listening on a local IPC endpoint.
func ServeDaemon(name string, spec map[string]any) error {
	sockPath := SocketPath(name, spec)
	ep, err := platform.ListenLocal(sockPath)
	if err != nil {
		return err
	}
	defer ep.Close()

	client, err := openStdioClient(context.Background(), name, spec, DefaultTimeout)
	if err != nil {
		return err
	}
	defer client.Close()

	var activityMu sync.Mutex
	lastActive := time.Now()
	touch := func() {
		activityMu.Lock()
		lastActive = time.Now()
		activityMu.Unlock()
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = ep.Close()
		})
	}

	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-t.C:
				activityMu.Lock()
				idle := time.Since(lastActive)
				activityMu.Unlock()
				if idle >= DaemonIdleTimeout {
					shutdown()
					return
				}
			}
		}
	}()

	var rpcMu sync.Mutex
	for {
		conn, err := ep.Listener.Accept()
		if err != nil {
			select {
			case <-stopCh:
				return nil
			default:
				return err
			}
		}
		touch()
		go func(c net.Conn) {
			defer c.Close()
			line, err := bufio.NewReader(c).ReadBytes('\n')
			if err != nil {
				return
			}
			var req daemonReq
			if err := json.Unmarshal(line, &req); err != nil {
				writeDaemonResp(c, daemonResp{Error: err.Error()})
				return
			}
			touch()
			ctx, cancel := context.WithTimeout(context.Background(), DefaultTimeout)
			defer cancel()

			switch req.Op {
			case "ping":
				writeDaemonResp(c, daemonResp{OK: true})
			case "stop":
				writeDaemonResp(c, daemonResp{OK: true})
				shutdown()
			case "tools":
				rpcMu.Lock()
				tools, err := client.Tools(ctx)
				rpcMu.Unlock()
				if err != nil {
					writeDaemonResp(c, daemonResp{Error: err.Error()})
					return
				}
				writeDaemonResp(c, daemonResp{OK: true, Tools: tools})
			case "call":
				rpcMu.Lock()
				res, err := client.Call(ctx, req.Tool, req.Args)
				rpcMu.Unlock()
				if err != nil {
					writeDaemonResp(c, daemonResp{Error: err.Error()})
					return
				}
				writeDaemonResp(c, daemonResp{OK: true, Result: res})
			default:
				writeDaemonResp(c, daemonResp{Error: "unknown op"})
			}
		}(conn)
	}
}

func writeDaemonResp(c net.Conn, r daemonResp) {
	b, _ := json.Marshal(r)
	_, _ = c.Write(append(b, '\n'))
}

type persistentClient struct {
	name     string
	sockPath string
	timeout  time.Duration
}

func openPersistentClient(ctx context.Context, name string, spec map[string]any, timeout time.Duration) (Client, error) {
	sockPath := SocketPath(name, spec)
	pc := &persistentClient{name: name, sockPath: sockPath, timeout: timeout}
	if _, err := pc.roundTrip(ctx, daemonReq{Op: "ping"}); err == nil {
		return pc, nil
	}

	// Spawn `freehand mcp _daemon <name>` in the background.
	exe, err := os.Executable()
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	cmd := exec.Command(exe, "mcp", "_daemon", name)
	platform.PrepareDetached(cmd)
	_ = cmd.Start()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := pc.roundTrip(ctx, daemonReq{Op: "ping"}); err == nil {
			return pc, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, &McpError{Message: fmt.Sprintf("persistent MCP daemon for %s did not start", name)}
}

func (p *persistentClient) roundTrip(ctx context.Context, req daemonReq) (*daemonResp, error) {
	conn, err := platform.DialLocal(p.sockPath, 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if p.timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(p.timeout))
	}
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp daemonResp
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, &McpError{Message: resp.Error}
	}
	return &resp, nil
}

func (p *persistentClient) Tools(ctx context.Context) ([]map[string]any, error) {
	resp, err := p.roundTrip(ctx, daemonReq{Op: "tools"})
	if err != nil {
		return nil, err
	}
	return resp.Tools, nil
}

func (p *persistentClient) Call(ctx context.Context, tool string, args map[string]any) (map[string]any, error) {
	resp, err := p.roundTrip(ctx, daemonReq{Op: "call", Tool: tool, Args: args})
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

func (p *persistentClient) Close() error { return nil }

type acpBrokerClient struct {
	sockPath string
	name     string
	timeout  time.Duration
}

type acpBrokerReq struct {
	Server string         `json:"server"`
	Op     string         `json:"op"`
	Tool   string         `json:"tool,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
}

func (a *acpBrokerClient) roundTrip(req acpBrokerReq) (*daemonResp, error) {
	conn, err := platform.DialLocal(a.sockPath, 2*time.Second)
	if err != nil {
		return nil, &McpError{Message: fmt.Sprintf("ACP MCP broker unavailable: %v", err)}
	}
	defer conn.Close()
	if a.timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(a.timeout))
	}
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	var resp daemonResp
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, &McpError{Message: err.Error()}
	}
	if !resp.OK {
		return nil, &McpError{Message: resp.Error}
	}
	return &resp, nil
}

func (a *acpBrokerClient) Tools(_ context.Context) ([]map[string]any, error) {
	r, err := a.roundTrip(acpBrokerReq{Server: a.name, Op: "tools"})
	if err != nil {
		return nil, err
	}
	return r.Tools, nil
}

func (a *acpBrokerClient) Call(_ context.Context, tool string, args map[string]any) (map[string]any, error) {
	r, err := a.roundTrip(acpBrokerReq{Server: a.name, Op: "call", Tool: tool, Args: args})
	if err != nil {
		return nil, err
	}
	return r.Result, nil
}

func (a *acpBrokerClient) Close() error { return nil }

// MergeSessionServers merges global mcp_servers with ACP session-scoped broker servers if FREEHAND_SESSION is set.
func MergeSessionServers(settings map[string]any) map[string]map[string]any {
	out := Servers(settings)
	sessDir := os.Getenv("FREEHAND_SESSION")
	if sessDir == "" {
		return out
	}
	raw, err := os.ReadFile(filepath.Join(sessDir, ".state", "acp-mcp.json"))
	if err != nil {
		return out
	}
	var desc struct {
		Socket  string   `json:"socket"`
		Names   []string `json:"names"`
		Removed []string `json:"removed"`
	}
	if json.Unmarshal(raw, &desc) != nil {
		return out
	}
	removed := map[string]bool{}
	for _, r := range desc.Removed {
		removed[r] = true
		delete(out, r)
	}
	for _, n := range desc.Names {
		if !removed[n] {
			out[n] = map[string]any{"_acp_socket": desc.Socket, "_acp_name": n}
		}
	}
	_ = session.SessionsDir
	return out
}
