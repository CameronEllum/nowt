package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPMCPClientAndRedirectRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir" {
			http.Redirect(w, r, "/mcp", http.StatusFound)
			return
		}
		var req jsonRPCMsg
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-abc")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": ProtocolVersion}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []any{map[string]any{"name": "echo", "description": "Echo text"}},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "pong"}},
				},
			})
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Redirect must be refused
	if _, err := OpenClient(ctx, "bad", map[string]any{"url": srv.URL + "/redir"}, 5*time.Second); err == nil {
		t.Fatal("expected redirect refusal")
	}

	c, err := OpenClient(ctx, "ok", map[string]any{"url": srv.URL + "/mcp"}, 5*time.Second)
	if err != nil {
		t.Fatalf("OpenClient failed: %v", err)
	}
	defer c.Close()

	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 || tools[0]["name"] != "echo" {
		t.Fatalf("unexpected tools: %+v err=%v", tools, err)
	}
	res, err := c.Call(ctx, "echo", map[string]any{"x": 1})
	if err != nil || strings.TrimSpace(ResultText(res)) != "pong" {
		t.Fatalf("unexpected Call result: %+v err=%v", res, err)
	}
}
