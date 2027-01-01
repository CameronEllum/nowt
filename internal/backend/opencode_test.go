package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSessionMapLinkResolveAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backend_sessions.json")
	sm := LoadSessionMap(path)

	if err := sm.Link("moor-9x", "opencode", "ses_aaa"); err != nil {
		t.Fatal(err)
	}
	if err := sm.Link("pine-4k", "opencode", "ses_bbb"); err != nil {
		t.Fatal(err)
	}
	if got := sm.RemoteID("moor-9x", "opencode"); got != "ses_aaa" {
		t.Fatalf("expected ses_aaa, got %q", got)
	}
	if got := sm.ShortID("opencode", "ses_bbb"); got != "pine-4k" {
		t.Fatalf("expected pine-4k, got %q", got)
	}

	// Reload from disk and verify persistence + resolution by word and 2-char suffix.
	sm2 := LoadSessionMap(path)
	sid, rid, err := sm2.ResolveShortID("moor", "opencode")
	if err != nil || sid != "moor-9x" || rid != "ses_aaa" {
		t.Fatalf("ResolveShortID(moor) failed: sid=%q rid=%q err=%v", sid, rid, err)
	}
	sid, rid, err = sm2.ResolveShortID("4k", "opencode")
	if err != nil || sid != "pine-4k" || rid != "ses_bbb" {
		t.Fatalf("ResolveShortID(4k) failed: sid=%q rid=%q err=%v", sid, rid, err)
	}

	// EnsureShortID mints and links unknown external sessions.
	minted, err := sm2.EnsureShortID("opencode", "ses_ccc", func() string { return "vale-7m" })
	if err != nil || minted != "vale-7m" {
		t.Fatalf("EnsureShortID failed: minted=%q err=%v", minted, err)
	}
	if err := sm2.Remove("opencode", "ses_ccc"); err != nil {
		t.Fatal(err)
	}
	if sm2.ShortID("opencode", "ses_ccc") != "" {
		t.Fatalf("expected ses_ccc removed")
	}
}

