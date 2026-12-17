package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nowt/internal/session"
)

func TestServerSecurityAndAPI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)
	t.Setenv("OPENAI_API_KEY", "test-key")
	work := t.TempDir()

	// Spin up an offline OpenAI Chat Completions fake
	fakeModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello from fake model"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":5}}`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte("data: " + c + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer fakeModel.Close()

	// Configure config.json to point to fake Chat Completions provider
	cfgDir := home
	cfg := map[string]any{
		"api_base": fakeModel.URL,
		"model":    "gpt-test",
		"provider": "openai-chat",
	}
	rawCfg, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), rawCfg, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	session.SetTrust(work, true)

	srv, err := NewServer(work, 0)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	go func() { _ = srv.Serve() }()
	defer srv.Close()

	baseURL := "http://" + srv.Addr
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. DNS rebinding guard: evil Host header -> 403
	req, _ := http.NewRequest("GET", baseURL+"/api/state", nil)
	req.Host = "evil.example:8080"
	req.Header.Set("Authorization", "Bearer "+srv.Hub.Token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("host guard request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Host header, got %d", resp.StatusCode)
	}

	// 2. CSRF Origin guard: evil Origin on POST -> 403
	req, _ = http.NewRequest("POST", baseURL+"/api/sessions", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer "+srv.Hub.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("origin guard request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin header, got %d", resp.StatusCode)
	}

	// 3. Bearer token guard: missing token -> 403
	resp, err = client.Get(baseURL + "/api/state")
	if err != nil {
		t.Fatalf("unauth request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for missing bearer token, got %d", resp.StatusCode)
	}

	// 4. Root static UI is absent (API-only server) and /api/ping works with Bearer auth
	resp, err = client.Get(baseURL + "/?token=" + srv.Hub.Token)
	if err != nil {
		t.Fatalf("root GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthenticated root GET, got status=%d", resp.StatusCode)
	}

	// Helper for authorized JSON API calls
	doJSON := func(method, path string, body any) (int, map[string]any) {
		var rBody io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rBody = bytes.NewReader(b)
		}
		r, _ := http.NewRequest(method, baseURL+path, rBody)
		r.Header.Set("Authorization", "Bearer "+srv.Hub.Token)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)
		return res.StatusCode, parsed
	}

	st, _ := doJSON("GET", "/", nil)
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 on authorized GET /, got %d", st)
	}
	st, ping := doJSON("GET", "/api/ping", nil)
	if st != http.StatusOK || ping["version"] == nil {
		t.Fatalf("unexpected /api/ping: %d %v", st, ping)
	}

	// 5. Malformed JSON POST -> 400 invalid_json
	req, _ = http.NewRequest("POST", baseURL+"/api/settings", strings.NewReader("{bad json"))
	req.Header.Set("Authorization", "Bearer "+srv.Hub.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("malformed json post failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on malformed JSON POST, got %d", resp.StatusCode)
	}

	// 6. /api/state, /api/auth/plugins, /api/workbench/health
	var state, plugins, health map[string]any
	st, state = doJSON("GET", "/api/state", nil)
	if st != 200 || state["cwd"] == nil {
		t.Fatalf("unexpected /api/state: %d %v", st, state)
	}
	st, plugins = doJSON("GET", "/api/auth/plugins", nil)
	if st != 200 || plugins["plugins"] == nil {
		t.Fatalf("unexpected /api/auth/plugins: %d %v", st, plugins)
	}
	st, health = doJSON("GET", "/api/workbench/health", nil)
	if st != 200 || health["config_ok"] != true || health["version"] == nil {
		t.Fatalf("unexpected /api/workbench/health: %d %v", st, health)
	}

	// 6. Create session -> attach SSE -> send message -> verify reply event
	st, created := doJSON("POST", "/api/sessions", map[string]any{"cwd": work})
	if st != 201 && st != 200 {
		t.Fatalf("POST /api/sessions failed: %d %v", st, created)
	}
	sid, _ := created["id"].(string)
	if sid == "" {
		t.Fatalf("missing session id in %v", created)
	}
	st, tickRes := doJSON("GET", "/api/ticket?scope=/api/sessions/"+sid+"/", nil)
	if st != 200 {
		t.Fatalf("GET /api/ticket failed: %d %v", st, tickRes)
	}
	ticket, _ := tickRes["ticket"].(string)
	if ticket == "" {
		t.Fatalf("missing ticket in %v", tickRes)
	}

	sseResp, err := http.Get(baseURL + "/api/sessions/" + sid + "/events?ticket=" + ticket)
	if err != nil {
		t.Fatalf("SSE GET failed: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != 200 {
		t.Fatalf("expected 200 on SSE, got %d", sseResp.StatusCode)
	}

	st, msgRes := doJSON("POST", "/api/sessions/"+sid+"/message", map[string]any{
		"text": "Say hi",
	})
	if st != 200 && st != 202 {
		t.Fatalf("POST /message failed: %d %v", st, msgRes)
	}

	// Read SSE lines until reply/idle or timeout
	doneCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		var buf strings.Builder
		for scanner.Scan() {
			line := scanner.Text()
			buf.WriteString(line + "\n")
			if strings.Contains(buf.String(), "Hello from fake model") {
				doneCh <- buf.String()
				return
			}
		}
		doneCh <- buf.String()
	}()

	select {
	case got := <-doneCh:
		if !strings.Contains(got, "Hello from fake model") {
			t.Fatalf("expected SSE stream to include fake model reply, got:\n%s", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for SSE reply event")
	}
}
