package limits

import (
	"bufio"
	"context"
	"encoding/json"
	"os/exec"
	"sync"
	"time"
)

type Window struct {
	ID          string  `json:"id"`
	UsedPercent float64 `json:"used_percent"`
	Minutes     int     `json:"minutes"`
	ResetsAt    float64 `json:"resets_at,omitempty"`
}

type Result struct {
	State   string   `json:"state"` // "ok" | "missing" | "signed_out" | "error"
	Plan    string   `json:"plan,omitempty"`
	Source  string   `json:"source,omitempty"`
	Windows []Window `json:"windows,omitempty"`
	Error   string   `json:"error,omitempty"`
}

var (
	cacheMu sync.Mutex
	cache   = map[string]cachedResult{}
)

type cachedResult struct {
	expires time.Time
	res     *Result
}

// Read probes service plan quotas (currently ChatGPT via `codex app-server` if installed), cached for 60s.
func Read(serviceID string, fresh bool) *Result {
	if serviceID != "chatgpt" {
		return nil
	}
	cacheMu.Lock()
	if !fresh {
		if ent, ok := cache[serviceID]; ok && time.Now().Before(ent.expires) {
			cacheMu.Unlock()
			return ent.res
		}
	}
	cacheMu.Unlock()

	res := probeCodexLimits()
	cacheMu.Lock()
	cache[serviceID] = cachedResult{expires: time.Now().Add(60 * time.Second), res: res}
	cacheMu.Unlock()
	return res
}

func probeCodexLimits() *Result {
	exe, err := exec.LookPath("codex")
	if err != nil {
		return &Result{State: "missing", Source: "codex"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "app-server")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return &Result{State: "error", Source: "codex", Error: err.Error()}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return &Result{State: "error", Source: "codex", Error: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return &Result{State: "error", Source: "codex", Error: err.Error()}
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	send := func(id int, method string) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": map[string]any{}})
		_, _ = stdin.Write(append(b, '\n'))
	}
	send(1, "initialize")
	send(2, "account/read")
	send(3, "account/rateLimits/read")

	sc := bufio.NewScanner(stdout)
	res := &Result{State: "ok", Source: "codex"}
	got2, got3 := false, false
	for sc.Scan() {
		var msg map[string]any
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		id, _ := msg["id"].(float64)
		if int(id) == 2 {
			got2 = true
			if r, ok := msg["result"].(map[string]any); ok {
				if plan, _ := r["plan"].(string); plan != "" {
					res.Plan = plan
				}
				if r["account"] == nil {
					res.State = "signed_out"
					return res
				}
			}
		} else if int(id) == 3 {
			got3 = true
			if r, ok := msg["result"].(map[string]any); ok {
				if ws, ok := r["windows"].([]any); ok {
					for _, rawW := range ws {
						if wm, ok := rawW.(map[string]any); ok {
							var w Window
							w.ID, _ = wm["id"].(string)
							w.UsedPercent, _ = wm["used_percent"].(float64)
							if m, ok := wm["minutes"].(float64); ok {
								w.Minutes = int(m)
							}
							w.ResetsAt, _ = wm["resets_at"].(float64)
							res.Windows = append(res.Windows, w)
						}
					}
				}
			}
		}
		if got2 && got3 {
			break
		}
	}
	if !got2 && !got3 {
		return &Result{State: "error", Source: "codex", Error: "no response from codex app-server"}
	}
	return res
}

// Install is a no-op stub returning guidance when codex CLI is missing.
func Install(serviceID string) map[string]any {
	return map[string]any{"ok": false, "message": "Install Codex CLI (`npm i -g @openai/codex`) to inspect ChatGPT plan quotas."}
}
