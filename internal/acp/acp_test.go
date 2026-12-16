package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestACPInitializeNewAndPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FREEHAND_HOME", home)
	t.Setenv("ACP_TEST_KEY", "sk-acp")

	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"model":  "gpt-6.1-sol",
			"output": []any{map[string]any{
				"type":    "message",
				"role":    "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "ACP reply"}},
			}},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		})
	}))
	defer modelSrv.Close()

	workDir := t.TempDir()
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":` + mustJSON(workDir) + `}}`,
	}, "\n") + "\n")
	var out bytes.Buffer
	srv := NewServer(map[string]any{
		"api_base":    modelSrv.URL,
		"api_key_env": "ACP_TEST_KEY",
		"stream":      false,
	}, in, &out)
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("ACP Run failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 RPC responses, got %d:\n%s", len(lines), out.String())
	}
	var r2 map[string]any
	_ = json.Unmarshal([]byte(lines[1]), &r2)
	res2, _ := r2["result"].(map[string]any)
	sid, _ := res2["sessionId"].(string)
	if sid == "" {
		t.Fatalf("missing sessionId in %s", lines[1])
	}

	// Re-open with session/load and send prompt
	in2 := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":` + mustJSON(sid) + `,"cwd":` + mustJSON(workDir) + `}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":` + mustJSON(sid) + `,"prompt":[{"type":"text","text":"hello"}]}}`,
	}, "\n") + "\n")
	// Note: Run() returns when stdin EOF arrives, so give prompt goroutine a moment via prompt directly or synchronous call.
	var out2 bytes.Buffer
	srv2 := NewServer(nil, in2, &out2)
	// Test handleSessionLoad and handleSessionPrompt directly for deterministic completion.
	srv2.handleSessionLoad(3, map[string]any{"sessionId": sid, "cwd": workDir})
	srv2.handleSessionPrompt(context.Background(), 4, map[string]any{
		"sessionId": sid,
		"prompt":    []any{map[string]any{"type": "text", "text": "hello"}},
	})
	if !strings.Contains(out2.String(), `"stopReason":"end_turn"`) {
		t.Fatalf("expected end_turn in ACP prompt response, got:\n%s", out2.String())
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
