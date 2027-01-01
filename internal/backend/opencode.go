package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// OpenCodeConfig configures an OpenCode v2 HTTP + SSE backend connection.
type OpenCodeConfig struct {
	BaseURL    string
	Password   string
	Workdir    string
	ShortID    string
	RemoteID   string
	SessionMap *SessionMap
	MintID     func() string
}

// DiscoverOpenCodeURL resolves the OpenCode server URL from explicit flag,
// OPENCODE_URL env var, or `opencode service status`.
func DiscoverOpenCodeURL(explicit string) (string, error) {
	if u := strings.TrimSpace(explicit); u != "" {
		return strings.TrimRight(u, "/"), nil
	}
	if u := strings.TrimSpace(os.Getenv("OPENCODE_URL")); u != "" {
		return strings.TrimRight(u, "/"), nil
	}
	cmd := exec.Command("opencode", "service", "status")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("could not discover running OpenCode server (pass --opencode URL or start `opencode service start`): %w", err)
	}
	for _, ln := range strings.Split(string(out), "\n") {
		s := strings.TrimSpace(ln)
		if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
			return strings.TrimRight(s, "/"), nil
		}
	}
	return "", fmt.Errorf("opencode service status did not return a URL: %q", strings.TrimSpace(string(out)))
}

// DiscoverOpenCodePassword resolves the OpenCode server password from explicit
// config, OPENCODE_SERVER_PASSWORD env var, or ~/.config/opencode/service.json.
func DiscoverOpenCodePassword(explicit string) string {
	if pw := strings.TrimSpace(explicit); pw != "" {
		return pw
	}
	if pw := strings.TrimSpace(os.Getenv("OPENCODE_SERVER_PASSWORD")); pw != "" {
		return pw
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(home, ".config", "opencode", "service.json"),
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		candidates = append([]string{filepath.Join(xdg, "opencode", "service.json")}, candidates...)
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var obj struct {
			Password string `json:"password"`
		}
		if json.Unmarshal(raw, &obj) == nil && strings.TrimSpace(obj.Password) != "" {
			return strings.TrimSpace(obj.Password)
		}
	}
	return ""
}

// OpenCodeBackend connects Nowt's TUI to an OpenCode v2 HTTP + SSE server.
type OpenCodeBackend struct {
	baseURL    string
	authHeader string
	workdir    string
	sessMap    *SessionMap
	mintID     func() string
	client     *http.Client
	sseClient  *http.Client

	mu           sync.RWMutex
	shortID      string
	remoteID     string
	providerID   string
	providerName string
	modelID      string
	modelName    string
	effort       string
	agentMode    string
	title        string
	turnStart    time.Time
	busy         bool
	toolNames    map[string]string
	toolArgs     map[string]map[string]any

	events   chan Event
	sseCtx   context.Context
	sseStop  context.CancelFunc
	closedCh chan struct{}
	closeMu  sync.Mutex
	closed   bool
	wg       sync.WaitGroup
}

func NewOpenCodeBackend(cfg OpenCodeConfig) *OpenCodeBackend {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	authHeader := ""
	if cfg.Password != "" {
		pair := base64.StdEncoding.EncodeToString([]byte("opencode:" + cfg.Password))
		authHeader = "Basic " + pair
	}
	sm := cfg.SessionMap
	if sm == nil {
		sm = LoadSessionMap("")
	}
	return &OpenCodeBackend{
		baseURL:    baseURL,
		authHeader: authHeader,
		workdir:    cfg.Workdir,
		sessMap:    sm,
		mintID:     cfg.MintID,
		client:     &http.Client{Timeout: 30 * time.Second},
		sseClient:  &http.Client{Timeout: 0},
		shortID:    cfg.ShortID,
		remoteID:   cfg.RemoteID,
		toolNames:  map[string]string{},
		toolArgs:   map[string]map[string]any{},
		events:     make(chan Event, 256),
		closedCh:   make(chan struct{}),
	}
}

func (b *OpenCodeBackend) Name() string { return "opencode" }

