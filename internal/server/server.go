package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"freehand/internal/attachments"
	"freehand/internal/auth"
	"freehand/internal/connections"
	"freehand/internal/control"
	"freehand/internal/export"
	"freehand/internal/mcp"
	"freehand/internal/models"
	"freehand/internal/platform"
	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
	"freehand/internal/usercommands"
	"freehand/internal/web"
	"freehand/internal/workbench"
)

const (
	PingInterval = 15 * time.Second
	TicketTTL    = 1800 * time.Second
	BodyMax      = 64_000_000
	MaxListed    = 60
	FilesMax     = 20000
	DownloadMax  = 100_000_000
	TextPreview  = 2_000_000
)

var (
	ticketRoutes = map[string]bool{
		"images": true, "queued-images": true, "file": true, "pdf": true, "events": true,
	}
	pictureRe = regexp.MustCompile(`^\d{4}\.(png|jpg|gif|webp)$`)
	shaHexRe  = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	pageCmds  = []string{"new", "model", "effort", "diff", "undo", "rewind", "context", "rename", "export", "copy", "mcp", "skills", "login", "settings", "help", "pin", "archive"}
	staticTypes = map[string]string{
		".html": "text/html; charset=utf-8",
		".js":   "text/javascript; charset=utf-8",
		".css":  "text/css; charset=utf-8",
		".svg":  "image/svg+xml",
	}
	previewExts = map[string]bool{".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".tif": true, ".tiff": true, ".bmp": true, ".heic": true}
	openExts    = map[string]bool{".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".tif": true, ".tiff": true, ".bmp": true, ".heic": true, ".txt": true, ".md": true, ".csv": true, ".tsv": true, ".json": true, ".log": true, ".rtf": true, ".docx": true, ".xlsx": true, ".pptx": true, ".odt": true, ".ods": true, ".odp": true, ".svg": true}
	editorExts  = map[string]bool{".txt": true, ".md": true, ".markdown": true, ".json": true, ".jsonl": true, ".log": true, ".csv": true, ".tsv": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".cfg": true, ".xml": true, ".svg": true, ".css": true, ".scss": true, ".less": true, ".js": true, ".mjs": true, ".cjs": true, ".jsx": true, ".ts": true, ".tsx": true, ".py": true, ".pyi": true, ".rb": true, ".go": true, ".rs": true, ".java": true, ".c": true, ".h": true, ".cpp": true, ".hpp": true, ".cs": true, ".swift": true, ".kt": true, ".sh": true, ".bash": true, ".zsh": true, ".sql": true, ".r": true, ".vue": true, ".svelte": true, ".html": true, ".htm": true, ".xhtml": true}
)

type apiError struct {
	Status  int
	Payload map[string]any
}

func (e *apiError) Error() string {
	s, _ := e.Payload["error"].(string)
	return s
}

func newAPIError(status int, msg, code string) *apiError {
	if code == "" {
		code = "error"
	}
	return &apiError{Status: status, Payload: map[string]any{"error": msg, "code": code}}
}

type ticketEntry struct {
	scope   string
	expires time.Time
}

// Hub owns the server token, open session controllers, workbench, and embedded assets.
type Hub struct {
	cwd          string
	Token        string
	build        string
	Active       time.Time
	Port         int
	OnShutdown   func()
	WB           *workbench.Workbench
	HTMLPreviews *workbench.HTMLPreviews

	mu          sync.Mutex
	signinLock  sync.Mutex
	signinState map[string]any
	tickets     map[string]ticketEntry
	controllers map[string]*control.Controller
}

func NewHub(cwd string) *Hub {
	absCWD, err := filepath.Abs(cwd)
	if err != nil {
		absCWD = cwd
	}
	var tb [24]byte
	_, _ = rand.Read(tb[:])
	h := &Hub{
		cwd:          absCWD,
		Token:        base64.RawURLEncoding.EncodeToString(tb[:]),
		Active:       time.Now(),
		tickets:      map[string]ticketEntry{},
		controllers:  map[string]*control.Controller{},
		signinState:  map[string]any{},
		HTMLPreviews: workbench.NewHTMLPreviews(),
	}
	h.WB = workbench.New(h)
	return h
}

func (h *Hub) CWD() string   { return h.cwd }
func (h *Hub) Build() string { return h.build }
func (h *Hub) SetBuild(b string) {
	h.mu.Lock()
	h.build = b
	h.mu.Unlock()
}

func (h *Hub) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.controllers {
		if c.Busy() {
			return true
		}
	}
	return false
}

func (h *Hub) IdleFor() time.Duration {
	h.mu.Lock()
	watched := false
	for _, c := range h.controllers {
		if c.HasListeners() {
			watched = true
			break
		}
	}
	active := h.Active
	h.mu.Unlock()

	if h.Busy() || watched || h.WB.TerminalsRunning() {
		h.mu.Lock()
		h.Active = time.Now()
		h.mu.Unlock()
		return 0
	}
	return time.Since(active)
}

func (h *Hub) ControllerIfLoaded(sid string) *control.Controller {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.controllers[sid]
}

func (h *Hub) Controller(sid string) (*control.Controller, error) {
	if strings.Contains(sid, "/") || strings.Contains(sid, `\`) || sid == "." || sid == ".." || sid == "" {
		return nil, newAPIError(404, "No such session.", "not_found")
	}
	h.mu.Lock()
	if c, ok := h.controllers[sid]; ok {
		h.mu.Unlock()
		return c, nil
	}
	h.mu.Unlock()

	d := filepath.Join(session.SessionsDir(), sid)
	info := session.Info(d)
	if info == nil {
		return nil, newAPIError(404, "No such session.", "not_found")
	}
	scwd, _ := info["cwd"].(string)
	if scwd == "" {
		scwd = h.cwd
	}
	c, err := control.NewController(d, scwd)
	if err != nil {
		return nil, newAPIError(500, err.Error(), "error")
	}
	h.mu.Lock()
	if existing, ok := h.controllers[sid]; ok {
		h.mu.Unlock()
		c.Close()
		return existing, nil
	}
	h.controllers[sid] = c
	h.mu.Unlock()
	return c, nil
}

func (h *Hub) IssueTicket(scope, held string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for k, v := range h.tickets {
		if now.After(v.expires) {
			delete(h.tickets, k)
		}
	}
	if held != "" {
		if ent, ok := h.tickets[held]; ok && ent.scope == scope {
			h.tickets[held] = ticketEntry{scope: scope, expires: now.Add(TicketTTL)}
			return held
		}
	}
	var b [24]byte
	_, _ = rand.Read(b[:])
	tok := base64.RawURLEncoding.EncodeToString(b[:])
	h.tickets[tok] = ticketEntry{scope: scope, expires: now.Add(TicketTTL)}
	return tok
}

func (h *Hub) TicketAllows(ticket, path string) bool {
	if ticket == "" {
		return false
	}
	h.mu.Lock()
	ent, ok := h.tickets[ticket]
	if !ok || time.Now().After(ent.expires) {
		delete(h.tickets, ticket)
		h.mu.Unlock()
		return false
	}
	scope := ent.scope
	h.mu.Unlock()

	if scope == "/api/workbench/bootstrap.js" {
		return path == scope
	}
	if strings.HasPrefix(scope, "/api/sessions/") && strings.HasSuffix(scope, "/") && strings.HasPrefix(path, scope) {
		rest := strings.TrimPrefix(path, scope)
		first, _, _ := strings.Cut(rest, "/")
		return ticketRoutes[first]
	}
	return false
}

func (h *Hub) ListedSessions() []map[string]any {
	return session.AllSessions()
}

func (h *Hub) Projects(cwd string, limit int) []map[string]any {
	found := h.ListedSessions()
	rows := map[string][]map[string]any{}
	archived := map[string]int{}
	var order []string
	seenOrder := map[string]bool{}
	for _, s := range found {
		inter, _ := s["interactive"].(bool)
		folder := session.ProjectPath(s)
		if !inter || folder == "" {
			continue
		}
		if !seenOrder[folder] {
			seenOrder[folder] = true
			order = append(order, folder)
		}
		if s["archived"] == true {
			archived[folder]++
			continue
		}
		rows[folder] = append(rows[folder], h.Row(s))
	}
	for k, list := range rows {
		sort.SliceStable(list, func(i, j int) bool {
			pi, _ := list[i]["pinned"].(bool)
			pj, _ := list[j]["pinned"].(bool)
			return pi && !pj
		})
		rows[k] = list
	}

	saved, _ := session.LoadSettings()["web_projects"].(map[string]any)
	hidden := map[string]bool{}
	if rawH, ok := saved["hidden"].([]any); ok {
		for _, item := range rawH {
			if p, ok := item.(string); ok && p != cwd {
				hidden[p] = true
			}
		}
	}
	if cwd != "" && !seenOrder[cwd] {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			seenOrder[cwd] = true
			order = append(order, cwd)
		}
	}
	if rawA, ok := saved["added"].([]any); ok {
		for i := len(rawA) - 1; i >= 0; i-- {
			if p, ok := rawA[i].(string); ok && !seenOrder[p] {
				if info, err := os.Stat(p); err == nil && info.IsDir() {
					seenOrder[p] = true
					order = append(order, p)
				}
			}
		}
	}

	var shown []string
	for _, p := range order {
		if !hidden[p] {
			shown = append(shown, p)
		}
	}
	if limit > 0 && len(shown) > limit {
		shown = shown[:limit]
	}

	out := make([]map[string]any, 0, len(shown))
	for _, p := range shown {
		sessList := rows[p]
		if sessList == nil {
			sessList = []map[string]any{}
		}
		if len(sessList) > MaxListed {
			sessList = sessList[:MaxListed]
		}
		_, stErr := os.Stat(p)
		name := filepath.Base(p)
		if name == "" {
			name = p
		}
		out = append(out, map[string]any{
			"path":     p,
			"name":     name,
			"missing":  stErr != nil,
			"sessions": sessList,
			"count":    len(rows[p]),
			"archived": archived[p],
		})
	}
	return out
}

func (h *Hub) Row(s map[string]any) map[string]any {
	id, _ := s["id"].(string)
	c := h.ControllerIfLoaded(id)
	folder := session.ProjectPath(s)
	projName := "No project"
	if folder != "" {
		projName = filepath.Base(folder)
	}
	branch := ""
	if wt, ok := s["worktree"].(map[string]any); ok {
		branch, _ = wt["branch"].(string)
	}
	busy := c != nil && (c.Busy() || c.Elsewhere())
	return map[string]any{
		"id":       id,
		"title":    s["title"],
		"updated":  s["updated"],
		"asked":    s["asked"],
		"project":  projName,
		"branch":   branch,
		"calls":    s["turns"],
		"busy":     busy,
		"pinned":   s["pinned"] == true,
		"archived": s["archived"] == true,
	}
}

func (h *Hub) ListProject(raw string, listed bool) (string, error) {
	p := raw
	if listed {
		abs, err := filepath.Abs(raw)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return "", newAPIError(400, fmt.Sprintf("%s is not a folder.", abs), "error")
		}
		p = abs
	}
	if p == "" {
		return "", newAPIError(400, "Which folder?", "error")
	}
	err := session.WithSettingsLock(func() error {
		s, err := session.ReadSettings()
		if err != nil {
			return err
		}
		saved, _ := s["web_projects"].(map[string]any)
		var added, hidden []string
		if rawA, ok := saved["added"].([]any); ok {
			for _, x := range rawA {
				if sx, ok := x.(string); ok && sx != p {
					added = append(added, sx)
				}
			}
		}
		if rawH, ok := saved["hidden"].([]any); ok {
			for _, x := range rawH {
				if sx, ok := x.(string); ok && sx != p {
					hidden = append(hidden, sx)
				}
			}
		}
		if listed {
			added = append(added, p)
		} else {
			hidden = append(hidden, p)
		}
		s["web_projects"] = map[string]any{"added": added, "hidden": hidden}
		return session.WriteSettings(s)
	})
	return p, err
}

func (h *Hub) Credentials() []map[string]any {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()

	cgPlugin, _ := reg.Get("chatgpt")
	cgSignedIn := cgPlugin != nil && cgPlugin.HasLogin(store)
	cgDetail := ""
	if cgSignedIn {
		cgDetail = cgPlugin.StatusDetail(store)
	}
	rows := []map[string]any{
		{
			"id":      "chatgpt",
			"name":    "ChatGPT",
			"label":   "ChatGPT",
			"present": cgSignedIn,
			"source":  ternaryStr(cgSignedIn, "sign-in", ""),
			"detail":  cgDetail,
			"primary": true,
		},
	}

	copPlugin, _ := reg.Get("copilot")
	copSignedIn := copPlugin != nil && copPlugin.HasLogin(store)
	copDetail := ""
	if copSignedIn {
		copDetail = copPlugin.StatusDetail(store)
	}
	rows = append(rows, map[string]any{
		"id":       "copilot",
		"name":     "GitHub Copilot",
		"label":    "GitHub Copilot",
		"present":  copSignedIn,
		"source":   ternaryStr(copSignedIn, "sign-in", ""),
		"detail":   copDetail,
		"provider": fhruntime.ProviderCopilot,
		"primary":  true,
	})

	saved := store.APIKeys()
	keys := make([]string, 0, len(session.Services))
	for k, spec := range session.Services {
		if spec.APIKeyEnv != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, id := range keys {
		spec := session.Services[id]
		src := ""
		if os.Getenv(spec.APIKeyEnv) != "" {
			src = "environment"
		} else if saved[spec.APIKeyEnv] != "" {
			src = "saved"
		}
		rows = append(rows, map[string]any{
			"id":       id,
			"label":    spec.Label + " API key",
			"name":     spec.Label,
			"present":  src != "",
			"source":   src,
			"detail":   spec.APIKeyEnv,
			"provider": spec.Provider,
			"primary":  id == "openai" || id == "anthropic",
		})
	}

	gReady := auth.GoogleProblem() == ""
	for id, spec := range session.Services {
		if spec.Auth == "google" {
			rows = append(rows, map[string]any{
				"id":       id,
				"label":    spec.Label,
				"name":     spec.Label,
				"present":  gReady,
				"source":   ternaryStr(gReady, "sign-in", ""),
				"detail":   "Google Cloud sign-in",
				"provider": spec.Provider,
				"primary":  false,
			})
		}
	}
	return rows
}

func (h *Hub) Close() {
	h.mu.Lock()
	ctrls := make([]*control.Controller, 0, len(h.controllers))
	for _, c := range h.controllers {
		ctrls = append(ctrls, c)
	}
	h.mu.Unlock()
	for _, c := range ctrls {
		c.Close()
	}
	h.WB.Close()
	h.HTMLPreviews.Close()
}

// Server wraps http.Server + Hub on 127.0.0.1.
type Server struct {
	Hub      *Hub
	HTTP     *http.Server
	Listener net.Listener
	Addr     string
	URL      string
	static   map[string]staticFile
}

type staticFile struct {
	data        []byte
	contentType string
}

func NewServer(cwd string, port int) (*Server, error) {
	hub := NewHub(cwd)
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	hub.Port = actualPort

	staticMap := map[string]staticFile{}
	_ = fs.WalkDir(web.Assets, "assets", func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		ct, ok := staticTypes[ext]
		if !ok {
			return nil
		}
		raw, rErr := web.Assets.ReadFile(p)
		if rErr != nil {
			return nil
		}
		name := filepath.Base(p)
		route := "/" + name
		if name == "index.html" {
			route = "/"
		}
		staticMap[route] = staticFile{data: raw, contentType: ct}
		return nil
	})

	s := &Server{
		Hub:      hub,
		Listener: ln,
		Addr:     ln.Addr().String(),
		URL:      fmt.Sprintf("http://127.0.0.1:%d/?token=%s", actualPort, hub.Token),
		static:   staticMap,
	}
	s.HTTP = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
	}
	return s, nil
}

func (s *Server) Serve() error {
	return s.HTTP.Serve(s.Listener)
}

func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.HTTP.Shutdown(ctx)
	s.Hub.Close()
	return err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Hub.mu.Lock()
	s.Hub.Active = time.Now()
	s.Hub.mu.Unlock()

	if !s.ownHost(r.Host) {
		http.Error(w, "Not this server's host.", http.StatusForbidden)
		return
	}

	if r.Method == http.MethodGet {
		s.handleGET(w, r)
		return
	}
	if r.Method == http.MethodPost {
		s.handlePOST(w, r)
		return
	}
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) ownHost(hostHeader string) bool {
	expected := fmt.Sprintf("127.0.0.1:%d", s.Hub.Port)
	local := fmt.Sprintf("localhost:%d", s.Hub.Port)
	return hostHeader == expected || hostHeader == local
}

func (s *Server) allowed(r *http.Request, changing bool) bool {
	if changing {
		origin := r.Header.Get("Origin")
		if origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !s.ownHost(u.Host) {
				return false
			}
		}
	} else {
		if ticket := r.URL.Query().Get("ticket"); ticket != "" && s.Hub.TicketAllows(ticket, r.URL.Path) {
			return true
		}
	}
	authHdr := r.Header.Get("Authorization")
	if strings.HasPrefix(authHdr, "Bearer ") {
		given := strings.TrimPrefix(authHdr, "Bearer ")
		return subtle.ConstantTimeCompare([]byte(given), []byte(s.Hub.Token)) == 1
	}
	return false
}

func (s *Server) handleGET(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/model-icons/") && strings.HasSuffix(p, ".svg") {
		slug := strings.TrimSuffix(strings.TrimPrefix(p, "/api/model-icons/"), ".svg")
		svg := models.SVG(slug)
		if svg == nil {
			http.Error(w, "No such icon.", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "max-age=604800")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
		_, _ = w.Write(svg)
		return
	}

	if sf, ok := s.static[p]; ok {
		if p == "/" {
			if tok := r.URL.Query().Get("token"); tok != "" {
				if subtle.ConstantTimeCompare([]byte(tok), []byte(s.Hub.Token)) != 1 {
					http.Error(w, "This link is not valid for the running server.", http.StatusForbidden)
					return
				}
			}
			theme, _ := session.LoadSettings()["web_theme"].(string)
			data := sf.data
			if theme == "light" || theme == "dark" {
				data = bytes.Replace(data, []byte(`<html lang="en">`), []byte(`<html lang="en" data-theme="`+theme+`">`), 1)
			}
			s.replyBytes(w, http.StatusOK, data, sf.contentType, map[string]string{
				"Content-Security-Policy": "default-src 'self'; img-src 'self' data: blob: https://www.google.com https://*.gstatic.com; frame-src 'self' blob: http://localhost:* http://127.0.0.1:*; frame-ancestors 'none'",
			})
			return
		}
		s.replyBytes(w, http.StatusOK, sf.data, sf.contentType, nil)
		return
	}

	if !s.allowed(r, false) {
		http.Error(w, "Open Freehand with the address `freehand web` printed; this one carries no sign-in.", http.StatusForbidden)
		return
	}

	q := map[string]string{}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			q[k] = vals[0]
		}
	}

	parts := splitPath(p)
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "ticket" {
		scope := q["scope"]
		ticket := s.Hub.IssueTicket(scope, q["held"])
		s.replyJSON(w, http.StatusOK, map[string]any{"ticket": ticket, "expires_in": TicketTTL.Seconds()})
		return
	}
	if len(parts) == 3 && parts[0] == "api" && parts[1] == "workbench" && parts[2] == "bootstrap.js" {
		b, _ := json.Marshal(workbench.ReadUIState())
		js := "window.freehandSavedState=" + strings.ReplaceAll(string(b), "<", `\u003c`) + ";"
		s.replyBytes(w, http.StatusOK, []byte(js), "text/javascript; charset=utf-8", nil)
		return
	}
	if len(parts) == 3 && parts[0] == "api" && parts[1] == "workbench" {
		res, err := s.Hub.WB.Get(parts[2], q)
		s.handleRes(w, res, err)
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "ping" {
		s.replyJSON(w, http.StatusOK, map[string]any{
			"build":   s.Hub.Build(),
			"version": fhruntime.Version,
			"busy":    s.Hub.Busy() || s.Hub.WB.TerminalsRunning(),
			"pid":     os.Getpid(),
		})
		return
	}
	if len(parts) == 3 && parts[0] == "api" && parts[1] == "auth" && parts[2] == "plugins" {
		store := auth.NewStore("")
		reg := auth.DefaultRegistry()
		s.replyJSON(w, http.StatusOK, map[string]any{"plugins": reg.Statuses(store)})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "state" {
		limit, _ := strconv.Atoi(q["projects"])
		if limit <= 0 {
			limit = MaxListed
		}
		loc := s.locationFromQuery(q)
		s.replyJSON(w, http.StatusOK, s.overview(loc, limit))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "models" {
		loc := s.locationFromQuery(q)
		if loc == "" {
			loc = s.Hub.CWD()
		}
		var cfg map[string]any
		if cid := q["connection"]; cid != "" {
			cfg = connections.PickerConfig(cid, loc)
		} else {
			cfg = session.NewConfig(loc, true, nil)
		}
		list, err := connections.DiscoverModels(r.Context(), cfg)
		if err != nil {
			code, msg := connections.DiscoveryError(err)
			s.replyJSON(w, 502, map[string]any{"error": msg, "code": "discovery_" + code})
			return
		}
		s.replyJSON(w, http.StatusOK, modelsReply(cfg, list))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "archived" {
		proj := q["path"]
		if q["no_project"] == "1" {
			proj = ""
		}
		var hits []map[string]any
		for _, sess := range session.AllSessions() {
			if sess["archived"] == true && sess["interactive"] == true && session.ProjectPath(sess) == proj {
				hits = append(hits, s.Hub.Row(sess))
			}
		}
		if hits == nil {
			hits = []map[string]any{}
		}
		s.replyJSON(w, http.StatusOK, map[string]any{"hits": hits})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "commands" {
		loc := s.locationFromQuery(q)
		trusted := loc != "" && isTrusted(loc)
		cmds := usercommands.Available(loc, trusted, pageCmds)
		s.replyJSON(w, http.StatusOK, map[string]any{"commands": cmds})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "settings" {
		loc := s.locationFromQuery(q)
		s.replyJSON(w, http.StatusOK, s.settingsPayload(loc))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "search" {
		needle := strings.ToLower(strings.TrimSpace(q["q"]))
		var hits []map[string]any
		if needle != "" {
			for _, sess := range session.AllSessions() {
				if sess["interactive"] != true {
					continue
				}
				title, _ := sess["title"].(string)
				if strings.Contains(strings.ToLower(title), needle) {
					row := s.Hub.Row(sess)
					row["line"] = ""
					hits = append(hits, row)
					if len(hits) >= 40 {
						break
					}
				}
			}
		}
		if hits == nil {
			hits = []map[string]any{}
		}
		s.replyJSON(w, http.StatusOK, map[string]any{"hits": hits, "projects": []any{}})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "files" {
		loc := s.locationFromQuery(q)
		s.replyJSON(w, http.StatusOK, map[string]any{"files": listFiles(loc, q["q"])})
		return
	}
	if len(parts) == 4 && parts[0] == "api" && parts[1] == "mcp" && parts[3] == "tools" {
		spec, ok := mcp.Servers(session.LoadSettings())[parts[2]]
		if !ok {
			s.replyJSON(w, 404, map[string]any{"error": "No such MCP server."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		c, err := mcp.OpenClient(ctx, parts[2], spec, 30*time.Second)
		if err != nil {
			s.replyJSON(w, 502, map[string]any{"error": err.Error()})
			return
		}
		defer c.Close()
		tools, err := c.Tools(ctx)
		if err != nil {
			s.replyJSON(w, 502, map[string]any{"error": err.Error()})
			return
		}
		s.replyJSON(w, http.StatusOK, map[string]any{"tools": tools})
		return
	}

	// /api/sessions/<id>...
	if len(parts) >= 3 && parts[0] == "api" && parts[1] == "sessions" {
		s.handleSessionGET(w, r, parts[2], parts[3:], q)
		return
	}
	s.replyJSON(w, 404, map[string]any{"error": "Not found."})
}

func (s *Server) handleSessionGET(w http.ResponseWriter, r *http.Request, sid string, sub []string, q map[string]string) {
	c, err := s.Hub.Controller(sid)
	if err != nil {
		s.handleRes(w, nil, err)
		return
	}
	if len(sub) == 0 {
		s.replyJSON(w, http.StatusOK, map[string]any{
			"state":                    c.State(),
			"history":                  control.History(c.Dir),
			"asset_ticket":             s.Hub.IssueTicket(fmt.Sprintf("/api/sessions/%s/", sid), ""),
			"asset_ticket_expires_in":  TicketTTL.Seconds(),
		})
		return
	}
	switch sub[0] {
	case "events":
		rawAfter := r.Header.Get("Last-Event-ID")
		if rawAfter == "" {
			rawAfter = q["after"]
		}
		var afterPtr *int
		if n, err := strconv.Atoi(rawAfter); err == nil {
			afterPtr = &n
		}
		s.streamEvents(w, r, c, afterPtr)
	case "images", "queued-images":
		if len(sub) < 2 || !pictureRe.MatchString(sub[1]) {
			http.Error(w, "No such image.", 404)
			return
		}
		folder := c.Dir
		if sub[0] == "queued-images" {
			folder = filepath.Join(folder, ".state", "queue")
		}
		imgPath := filepath.Join(folder, "images", sub[1])
		data, err := os.ReadFile(imgPath)
		if err != nil {
			http.Error(w, "No such image.", 404)
			return
		}
		mime := fhruntime.ImageMIME(data)
		if mime == "" {
			mime = "image/png"
		}
		s.replyBytes(w, http.StatusOK, data, mime, map[string]string{"Cache-Control": "private, max-age=86400"})
	case "file":
		data, mime, code, err := c.ImageFile(q["path"])
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		s.replyBytes(w, http.StatusOK, data, mime, nil)
	case "file-info", "file-preview", "download", "pdf":
		p, err := linkedFile(c, q["path"])
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		switch sub[0] {
		case "file-info":
			s.replyJSON(w, 200, linkedFileInfo(p))
		case "file-preview":
			info, err := filePreview(p)
			if err != nil {
				s.handleRes(w, nil, err)
				return
			}
			if info["kind"] == "html" {
				info["preview_url"] = s.Hub.HTMLPreviews.URL(p)
			}
			s.replyJSON(w, 200, info)
		case "pdf":
			data, err := os.ReadFile(p)
			if err != nil || len(data) > 30_000_000 {
				s.replyJSON(w, 413, map[string]any{"error": "PDF too large or unreadable"})
				return
			}
			s.replyBytes(w, 200, data, "application/pdf", map[string]string{
				"Content-Disposition":     "inline",
				"Content-Security-Policy": "sandbox; frame-ancestors 'self'",
			})
		case "download":
			data, err := os.ReadFile(p)
			if err != nil || len(data) > DownloadMax {
				s.replyJSON(w, 413, map[string]any{"error": "File too large or unreadable"})
				return
			}
			s.replyBytes(w, 200, data, "application/octet-stream", map[string]string{
				"Content-Disposition":     fmt.Sprintf(`attachment; filename=%q`, filepath.Base(p)),
				"Content-Security-Policy": "sandbox; default-src 'none'; frame-ancestors 'none'",
			})
		}
	case "changes":
		for _, k := range []string{"commit", "to"} {
			if q[k] != "" && !shaHexRe.MatchString(q[k]) {
				s.replyJSON(w, 400, map[string]any{"error": "Invalid checkpoint."})
				return
			}
		}
		res, err := c.Changes(q["commit"], q["to"])
		s.handleRes(w, res, err)
	case "rewind-preview":
		n, _ := strconv.Atoi(q["n"])
		res, err := c.RewindPreview(n)
		s.handleRes(w, res, err)
	case "context":
		s.replyJSON(w, 200, c.Context())
	case "export":
		md := q["format"] == "md"
		var body string
		ct := "text/html; charset=utf-8"
		ext := "html"
		if md {
			body = export.ExportMarkdown(c.Dir)
			ct = "text/markdown; charset=utf-8"
			ext = "md"
		} else {
			body = export.ExportHTML(c.Dir)
		}
		s.replyBytes(w, 200, []byte(body), ct, map[string]string{
			"Content-Disposition":     fmt.Sprintf(`attachment; filename="freehand-%s.%s"`, sid, ext),
			"Content-Security-Policy": "sandbox",
		})
	case "models":
		list, err := connections.DiscoverModels(r.Context(), c.Agent.Cfg)
		if err != nil {
			code, msg := connections.DiscoveryError(err)
			s.replyJSON(w, 502, map[string]any{"error": msg, "code": "discovery_" + code})
			return
		}
		s.replyJSON(w, 200, modelsReply(c.Agent.Cfg, list))
	default:
		s.replyJSON(w, 404, map[string]any{"error": "Not found."})
	}
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, c *control.Controller, after *int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	id, ch, helloSeq, missed := c.Subscribe(after)
	defer c.Unsubscribe(id)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)

	writeEv := func(ev map[string]any) bool {
		b, err := json.Marshal(ev)
		if err != nil {
			return true
		}
		if seq, ok := ev["seq"]; ok {
			_, err = fmt.Fprintf(w, "id: %v\ndata: %s\n\n", seq, b)
		} else {
			_, err = fmt.Fprintf(w, "data: %s\n\n", b)
		}
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !writeEv(map[string]any{
		"type":    "hello",
		"state":   c.State(),
		"resumed": missed != nil,
		"seq":     helloSeq,
	}) {
		return
	}
	for _, m := range missed {
		if !writeEv(m) {
			return
		}
	}

	pingTicker := time.NewTicker(PingInterval)
	defer pingTicker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if !writeEv(ev) {
				return
			}
		case <-pingTicker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handlePOST(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(r, true) {
		s.replyJSON(w, 403, map[string]any{"error": "This request did not come from Freehand's own page.", "code": "forbidden"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, BodyMax)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		s.replyJSON(w, 400, map[string]any{"error": "Could not read request body.", "code": "bad_request"})
		return
	}
	data := map[string]any{}
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &data); err != nil {
			s.replyJSON(w, 400, map[string]any{"error": "Invalid JSON.", "code": "invalid_json"})
			return
		}
		if data == nil {
			data = map[string]any{}
		}
	}

	parts := splitPath(r.URL.Path)
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "model-icons" {
		var names []string
		if arr, ok := data["models"].([]any); ok {
			for _, x := range arr {
				if sx, ok := x.(string); ok && sx != "" {
					names = append(names, sx)
				}
			}
		}
		s.replyJSON(w, 200, map[string]any{"icons": models.IconsFor(names)})
		return
	}
	if len(parts) == 3 && parts[0] == "api" && parts[1] == "workbench" {
		res, err := s.Hub.WB.Post(parts[2], data)
		s.handleRes(w, res, err)
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "shutdown" {
		if s.Hub.OnShutdown == nil {
			s.replyJSON(w, 404, map[string]any{"error": "Not found."})
			return
		}
		if s.Hub.Busy() {
			s.replyJSON(w, 409, map[string]any{"error": "Something is running here."})
			return
		}
		s.replyJSON(w, 200, map[string]any{"ok": true})
		go s.Hub.OnShutdown()
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "trust" {
		cwd, _ := data["cwd"].(string)
		if cwd == "" {
			cwd = s.Hub.CWD()
		}
		_ = session.SetTrust(cwd, data["trusted"] == true)
		s.replyJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "sessions" {
		loc := s.locationFromMap(data)
		var wt map[string]any
		if wMap, ok := data["worktree"].(map[string]any); ok {
			wt = wMap
		}
		proj := loc != "" && isTrusted(loc)
		dir, err := session.Create(session.CreateOptions{
			CWD:         loc,
			Interactive: true,
			Project:     proj,
			Web:         true,
			Worktree:    wt,
		})
		if err != nil {
			s.replyJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		s.replyJSON(w, 200, map[string]any{"id": filepath.Base(dir)})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "projects" {
		pStr, _ := data["path"].(string)
		p, err := s.Hub.ListProject(pStr, data["remove"] != true)
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		s.replyJSON(w, 200, map[string]any{"path": p})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "settings" {
		key, _ := data["key"].(string)
		if err := session.SaveSetting(key, data["value"]); err != nil {
			s.replyJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.replyJSON(w, 200, s.settingsPayload(s.locationFromMap(data)))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "login" {
		svc, _ := data["service"].(string)
		reg := auth.DefaultRegistry()
		if plug, ok := reg.Get(svc); ok && svc != "openai" && svc != "anthropic" {
			if svc == "copilot" && data["allow_plaintext"] != true {
				s.replyJSON(w, 200, map[string]any{"signin": map[string]any{"service": "copilot", "consent": auth.NewStore("").Path, "done": false}})
				return
			}
			signin := s.startOAuthLogin(plug, data["allow_plaintext"] == true)
			s.replyJSON(w, 200, map[string]any{"signin": signin})
			return
		}
		key, _ := data["key"].(string)
		if spec, ok := session.Services[svc]; ok && spec.APIKeyEnv != "" && strings.TrimSpace(key) != "" {
			_, _ = auth.NewStore("").SetAPIKey(spec.APIKeyEnv, strings.TrimSpace(key))
			if data["default"] == true {
				if preset, err := session.ServiceSettings(svc, "", "", "", ""); err == nil {
					_ = session.SetDefaultProvider(spec.Provider, preset)
				}
			}
			s.replyJSON(w, 200, s.settingsPayload(s.locationFromMap(data)))
			return
		}
		s.replyJSON(w, 400, map[string]any{"error": "Unsupported service or empty key."})
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "provider" {
		svc, _ := data["service"].(string)
		if svc == "chatgpt" {
			_ = session.SetDefaultProvider(fhruntime.ProviderResponses, map[string]any{"auth": "auto"})
		} else if svc == "copilot" {
			_ = session.SetDefaultProvider(fhruntime.ProviderCopilot, nil)
		} else if spec, ok := session.Services[svc]; ok {
			if preset, err := session.ServiceSettings(svc, "", "", "", ""); err == nil {
				_ = session.SetDefaultProvider(spec.Provider, preset)
			}
		} else if plug, ok := auth.DefaultRegistry().Get(svc); ok && len(plug.Info().Providers) > 0 {
			_ = session.SetDefaultProvider(plug.Info().Providers[0], map[string]any{"auth": "oauth:" + plug.Info().Name})
		}
		s.replyJSON(w, 200, s.settingsPayload(s.locationFromMap(data)))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "logout" {
		svc, _ := data["service"].(string)
		store := auth.NewStore("")
		if plug, ok := auth.DefaultRegistry().Get(svc); ok && svc != "openai" && svc != "anthropic" {
			_, _ = plug.Logout(r.Context(), store)
		} else if spec, ok := session.Services[svc]; ok && spec.APIKeyEnv != "" {
			_, _ = store.SetAPIKey(spec.APIKeyEnv, "")
		}
		s.replyJSON(w, 200, s.settingsPayload(s.locationFromMap(data)))
		return
	}
	if len(parts) == 2 && parts[0] == "api" && parts[1] == "mcp" {
		name, _ := data["name"].(string)
		cur := mcp.Servers(session.LoadSettings())
		if data["remove"] == true {
			delete(cur, name)
		} else {
			if !mcp.ServerNameRe.MatchString(name) {
				s.replyJSON(w, 400, map[string]any{"error": "Invalid MCP server name."})
				return
			}
			spec := map[string]any{}
			if u, _ := data["url"].(string); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				spec["url"] = u
			} else if argv, ok := data["argv"].([]any); ok && len(argv) > 0 {
				spec["command"] = argv[0]
				spec["args"] = argv[1:]
			} else {
				s.replyJSON(w, 400, map[string]any{"error": "Give command or http(s) URL."})
				return
			}
			cur[name] = spec
		}
		_ = session.SaveSetting("mcp_servers", cur)
		s.replyJSON(w, 200, s.settingsPayload(s.locationFromMap(data)))
		return
	}
	if len(parts) == 4 && parts[0] == "api" && parts[1] == "sessions" {
		s.handleSessionPOST(w, r, parts[2], parts[3], data)
		return
	}
	s.replyJSON(w, 404, map[string]any{"error": "Not found."})
}

func (s *Server) handleSessionPOST(w http.ResponseWriter, r *http.Request, sid, action string, data map[string]any) {
	c, err := s.Hub.Controller(sid)
	if err != nil {
		s.handleRes(w, nil, err)
		return
	}
	switch action {
	case "message":
		var imgs []control.NamedImage
		if rawImgs, ok := data["images"].([]any); ok {
			for i, item := range rawImgs {
				if i >= attachments.ImagesMax {
					break
				}
				im, _ := item.(map[string]any)
				if im == nil {
					continue
				}
				b64, _ := im["data"].(string)
				raw, err := base64.StdEncoding.DecodeString(b64)
				if err != nil {
					s.replyJSON(w, 400, map[string]any{"error": "Invalid image base64."})
					return
				}
				name, _ := im["name"].(string)
				if name == "" {
					name = "image"
				}
				imgs = append(imgs, control.NamedImage{Name: name, Data: raw})
			}
		}
		mode, _ := data["mode"].(string)
		if mode == "" {
			mode = "steer"
		}
		txt, _ := data["text"].(string)
		trusted := c.Agent.Cfg["project_instructions"] != false
		if exp := usercommands.Expand(c.CWD, txt, trusted, pageCmds); exp != "" {
			txt = exp
		}
		res, err := c.Send(txt, imgs, mode)
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		s.replyJSON(w, 200, map[string]any{"result": res})
	case "shell":
		cmd, _ := data["command"].(string)
		share := data["share"] != false
		res, err := c.Shell(cmd, share)
		s.handleRes(w, res, err)
	case "revert-files":
		var paths []string
		if rawP, ok := data["paths"].([]any); ok {
			for _, x := range rawP {
				if sx, ok := x.(string); ok {
					paths = append(paths, sx)
				}
			}
		}
		res, err := c.RevertFiles(paths)
		s.handleRes(w, res, err)
	case "put-back":
		res, err := c.PutBack()
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		res["state"] = c.State()
		s.replyJSON(w, 200, res)
	case "undo":
		res, err := c.Undo()
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		res["state"] = c.State()
		s.replyJSON(w, 200, res)
	case "rewind":
		n := int(jsonFloat(data["n"]))
		what, _ := data["what"].(string)
		done, err := c.Rewind(n, what, data["force"] == true)
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		done["state"] = c.State()
		done["history"] = control.History(c.Dir)
		s.replyJSON(w, 200, done)
	case "flag":
		name, _ := data["name"].(string)
		if name != "pinned" && name != "archived" {
			s.replyJSON(w, 400, map[string]any{"error": "A session is pinned or archived."})
			return
		}
		p := filepath.Join(c.Dir, "session.json")
		raw, _ := os.ReadFile(p)
		var sj map[string]any
		_ = json.Unmarshal(raw, &sj)
		if sj == nil {
			sj = map[string]any{}
		}
		if data["on"] == true {
			sj[name] = true
		} else {
			delete(sj, name)
		}
		if name == "archived" && data["on"] == true {
			delete(sj, "pinned")
		}
		_ = session.AtomicWriteJSON(p, sj)
		c.Emit(map[string]any{"type": "flags", "state": c.State()})
		s.replyJSON(w, 200, map[string]any{"state": c.State()})
	case "branch":
		n := int(jsonFloat(data["n"]))
		newDir, err := c.Branch(n)
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		s.replyJSON(w, 200, map[string]any{"id": filepath.Base(newDir)})
	case "delete":
		c.Close()
		s.Hub.mu.Lock()
		delete(s.Hub.controllers, sid)
		s.Hub.mu.Unlock()
		if err := session.Trash(c.Dir); err != nil {
			s.replyJSON(w, 409, map[string]any{"error": err.Error()})
			return
		}
		s.replyJSON(w, 200, map[string]any{"ok": true})
	case "interrupt":
		c.Interrupt()
		s.replyJSON(w, 200, map[string]any{"ok": true})
	case "unqueue":
		txt, _ := data["text"].(string)
		qid, _ := data["queue_id"].(string)
		if err := c.Unqueue(txt, qid); err != nil {
			s.handleRes(w, nil, err)
			return
		}
		s.replyJSON(w, 200, map[string]any{"state": c.State()})
	case "suggestion":
		turn, _ := data["turn"].(string)
		s.replyJSON(w, 200, c.Suggest(turn, data["cancel"] == true))
	case "config":
		key, _ := data["key"].(string)
		if err := c.Configure(key, data["value"]); err != nil {
			s.handleRes(w, nil, err)
			return
		}
		s.replyJSON(w, 200, map[string]any{"state": c.State()})
	case "title":
		title := strings.Join(strings.Fields(fmt.Sprint(data["title"])), " ")
		if len(title) > 200 {
			title = title[:200]
		}
		_ = session.SetTitle(c.Dir, title)
		c.Emit(map[string]any{"type": "title", "title": title})
		s.replyJSON(w, 200, map[string]any{"state": c.State()})
	case "file-action":
		p, err := linkedFile(c, fmt.Sprint(data["path"]))
		if err != nil {
			s.handleRes(w, nil, err)
			return
		}
		act, _ := data["action"].(string)
		switch act {
		case "open":
			_ = platform.OpenPath(p)
		case "reveal":
			_ = platform.RevealPath(p)
		case "browser":
			if u := s.Hub.HTMLPreviews.URL(p); u != "" {
				_ = platform.OpenBrowser(u)
			}
		case "editor":
			ed, _ := data["editor"].(string)
			if ed == "" {
				ed = "code"
			}
			_ = platform.OpenInGUIEditor(ed, p, 0)
		}
		s.replyJSON(w, 200, map[string]any{"ok": true})
	default:
		s.replyJSON(w, 404, map[string]any{"error": "Not found."})
	}
}

func (s *Server) startOAuthLogin(plug auth.Plugin, allowPlaintext bool) map[string]any {
	s.Hub.signinLock.Lock()
	state := map[string]any{
		"service": plug.Info().Name,
		"url":     nil,
		"code":    nil,
		"error":   nil,
		"done":    false,
	}
	s.Hub.signinState = state
	s.Hub.signinLock.Unlock()

	ready := make(chan struct{})
	var once sync.Once
	signalReady := func() { once.Do(func() { close(ready) }) }

	go func() {
		defer signalReady()
		_, _, err := plug.Login(context.Background(), auth.NewStore(""), auth.LoginOptions{
			AllowPlaintext: allowPlaintext,
			OpenBrowser: func(u string) error {
				s.Hub.signinLock.Lock()
				s.Hub.signinState["url"] = u
				s.Hub.signinLock.Unlock()
				signalReady()
				return nil
			},
			OnDeviceCode: func(u, code string) {
				s.Hub.signinLock.Lock()
				s.Hub.signinState["url"] = u
				s.Hub.signinState["code"] = code
				s.Hub.signinLock.Unlock()
				signalReady()
			},
		})
		s.Hub.signinLock.Lock()
		if err != nil {
			s.Hub.signinState["error"] = err.Error()
		} else {
			s.Hub.signinState["done"] = true
		}
		s.Hub.signinLock.Unlock()
	}()

	select {
	case <-ready:
	case <-time.After(2 * time.Second):
	}
	s.Hub.signinLock.Lock()
	defer s.Hub.signinLock.Unlock()
	return fhruntime.CloneMap(s.Hub.signinState)
}

func (s *Server) overview(cwd string, limit int) map[string]any {
	projs := s.Hub.Projects(cwd, limit)
	all := s.Hub.ListedSessions()
	var loose, pinned []map[string]any
	looseArch := 0
	for _, sess := range all {
		if sess["interactive"] != true {
			continue
		}
		proj := session.ProjectPath(sess)
		if proj == "" {
			if sess["archived"] == true {
				looseArch++
			} else {
				loose = append(loose, s.Hub.Row(sess))
			}
		}
		if sess["pinned"] == true && sess["archived"] != true {
			pinned = append(pinned, s.Hub.Row(sess))
		}
	}
	if loose == nil {
		loose = []map[string]any{}
	}
	if pinned == nil {
		pinned = []map[string]any{}
	}

	var rows []map[string]any
	if cwd == "" {
		rows = loose
	} else {
		for _, p := range projs {
			if p["path"] == cwd {
				rows, _ = p["sessions"].([]map[string]any)
				break
			}
		}
	}
	if rows == nil {
		rows = []map[string]any{}
	}

	settings := session.LoadSettings()
	fresh := session.NewConfig(cwd, true, nil)
	connNames := map[string]string{}
	if conns, ok := settings["connections"].(map[string]any); ok {
		for cid, raw := range conns {
			if pm, ok := raw.(map[string]any); ok {
				if n, ok := pm["name"].(string); ok {
					connNames[cid] = n
				}
			}
		}
	}
	homeDir, _ := os.UserHomeDir()
	trustVal := (*bool)(nil)
	projKey := ""
	if cwd != "" {
		trustVal = session.Trust(cwd)
		projKey = session.ProjectKey(cwd)
	}

	return map[string]any{
		"version":          fhruntime.Version,
		"message_modes":    []string{"steer", "queue"},
		"cwd":              ternaryAny(cwd != "", cwd, nil),
		"no_project":       map[string]any{"path": nil, "name": "No project", "missing": false, "sessions": loose, "count": len(loose), "archived": looseArch},
		"home":             homeDir,
		"sessions":         rows,
		"image_input_max":  attachments.InputMax,
		"image_max_bytes":  attachments.Budget(fresh),
		"model":            fresh["model"],
		"reasoning_effort": fresh["reasoning_effort"],
		"models_scope":     fmt.Sprintf("%s|%s", fresh["provider"], fresh["api_base"]),
		"service":          control.ServiceText(fresh, ""),
		"connection":       fhruntime.CfgString(fresh, "connection_id", "current"),
		"connection_names": connNames,
		"projects":         projs,
		"projects_total":   len(projs),
		"pinned":           pinned,
		"trust":            trustVal,
		"project":          projKey,
		"efforts":          session.ModelEfforts(fresh),
		"default_efforts":  models.DefaultEfforts,
		"theme":            fhruntime.CfgString(settings, "web_theme", "dark"),
		"show_thinking":    fhruntime.CfgString(settings, "show_thinking", "full"),
		"ready":            session.CredentialsProblem(fresh) == "",
		"git":              cwd != "" && session.GitRoot(cwd) != "",
	}
}

func (s *Server) settingsPayload(cwd string) map[string]any {
	st := session.LoadSettings()
	if cwd == "" {
		cwd = s.Hub.CWD()
	}
	fresh := session.NewConfig(cwd, true, nil)
	var mcpList []map[string]any
	for name, spec := range mcp.Servers(st) {
		kind := "command"
		if spec["url"] != nil {
			kind = "url"
		}
		mcpList = append(mcpList, map[string]any{"name": name, "target": mcp.Describe(spec), "kind": kind})
	}
	if mcpList == nil {
		mcpList = []map[string]any{}
	}

	s.Hub.signinLock.Lock()
	si := fhruntime.CloneMap(s.Hub.signinState)
	s.Hub.signinLock.Unlock()

	return map[string]any{
		"credentials":           s.Hub.Credentials(),
		"oauth_plugins":         auth.DefaultRegistry().Statuses(auth.NewStore("")),
		"signin":                si,
		"provider":              fhruntime.CfgString(st, "provider", fhruntime.ProviderResponses),
		"model":                 fresh["model"],
		"current":               nil,
		"gateway":               st["gateway"] != nil,
		"api_base":              st["api_base"],
		"connection_credential": connections.CredentialStatus(fresh),
		"values": map[string]any{
			"show_thinking":    st["show_thinking"],
			"web_theme":        st["web_theme"],
			"notify":           st["notify"],
			"progress_updates": st["progress_updates"],
			"next_question":    st["next_question"],
		},
		"mcp":          mcpList,
		"skills":       session.DiscoverSkills(cwd, isTrusted(cwd)),
		"instructions": session.UserFile(),
		"home":         platform.FreehandHome(),
		"version":      fhruntime.Version,
		"paths":        map[string]any{"config": session.SettingsPath(), "sessions": session.SessionsDir()},
	}
}

func (s *Server) handleRes(w http.ResponseWriter, res map[string]any, err error) {
	if err == nil {
		s.replyJSON(w, http.StatusOK, res)
		return
	}
	switch e := err.(type) {
	case *apiError:
		s.replyJSON(w, e.Status, e.Payload)
	case *workbench.WorkbenchError:
		s.replyJSON(w, e.Status, map[string]any{"error": e.Message, "code": e.Code})
	case *control.ControlError:
		s.replyJSON(w, 409, map[string]any{"error": e.Message, "code": "refused", "detail": e.Detail})
	case *session.SettingsError:
		s.replyJSON(w, 409, map[string]any{"error": e.Message, "code": "refused"})
	default:
		s.replyJSON(w, 500, map[string]any{"error": err.Error(), "code": "error"})
	}
}

func (s *Server) replyBytes(w http.ResponseWriter, status int, body []byte, contentType string, headers map[string]string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) replyJSON(w http.ResponseWriter, status int, payload any) {
	b, _ := json.Marshal(payload)
	s.replyBytes(w, status, b, "application/json; charset=utf-8", nil)
}

func (s *Server) locationFromQuery(q map[string]string) string {
	if q["no_project"] == "1" {
		return ""
	}
	if q["cwd"] != "" {
		if validDir(q["cwd"]) {
			return q["cwd"]
		}
		return ""
	}
	return s.Hub.CWD()
}

func validDir(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func (s *Server) locationFromMap(m map[string]any) string {
	if m["no_project"] == true || m["no_project"] == "1" {
		return ""
	}
	if p, has := m["project"]; has && p == nil {
		return ""
	}
	if cwd, _ := m["cwd"].(string); cwd != "" {
		return cwd
	}
	return s.Hub.CWD()
}

func linkedFile(c *control.Controller, raw string) (string, error) {
	p, pErr := platform.ParseFileURLOrPath(raw)
	if pErr != nil {
		return "", newAPIError(400, "That is not a local file path.", "error")
	}
	workdir := fhruntime.CfgString(c.Agent.Cfg, "workdir", c.CWD)
	if !filepath.IsAbs(p) {
		p = filepath.Join(workdir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", newAPIError(404, "This file no longer exists.", "not_found")
	}
	allowed := false
	for _, root := range []string{workdir, c.Dir, os.TempDir()} {
		if absR, err := filepath.EvalSymlinks(root); err == nil {
			rel, rErr := filepath.Rel(absR, resolved)
			if rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				allowed = true
				break
			}
		}
	}
	if !allowed && !workbench.InRelatedWorktree(workdir, resolved) {
		return "", newAPIError(404, "This file is outside the session's working directory.", "not_found")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", newAPIError(404, "This file no longer exists.", "not_found")
	}
	return resolved, nil
}

func linkedFileInfo(p string) map[string]any {
	ext := strings.ToLower(filepath.Ext(p))
	canOpen := openExts[ext]
	return map[string]any{
		"path":         p,
		"name":         filepath.Base(p),
		"can_open":     canOpen,
		"can_browse":   workbench.HTMLFiles[ext],
		"can_edit":     editorExts[ext] || filepath.Base(p) == "Makefile" || filepath.Base(p) == "Dockerfile",
		"can_preview":  canOpen && previewExts[ext],
		"reveal_label": "Show in folder",
	}
}

func filePreview(p string) (map[string]any, error) {
	info := linkedFileInfo(p)
	ext := strings.ToLower(filepath.Ext(p))
	if ext == ".pdf" {
		st, _ := os.Stat(p)
		info["kind"] = "pdf"
		info["size"] = st.Size()
		return info, nil
	}
	if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" {
		st, _ := os.Stat(p)
		info["kind"] = "image"
		info["size"] = st.Size()
		return info, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, newAPIError(404, "Could not read file.", "error")
	}
	if len(raw) > TextPreview {
		return nil, newAPIError(413, "This file is too large to preview.", "too_large")
	}
	if ext == ".csv" || ext == ".tsv" {
		r := csv.NewReader(bytes.NewReader(raw))
		if ext == ".tsv" {
			r.Comma = '\t'
		}
		rows, _ := r.ReadAll()
		if len(rows) > 1000 {
			rows = rows[:1000]
		}
		info["kind"] = "csv"
		info["size"] = len(raw)
		info["rows"] = rows
		return info, nil
	}
	if workbench.HTMLFiles[ext] {
		info["kind"] = "html"
	} else {
		info["kind"] = "text"
	}
	info["size"] = len(raw)
	info["text"] = string(raw)
	return info, nil
}

func modelsReply(cfg map[string]any, list []map[string]string) map[string]any {
	cat, _ := models.LoadCatalog(models.CatalogPath())
	var modelsOut []map[string]any
	for _, item := range list {
		slug := item["slug"]
		meta := session.ModelMetadata(slug)
		displayName := item["name"]
		var provID, provName string
		var reasoning, vision bool
		if cat != nil {
			if pc, ent := models.FindModel(cat, "", slug); ent != nil {
				if ent.Name != "" {
					displayName = ent.Name
				}
				if pc != nil {
					provID = pc.ID
					provName = pc.Name
				}
				reasoning = ent.Reasoning
				vision = ent.Vision
				if meta.ContextWindow == 0 && ent.ContextWindow > 0 {
					meta.ContextWindow = ent.ContextWindow
				}
				if meta.MaxOutputTokens == 0 && ent.MaxOutput > 0 {
					meta.MaxOutputTokens = ent.MaxOutput
				}
			}
		}
		if displayName == "" || displayName == slug {
			displayName = models.FriendlyModelName(slug)
		}
		modelsOut = append(modelsOut, map[string]any{
			"slug":              slug,
			"name":              displayName,
			"display_name":      displayName,
			"provider_id":       provID,
			"provider_name":     provName,
			"reasoning":         reasoning,
			"vision":            vision,
			"context_window":    meta.ContextWindow,
			"max_output_tokens": meta.MaxOutputTokens,
			"efforts":           session.ModelEfforts(cfg, slug),
		})
	}
	if modelsOut == nil {
		modelsOut = []map[string]any{}
	}
	return map[string]any{
		"models":          modelsOut,
		"default_efforts": models.DefaultEfforts,
	}
}

func listFiles(cwd, q string) []string {
	if !validDir(cwd) {
		return []string{}
	}
	var names []string
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = cwd
	if out, err := cmd.Output(); err == nil {
		for _, item := range strings.Split(string(out), "\x00") {
			if item != "" {
				names = append(names, item)
				if len(names) >= FilesMax {
					break
				}
			}
		}
	} else {
		deadline := time.Now().Add(2 * time.Second)
		_ = filepath.WalkDir(cwd, func(p string, d os.DirEntry, wErr error) error {
			if time.Now().After(deadline) {
				return filepath.SkipAll
			}
			if wErr != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") && p != cwd {
					return filepath.SkipDir
				}
				if d.Name() == "node_modules" || d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(cwd, p)
			names = append(names, filepath.ToSlash(rel))
			if len(names) >= FilesMax {
				return filepath.SkipAll
			}
			return nil
		})
	}
	lowQ := strings.ToLower(q)
	var hits []string
	for _, n := range names {
		if lowQ == "" || strings.Contains(strings.ToLower(n), lowQ) {
			hits = append(hits, n)
			if len(hits) >= 30 {
				break
			}
		}
	}
	if hits == nil {
		return []string{}
	}
	return hits
}

func splitPath(p string) []string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isTrusted(cwd string) bool {
	tr := session.Trust(cwd)
	return tr != nil && *tr
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func ternaryAny(cond bool, a, b any) any {
	if cond {
		return a
	}
	return b
}

func jsonFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

var _ = hex.EncodeToString