func TestOpenCodeBackendEndToEnd(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	const wantPW = "secret-pw"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+wantPW))

	var mu sync.Mutex
	var gotAgent, gotModelID, gotPermDecision string
	sseCh := make(chan string, 16)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			_, _ = fmt.Fprint(w, `{"version":"2.6.5"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_, _ = fmt.Fprint(w, `{"id":"ses_test_1","title":"Test OC","agent":"build","model":{"id":"deepseek-v4.1-flash","providerID":"opencode-go","variant":"high"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/ses_test_1":
			_, _ = fmt.Fprint(w, `{"id":"ses_test_1","title":"Test OC","agent":"build","model":{"id":"deepseek-v4.1-flash","providerID":"opencode-go","variant":"high"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_test_1/agent":
			var body struct {
				Agent string `json:"agent"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotAgent = body.Agent
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_test_1/model":
			var body struct {
				Model struct {
					ID string `json:"id"`
				} `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotModelID = body.Model.ID
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_test_1/permission/perm_1/reply":
			var body struct {
				Decision string `json:"decision"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotPermDecision = body.Decision
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_test_1/prompt":
			sseCh <- `{"type":"session.text.delta","data":{"sessionID":"ses_test_1","delta":"Hello from OpenCode"}}`
			sseCh <- `{"type":"session.tool.called","data":{"sessionID":"ses_test_1","id":"tc_1","input":{"command":"ls"},"native":{"name":"bash"}}}`
			sseCh <- `{"type":"session.tool.success","data":{"sessionID":"ses_test_1","id":"tc_1","content":[{"type":"text","text":"README.md"}]}}`
			sseCh <- `{"type":"permission.asked","data":{"id":"perm_1","sessionID":"ses_test_1","action":"bash","message":"Allow rm?"}}`
			sseCh <- `{"type":"session.usage.updated","data":{"sessionID":"ses_test_1","cost":0.01,"tokens":{"input":100,"output":25,"cache":{"read":50}}}}`
			sseCh <- `{"type":"session.idle","data":{"sessionID":"ses_test_1"}}`
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/provider":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"opencode-go","name":"OpenCode Go"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/model":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"deepseek-v4.1-flash","modelID":"deepseek-v4.1-flash","providerID":"opencode-go","name":"DeepSeek V4.1 Flash","enabled":true,"variants":[{"id":"low"},{"id":"high"}],"limit":{"context":128000}}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/event":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: server.connected\ndata: {\"type\":\"server.connected\",\"data\":{}}\n\n")
			if fl != nil {
				fl.Flush()
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case msg := <-sseCh:
					_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
					if fl != nil {
						fl.Flush()
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sm := LoadSessionMap(filepath.Join(t.TempDir(), "map.json"))
	b := NewOpenCodeBackend(OpenCodeConfig{
		BaseURL:    srv.URL,
		Password:   wantPW,
		Workdir:    t.TempDir(),
		ShortID:    "moor-9x",
		SessionMap: sm,
	})
	defer b.Close()

	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if got := sm.RemoteID("moor-9x", "opencode"); got != "ses_test_1" {
		t.Fatalf("expected short ID linked to ses_test_1, got %q", got)
	}
	if err := b.SetPlanMode(context.Background(), true); err != nil {
		t.Fatalf("SetPlanMode failed: %v", err)
	}
	if err := b.SetModel(context.Background(), "opencode-go", "kimi-k3.1-pro", "high"); err != nil {
		t.Fatalf("SetModel failed: %v", err)
	}
	if err := b.ReplyPermission(context.Background(), "perm_1", "once"); err != nil {
		t.Fatalf("ReplyPermission failed: %v", err)
	}
	mu.Lock()
	if gotAgent != "plan" || gotModelID != "kimi-k3.1-pro" || gotPermDecision != "once" {
		t.Fatalf("unexpected control calls: agent=%q model=%q perm=%q", gotAgent, gotModelID, gotPermDecision)
	}
	mu.Unlock()

	modelsList, err := b.ListModels(context.Background())
	if err != nil || len(modelsList) != 1 || modelsList[0].ProviderName != "OpenCode Go" {
		t.Fatalf("unexpected ListModels: %+v err=%v", modelsList, err)
	}

	if err := b.Submit(context.Background(), TurnRequest{Text: "hi"}); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	seen := map[EventKind]bool{}
	deadline := time.After(3 * time.Second)
	for len(seen) < 6 {
		select {
		case ev := <-b.Events():
			seen[ev.Kind] = true
		case <-deadline:
			t.Fatalf("timed out waiting for SSE events, got %+v", seen)
		}
	}
	for _, want := range []EventKind{EventTextDelta, EventToolStart, EventToolEnd, EventPermissionAsked, EventUsage, EventTurnDone} {
		if !seen[want] {
			t.Fatalf("missing expected event kind %s in %+v", want, seen)
		}
	}
}

func TestSubmitForwardsImagesAsFiles(t *testing.T) {
	const wantPW = "pw"
	var mu sync.Mutex
	var captured map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			_, _ = fmt.Fprint(w, `{"version":"2.6.5"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_, _ = fmt.Fprint(w, `{"id":"ses_img_1"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_img_1/prompt":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			captured = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	sm := LoadSessionMap(filepath.Join(t.TempDir(), "map.json"))
	b := NewOpenCodeBackend(OpenCodeConfig{BaseURL: srv.URL, Password: wantPW, Workdir: t.TempDir(), SessionMap: sm})
	defer b.Close()
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	png := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0xAA}
	err := b.Submit(context.Background(), TurnRequest{
		Text:   "look at this",
		Images: []ImagePart{{Name: "shot.png", MIME: "image/png", Data: png}},
	})
	if err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if captured == nil {
		t.Fatalf("prompt body was not captured")
	}
	if captured["text"] != "look at this" {
		t.Fatalf("unexpected text: %v", captured["text"])
	}
	files, _ := captured["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected one file part, got %v", captured["files"])
	}
	f0, _ := files[0].(map[string]any)
	uri, _ := f0["uri"].(string)
	wantURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if uri != wantURI {
		t.Fatalf("unexpected uri: %q", uri)
	}
	if f0["name"] != "shot.png" || f0["mime"] != "image/png" {
		t.Fatalf("unexpected file metadata: %v", f0)
	}
}