func (b *OpenCodeBackend) Capabilities() Capabilities {
	return Capabilities{
		SupportsUndo:        false,
		SupportsContextEdit: false,
		SupportsPlanMode:    true,
		SupportsPermissions: true,
		SupportsModels:      true,
		SupportsSteer:       true,
		SupportsQueue:       true,
		SupportsDiff:        true,
	}
}

func (b *OpenCodeBackend) Events() <-chan Event { return b.events }

func (b *OpenCodeBackend) emit(ev Event) {
	select {
	case b.events <- ev:
	case <-b.closedCh:
	default:
	}
}

func (b *OpenCodeBackend) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.baseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.authHeader != "" {
		req.Header.Set("Authorization", b.authHeader)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("opencode %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type ocSessionObj struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Agent string `json:"agent"`
	Model struct {
		ID         string `json:"id"`
		ProviderID string `json:"providerID"`
		Variant    string `json:"variant"`
	} `json:"model"`
	Cost   float64 `json:"cost"`
	Tokens struct {
		Input     int `json:"input"`
		Output    int `json:"output"`
		Reasoning int `json:"reasoning"`
		Cache     struct {
			Read  int `json:"read"`
			Write int `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Time struct {
		Updated int64 `json:"updated"`
	} `json:"time"`
	Location struct {
		Directory string `json:"directory"`
	} `json:"location"`
}

func (b *OpenCodeBackend) applySessionObj(s ocSessionObj) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.ID != "" {
		b.remoteID = s.ID
	}
	if s.Title != "" {
		b.title = s.Title
	}
	if s.Agent != "" {
		b.agentMode = s.Agent
	}
	if s.Model.ProviderID != "" {
		b.providerID = s.Model.ProviderID
		if b.providerName == "" {
			b.providerName = friendlyOCProvider(s.Model.ProviderID)
		}
	}
	if s.Model.ID != "" {
		b.modelID = s.Model.ID
		b.modelName = s.Model.ID
	}
	if s.Model.Variant != "" {
		b.effort = s.Model.Variant
	}
}

func friendlyOCProvider(pid string) string {
	switch strings.ToLower(pid) {
	case "opencode-go":
		return "OpenCode Go"
	case "opencode":
		return "OpenCode"
	case "openrouter":
		return "OpenRouter"
	case "openai":
		return "OpenAI"
	case "anthropic":
		return "Anthropic"
	case "lmstudio":
		return "LM Studio"
	default:
		return pid
	}
}

func (b *OpenCodeBackend) Start(ctx context.Context) error {
	var info map[string]any
	if err := b.doJSON(ctx, http.MethodGet, "/api/info", nil, &info); err != nil {
		return err
	}

	b.mu.RLock()
	rid := b.remoteID
	sid := b.shortID
	b.mu.RUnlock()

	if rid == "" && sid != "" {
		rid = b.sessMap.RemoteID(sid, "opencode")
	}

	if rid == "" {
		payload := map[string]any{}
		if b.workdir != "" {
			payload["location"] = map[string]any{"directory": b.workdir}
		}
		var created struct {
			ID string `json:"id"`
		}
		var wrapped struct {
			Data ocSessionObj `json:"data"`
		}
		rawBody := json.RawMessage{}
		if err := b.doJSON(ctx, http.MethodPost, "/api/session", payload, &rawBody); err != nil {
			return err
		}
		if json.Unmarshal(rawBody, &wrapped) == nil && wrapped.Data.ID != "" {
			rid = wrapped.Data.ID
			b.applySessionObj(wrapped.Data)
		} else if json.Unmarshal(rawBody, &created) == nil && created.ID != "" {
			rid = created.ID
			var sObj ocSessionObj
			_ = json.Unmarshal(rawBody, &sObj)
			b.applySessionObj(sObj)
		}
		if rid == "" {
			return fmt.Errorf("opencode POST /api/session did not return a session id")
		}
	}

	if sid != "" {
		_ = b.sessMap.Link(sid, "opencode", rid)
	} else {
		if minted, err := b.sessMap.EnsureShortID("opencode", rid, b.mintID); err == nil {
			sid = minted
		}
	}

	b.mu.Lock()
	b.remoteID = rid
	b.shortID = sid
	b.mu.Unlock()

	// Populate model/agent/title from session GET (best effort).
	_ = b.refreshSession(ctx, rid)

	b.sseCtx, b.sseStop = context.WithCancel(context.Background())
	b.wg.Add(1)
	go b.runSSELoop(b.sseCtx)
	return nil
}

func (b *OpenCodeBackend) refreshSession(ctx context.Context, rid string) error {
	var raw json.RawMessage
	if err := b.doJSON(ctx, http.MethodGet, "/api/session/"+url.PathEscape(rid), nil, &raw); err != nil {
		return err
	}
	var wrapped struct {
		Data ocSessionObj `json:"data"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Data.ID != "" {
		b.applySessionObj(wrapped.Data)
		return nil
	}
	var direct ocSessionObj
	if json.Unmarshal(raw, &direct) == nil && direct.ID != "" {
		b.applySessionObj(direct)
	}
	return nil
}

func (b *OpenCodeBackend) Submit(ctx context.Context, req TurnRequest) error {
	b.mu.Lock()
	rid := b.remoteID
	b.turnStart = time.Now()
	b.busy = true
	b.mu.Unlock()
	if rid == "" {
		return fmt.Errorf("no active OpenCode session")
	}
	payload := map[string]any{"text": req.Text}
	if len(req.Images) > 0 {
		files := make([]map[string]any, 0, len(req.Images))
		for _, im := range req.Images {
			if len(im.Data) == 0 || im.MIME == "" {
				continue
			}
			name := im.Name
			if name == "" {
				name = "image"
			}
			files = append(files, map[string]any{
				"uri":  "data:" + im.MIME + ";base64," + base64.StdEncoding.EncodeToString(im.Data),
				"name": name,
				"mime": im.MIME,
			})
		}
		if len(files) > 0 {
			payload["files"] = files
		}
	}
	if req.Delivery == "steer" || req.Delivery == "queue" {
		payload["delivery"] = req.Delivery
	}
	return b.doJSON(ctx, http.MethodPost, "/api/session/"+url.PathEscape(rid)+"/prompt", payload, nil)
}

func (b *OpenCodeBackend) Cancel(ctx context.Context) error {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return nil
	}
	return b.doJSON(ctx, http.MethodPost, "/api/session/"+url.PathEscape(rid)+"/interrupt", map[string]any{}, nil)
}

func (b *OpenCodeBackend) SetPlanMode(ctx context.Context, enabled bool) error {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return fmt.Errorf("no active OpenCode session")
	}
	agent := "build"
	if enabled {
		agent = "plan"
	}
	if err := b.doJSON(ctx, http.MethodPost, "/api/session/"+url.PathEscape(rid)+"/agent", map[string]any{"agent": agent}, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.agentMode = agent
	b.mu.Unlock()
	return nil
}

func (b *OpenCodeBackend) SetModel(ctx context.Context, providerID, modelID, effort string) error {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return fmt.Errorf("no active OpenCode session")
	}
	modelRef := map[string]any{
		"providerID": providerID,
		"id":         modelID,
	}
	if strings.TrimSpace(effort) != "" {
		modelRef["variant"] = strings.TrimSpace(effort)
	}
	if err := b.doJSON(ctx, http.MethodPost, "/api/session/"+url.PathEscape(rid)+"/model", map[string]any{"model": modelRef}, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.providerID = providerID
	b.providerName = friendlyOCProvider(providerID)
	b.modelID = modelID
	b.modelName = modelID
	b.effort = strings.TrimSpace(effort)
	b.mu.Unlock()
	return nil
}

func (b *OpenCodeBackend) ReplyPermission(ctx context.Context, requestID, decision string) error {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return fmt.Errorf("no active OpenCode session")
	}
	path := fmt.Sprintf("/api/session/%s/permission/%s/reply", url.PathEscape(rid), url.PathEscape(requestID))
	return b.doJSON(ctx, http.MethodPost, path, map[string]any{"decision": decision}, nil)
}

func (b *OpenCodeBackend) locationQuery() string {
	if strings.TrimSpace(b.workdir) == "" {
		return ""
	}
	v := url.Values{}
	v.Set("location[directory]", b.workdir)
	return "?" + v.Encode()
}

func (b *OpenCodeBackend) ListModels(ctx context.Context) ([]ModelOption, error) {
	q := b.locationQuery()
	provNames := map[string]string{}
	var provResp struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/api/provider"+q, nil, &provResp); err == nil {
		for _, p := range provResp.Data {
			if p.ID != "" && p.Name != "" {
				provNames[p.ID] = p.Name
			}
		}
	}

	var modResp struct {
		Data []struct {
			ID         string `json:"id"`
			ModelID    string `json:"modelID"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Enabled    *bool  `json:"enabled"`
			Variants   []struct {
				ID string `json:"id"`
			} `json:"variants"`
			Limit struct {
				Context int `json:"context"`
			} `json:"limit"`
			Cost []struct {
				Input  float64 `json:"input"`
				Output float64 `json:"output"`
			} `json:"cost"`
		} `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/api/model"+q, nil, &modResp); err != nil {
		return nil, err
	}

	out := make([]ModelOption, 0, len(modResp.Data))
	for _, m := range modResp.Data {
		if m.Enabled != nil && !*m.Enabled {
			continue
		}
		mid := m.ModelID
		if mid == "" {
			mid = m.ID
		}
		pname := provNames[m.ProviderID]
		if pname == "" {
			pname = friendlyOCProvider(m.ProviderID)
		}
		var efforts []string
		for _, v := range m.Variants {
			if v.ID != "" {
				efforts = append(efforts, v.ID)
			}
		}
		var inP, outP float64
		if len(m.Cost) > 0 {
			inP, outP = m.Cost[0].Input, m.Cost[0].Output
		}
		out = append(out, ModelOption{
			Backend:       "opencode",
			ProviderID:    m.ProviderID,
			ProviderName:  pname,
			ModelID:       mid,
			ModelName:     m.Name,
			Efforts:       efforts,
			ContextWindow: m.Limit.Context,
			InputPrice:    inP,
			OutputPrice:   outP,
		})
	}
	return out, nil
}

func (b *OpenCodeBackend) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	var resp struct {
		Data []ocSessionObj `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/api/session?limit=50&order=desc", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]SessionInfo, 0, len(resp.Data))
	for _, s := range resp.Data {
		sid, _ := b.sessMap.EnsureShortID("opencode", s.ID, b.mintID)
		out = append(out, SessionInfo{
			ShortID:   sid,
			RemoteID:  s.ID,
			Backend:   "opencode",
			Title:     s.Title,
			Dir:       s.Location.Directory,
			UpdatedAt: s.Time.Updated,
		})
	}
	return out, nil
}

func (b *OpenCodeBackend) SwitchSession(ctx context.Context, remoteID string) ([]TimelineEntry, string, error) {
	if strings.TrimSpace(remoteID) == "" {
		return nil, "", fmt.Errorf("empty OpenCode session ID")
	}
	if err := b.refreshSession(ctx, remoteID); err != nil {
		return nil, "", err
	}
	sid, _ := b.sessMap.EnsureShortID("opencode", remoteID, b.mintID)
	b.mu.Lock()
	b.remoteID = remoteID
	b.shortID = sid
	title := b.title
	b.mu.Unlock()

	var msgResp struct {
		Data []map[string]any `json:"data"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/api/session/"+url.PathEscape(remoteID)+"/message", nil, &msgResp); err != nil {
		return nil, title, err
	}

	var entries []TimelineEntry
	// OpenCode returns messages newest-first; reverse for chronological replay.
	for i := len(msgResp.Data) - 1; i >= 0; i-- {
		m := msgResp.Data[i]
		typ, _ := m["type"].(string)
		switch typ {
		case "user":
			if txt := extractOCMessageText(m); txt != "" {
				entries = append(entries, TimelineEntry{Kind: "user", Text: txt})
			}
		case "assistant":
			if txt := extractOCMessageText(m); txt != "" {
				entries = append(entries, TimelineEntry{Kind: "assistant", Text: txt})
			}
		}
	}
	return entries, title, nil
}

