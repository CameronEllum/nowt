package stats

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"freehand/internal/session"
)

type Summary struct {
	Harness          string  `json:"harness"`
	Sessions         int     `json:"sessions"`
	Calls            int     `json:"calls"`
	InputTokens      int64   `json:"input_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// Collect aggregates token usage over the last `days` across Freehand, Codex, and Claude Code logs.
func Collect(days int) []Summary {
	if days <= 0 {
		days = 7
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)

	fh := collectFreehand(cutoff)
	cx := collectCodex(cutoff)
	cc := collectClaude(cutoff)
	return []Summary{fh, cx, cc}
}

func collectFreehand(cutoff time.Time) Summary {
	out := Summary{Harness: "Freehand"}
	cutSec := float64(cutoff.Unix())
	for _, s := range session.AllSessions() {
		upd, _ := s["updated"].(float64)
		if upd < cutSec {
			continue
		}
		meta, _ := s["meta"].(map[string]any)
		if meta == nil {
			continue
		}
		out.Sessions++
		out.Calls += int(num(meta["model_calls"]))
		out.InputTokens += int64(num(meta["input_tokens"]))
		out.CachedTokens += int64(num(meta["cached_tokens"]))
		out.CacheWriteTokens += int64(num(meta["cache_write_tokens"]))
		out.OutputTokens += int64(num(meta["output_tokens"]))
		out.CostUSD += num(meta["cost_usd"])
	}
	return out
}

func collectCodex(cutoff time.Time) Summary {
	out := Summary{Harness: "Codex"}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	root := filepath.Join(home, ".codex", "sessions")
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") || !strings.HasPrefix(d.Name(), "rollout-") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		var lastTok map[string]any
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			var rec map[string]any
			if json.Unmarshal(sc.Bytes(), &rec) == nil {
				if payload, ok := rec["payload"].(map[string]any); ok && payload["type"] == "token_count" {
					lastTok = payload
				} else if rec["type"] == "token_count" {
					lastTok = rec
				}
			}
		}
		if lastTok != nil {
			out.Sessions++
			if infoMap, ok := lastTok["info"].(map[string]any); ok {
				if tot, ok := infoMap["total_token_usage"].(map[string]any); ok {
					out.InputTokens += int64(num(tot["input_tokens"]))
					out.CachedTokens += int64(num(tot["cached_input_tokens"]))
					out.OutputTokens += int64(num(tot["output_tokens"]))
				}
			}
		}
		return nil
	})
	return out
}

func collectClaude(cutoff time.Time) Summary {
	out := Summary{Harness: "Claude Code"}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	root := filepath.Join(home, ".claude", "projects")
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		seen := map[string]bool{}
		hasSess := false
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			var rec map[string]any
			if json.Unmarshal(sc.Bytes(), &rec) != nil {
				continue
			}
			msg, ok := rec["message"].(map[string]any)
			if !ok {
				continue
			}
			usage, ok := msg["usage"].(map[string]any)
			if !ok {
				continue
			}
			id, _ := msg["id"].(string)
			reqID, _ := rec["requestId"].(string)
			dedup := id + "::" + reqID
			if dedup != "::" && seen[dedup] {
				continue
			}
			seen[dedup] = true
			hasSess = true
			out.Calls++
			out.InputTokens += int64(num(usage["input_tokens"]))
			out.CachedTokens += int64(num(usage["cache_read_input_tokens"]))
			out.CacheWriteTokens += int64(num(usage["cache_creation_input_tokens"]))
			out.OutputTokens += int64(num(usage["output_tokens"]))
		}
		if hasSess {
			out.Sessions++
		}
		return nil
	})
	return out
}

func num(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}