func extractOCMessageText(m map[string]any) string {
	if txt, _ := m["text"].(string); txt != "" {
		return txt
	}
	content, ok := m["content"].([]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, raw := range content {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		if pm["type"] == "text" {
			if t, _ := pm["text"].(string); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "")
}

func (b *OpenCodeBackend) RenameSession(ctx context.Context, title string) error {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return fmt.Errorf("no active OpenCode session")
	}
	if err := b.doJSON(ctx, http.MethodPatch, "/api/session/"+url.PathEscape(rid), map[string]any{"title": title}, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.title = title
	b.mu.Unlock()
	return nil
}

func (b *OpenCodeBackend) DeleteSession(ctx context.Context, remoteID string) error {
	if err := b.doJSON(ctx, http.MethodDelete, "/api/session/"+url.PathEscape(remoteID), nil, nil); err != nil {
		return err
	}
	return b.sessMap.Remove("opencode", remoteID)
}

func (b *OpenCodeBackend) Diff(ctx context.Context) (string, error) {
	b.mu.RLock()
	rid := b.remoteID
	b.mu.RUnlock()
	if rid == "" {
		return "", nil
	}
	var raw json.RawMessage
	if err := b.doJSON(ctx, http.MethodGet, "/api/session/"+url.PathEscape(rid)+"/diff", nil, &raw); err != nil {
		return "", err
	}
	return string(raw), nil
}

func (b *OpenCodeBackend) SessionID() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.shortID
}

func (b *OpenCodeBackend) RemoteSessionID() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.remoteID
}

func (b *OpenCodeBackend) ModelDisplay() (providerID, providerName, modelID, modelName, effort string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.providerID, b.providerName, b.modelID, b.modelName, b.effort
}

func (b *OpenCodeBackend) Close() error {
	b.closeMu.Lock()
	if b.closed {
		b.closeMu.Unlock()
		return nil
	}
	b.closed = true
	close(b.closedCh)
	if b.sseStop != nil {
		b.sseStop()
	}
	b.closeMu.Unlock()
	b.wg.Wait()
	return nil
}

func (b *OpenCodeBackend) runSSELoop(ctx context.Context) {
	defer b.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		_ = b.consumeSSE(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(750 * time.Millisecond):
		}
	}
}

func (b *OpenCodeBackend) consumeSSE(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL+"/api/event", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if b.authHeader != "" {
		req.Header.Set("Authorization", b.authHeader)
	}
	resp, err := b.sseClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("SSE HTTP %d", resp.StatusCode)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var eventName string
	var dataLines []string

	flush := func() {
		if len(dataLines) == 0 {
			eventName = ""
			return
		}
		raw := strings.Join(dataLines, "\n")
		evName := eventName
		eventName = ""
		dataLines = nil
		b.handleSSEEvent(evName, raw)
	}

	for sc.Scan() {
		ln := sc.Text()
		if ln == "" {
			flush()
			continue
		}
		if strings.HasPrefix(ln, ":") {
			continue
		}
		if strings.HasPrefix(ln, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(ln, "event:"))
		} else if strings.HasPrefix(ln, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(ln, "data:")))
		}
	}
	flush()
	return sc.Err()
}

func (b *OpenCodeBackend) handleSSEEvent(evName, raw string) {
	var env struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &env) != nil {
		return
	}
	typ := env.Type
	if typ == "" {
		typ = evName
	}
	data := env.Data
	if data == nil {
		return
	}
	sid, _ := data["sessionID"].(string)

	b.mu.RLock()
	activeRID := b.remoteID
	b.mu.RUnlock()
	if activeRID != "" && sid != "" && sid != activeRID {
		return
	}

	switch typ {
	case "session.text.delta":
		if d, _ := data["delta"].(string); d != "" {
			b.emit(Event{Kind: EventTextDelta, Text: d})
		}

	case "session.reasoning.delta":
		if d, _ := data["delta"].(string); d != "" {
			b.emit(Event{Kind: EventThinkingDelta, Text: d})
		}

	case "session.tool.called":
		id, _ := data["id"].(string)
		input, _ := data["input"].(map[string]any)
		tName := "tool"
		if native, ok := data["native"].(map[string]any); ok {
			if n, _ := native["name"].(string); n != "" {
				tName = n
			}
		}
		if tName == "tool" {
			if cmd, _ := input["command"].(string); cmd != "" {
				tName = "bash"
			}
		}
		b.mu.Lock()
		b.toolNames[id] = tName
		b.toolArgs[id] = input
		b.mu.Unlock()
		b.emit(Event{Kind: EventToolStart, ToolID: id, ToolName: tName, Args: input})

	case "session.tool.success":
		id, _ := data["id"].(string)
		b.mu.Lock()
		tName := b.toolNames[id]
		tArgs := b.toolArgs[id]
		delete(b.toolNames, id)
		delete(b.toolArgs, id)
		b.mu.Unlock()
		if tName == "" {
			tName = "tool"
		}
		b.emit(Event{
			Kind:     EventToolEnd,
			ToolID:   id,
			ToolName: tName,
			Args:     tArgs,
			Result:   extractToolContent(data["content"]),
			ExitCode: 0,
			OK:       true,
		})

	case "session.tool.failed":
		id, _ := data["id"].(string)
		b.mu.Lock()
		tName := b.toolNames[id]
		tArgs := b.toolArgs[id]
		delete(b.toolNames, id)
		delete(b.toolArgs, id)
		b.mu.Unlock()
		if tName == "" {
			tName = "tool"
		}
		res := extractToolContent(data["content"])
		if res == "" {
			res = extractStructuredError(data["error"])
		}
		b.emit(Event{
			Kind:     EventToolEnd,
			ToolID:   id,
			ToolName: tName,
			Args:     tArgs,
			Result:   res,
			ExitCode: 1,
			OK:       false,
		})

	case "permission.asked":
		pid, _ := data["id"].(string)
		action, _ := data["action"].(string)
		msg, _ := data["message"].(string)
		var resources []string
		if arr, ok := data["resources"].([]any); ok {
			for _, it := range arr {
				if s, _ := it.(string); s != "" {
					resources = append(resources, s)
				}
			}
		}
		b.emit(Event{
			Kind: EventPermissionAsked,
			Permission: &PermissionRequest{
				ID:        pid,
				SessionID: sid,
				Action:    action,
				Message:   msg,
				Resources: resources,
			},
		})

	case "session.usage.updated":
		var cost float64
		if c, ok := data["cost"].(float64); ok {
			cost = c
		}
		var inTok, outTok, cacheRead, reasonTok int
		if tok, ok := data["tokens"].(map[string]any); ok {
			inTok = intFromAny(tok["input"])
			outTok = intFromAny(tok["output"])
			reasonTok = intFromAny(tok["reasoning"])
			if cache, ok := tok["cache"].(map[string]any); ok {
				cacheRead = intFromAny(cache["read"])
			}
		}
		b.emit(Event{
			Kind:            EventUsage,
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CachedTokens:    cacheRead,
			ReasoningTokens: reasonTok,
			CostUSD:         cost,
		})

	case "session.renamed":
		title, _ := data["title"].(string)
		if title != "" {
			b.mu.Lock()
			b.title = title
			b.mu.Unlock()
			b.emit(Event{Kind: EventSessionRenamed, Title: title})
		}

	case "session.execution.interrupted":
		b.emitTurnDone("interrupted", "interrupted", nil)
	case "session.execution.failed":
		msg := extractStructuredError(data["error"])
		b.emitTurnDone("error", msg, fmt.Errorf("%s", msg))
	case "session.idle", "session.execution.succeeded":
		b.emitTurnDone("replied", "", nil)
	}
}

func (b *OpenCodeBackend) emitTurnDone(status, summary string, err error) {
	b.mu.Lock()
	if !b.busy && status == "replied" {
		b.mu.Unlock()
		return
	}
	b.busy = false
	dur := time.Duration(0)
	if !b.turnStart.IsZero() {
		dur = time.Since(b.turnStart)
		b.turnStart = time.Time{}
	}
	b.mu.Unlock()
	b.emit(Event{
		Kind:     EventTurnDone,
		Status:   status,
		Summary:  summary,
		Err:      err,
		Duration: dur,
	})
}

func extractToolContent(raw any) string {
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	var out []string
	for _, it := range arr {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		if t, _ := m["text"].(string); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

func extractStructuredError(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case map[string]any:
		if msg, _ := v["message"].(string); msg != "" {
			return msg
		}
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
	}
	return "OpenCode execution failed"
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		i, _ := x.Int64()
		return int(i)
	}
	return 0
}
