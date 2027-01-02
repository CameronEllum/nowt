package session

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"nowt/internal/assets"
	"nowt/internal/models"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
)

const TrashedAtSentinel = ".trashed-at"

const crockfordBase32 = "0123456789abcdefghjkmnpqrstvwxyz"

var sessionWords = []string{
	"moor", "crag", "beck", "tarn", "dale", "fell", "gill", "moss",
	"tor", "scar", "shaw", "brink", "knoll", "scree", "ridge", "vale",
	"glen", "heath", "mire", "fen", "cove", "cairn", "weir", "ford",
	"holm", "wold", "edge", "peak", "pike", "nab", "howe", "rigg",
	"sike", "burn", "loch", "kyle", "ness", "brae", "cwm", "lynn",
	"croft", "fold", "garth", "wynd", "snick", "lode", "clough", "slate",
}

// NewSessionID generates a short readable session ID like "moor-9x" that does not collide under sessionsRoot.
func NewSessionID(sessionsRoot string) string {
	for attempt := 0; attempt < 32; attempt++ {
		var b [4]byte
		_, _ = rand.Read(b[:])
		word := sessionWords[int(b[0])%len(sessionWords)]
		suf := string([]byte{crockfordBase32[b[1]&31], crockfordBase32[b[2]&31]})
		if attempt >= 24 {
			suf += string(crockfordBase32[b[3]&31])
		}
		sid := word + "-" + suf
		if sessionsRoot == "" {
			return sid
		}
		if _, err := os.Stat(filepath.Join(sessionsRoot, sid)); os.IsNotExist(err) {
			return sid
		}
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("nowt-%c%c%c", crockfordBase32[b[0]&31], crockfordBase32[b[1]&31], crockfordBase32[b[2]&31])
}

func SessionsDir() string   { return filepath.Join(platform.NowtHome(), "sessions") }
func WorkspacesDir() string { return filepath.Join(platform.NowtHome(), "workspaces") }
func TrashDir() string      { return filepath.Join(platform.NowtHome(), "trash") }

// CreateOptions configures a new session directory.
type CreateOptions struct {
	CWD         string
	Interactive bool
	Project     bool
	Web         bool
	Overrides   map[string]any
	Worktree    map[string]any
}

// NewConfig builds the frozen session config.json from global settings + overrides.
func NewConfig(cwd string, interactive bool, overrides map[string]any) map[string]any {
	s := LoadSettings()
	cfg := fhruntime.DefaultConfig()
	for k, v := range s {
		if k == "connections" || k == "active_connection" || k == "projects" || k == "web_projects" || k == "project_scripts" {
			continue
		}
		cfg[k] = v
	}
	if cid, _ := s["active_connection"].(string); cid != "" {
		cfg["connection_id"] = cid
	}
	for k, v := range overrides {
		if v != nil {
			cfg[k] = v
		}
	}
	if cwd != "" {
		cfg["workdir"] = cwd
	}
	if interactive {
		// FreeHand's default: 1000 iterations per user message. A config with
		// max_turns explicitly set to 0/null still means unlimited.
		if cfg["max_turns"] == nil {
			cfg["max_turns"] = 1000
		}
		if _, set := s["progress_updates"]; !set {
			if _, ovSet := overrides["progress_updates"]; !ovSet {
				cfg["progress_updates"] = true
			}
		}
	} else {
		if cfg["max_turns"] == nil {
			cfg["max_turns"] = 1000
		}
	}
	if gw, ok := cfg["gateway"].(map[string]any); ok {
		model := fhruntime.CfgString(cfg, "model", "")
		if routed := GatewayRoute(model, gw); routed != nil {
			for k, v := range routed {
				cfg[k] = v
			}
		}
	}
	model := fhruntime.CfgString(cfg, "model", "")
	for k, v := range ModelChanges(cfg, model) {
		cfg[k] = v
	}
	return cfg
}

// GatewayRoute resolves provider, api_base, api_key_env, auth, and accounts for a gateway config.
func GatewayRoute(model string, gw map[string]any) map[string]any {
	if gw == nil {
		return nil
	}
	base, _ := gw["api_base"].(string)
	if base == "" {
		return nil
	}
	keyEnv, _ := gw["api_key_env"].(string)
	if keyEnv == "" {
		keyEnv = "OPENAI_API_KEY"
	}
	low := strings.ToLower(fhruntime.BaseModel(model))
	prov := fhruntime.ProviderResponses
	apiBase := strings.TrimRight(base, "/")
	if strings.HasPrefix(low, "claude-") {
		prov = fhruntime.ProviderAnthropic
		if ab, _ := gw["anthropic_api_base"].(string); ab != "" {
			apiBase = strings.TrimRight(ab, "/")
		} else {
			apiBase = strings.TrimSuffix(apiBase, "/v1")
		}
	} else if strings.HasPrefix(low, "gemini-") {
		prov = fhruntime.ProviderChat
	}
	out := map[string]any{
		"provider":    prov,
		"api_base":    apiBase,
		"api_key_env": keyEnv,
		"auth":        "api_key",
	}
	if accts, ok := gw["accounts"]; ok {
		out["accounts"] = accts
	}
	return out
}

// ModelChanges returns context_window, max_output_tokens, and per-model overrides for model.
func ModelChanges(cfg map[string]any, model string) map[string]any {
	out := map[string]any{}
	if model == "" {
		return out
	}
	meta := ModelMetadata(model)
	if meta.ContextWindow > 0 {
		out["context_window"] = meta.ContextWindow
	}
	if meta.MaxOutputTokens > 0 {
		out["max_output_tokens"] = meta.MaxOutputTokens
	}
	if mo, ok := cfg["model_options"].(map[string]any); ok {
		if ov, ok := mo[model].(map[string]any); ok {
			for _, k := range []string{"context_window", "max_output_tokens", "image_max_bytes", "reasoning_effort", "request_extra", "service_tier"} {
				if v, exists := ov[k]; exists {
					out[k] = v
				}
			}
		}
	}
	return out
}

// ModelMetadata returns cached models.json metadata merged over bundled metadata.
func ModelMetadata(model string) models.ModelInfo {
	base := models.Lookup(model)
	cache := LoadModelsCache()
	if cache != nil {
		if mMap, ok := cache["models"].(map[string]any); ok {
			if raw, ok := mMap[model].(map[string]any); ok {
				if cw := int(jsonFloat(raw["context_window"])); cw > 0 {
					base.ContextWindow = cw
				}
				if mo := int(jsonFloat(raw["max_output_tokens"])); mo > 0 {
					base.MaxOutputTokens = mo
				}
				if dn, _ := raw["display_name"].(string); dn != "" {
					base.DisplayName = dn
				}
			}
		}
	}
	return models.CleanInfo(base)
}

func LoadModelsCache() map[string]any {
	if cat, err := models.LoadCatalog(models.CatalogPath()); err == nil && cat != nil && len(cat.Providers) > 0 {
		modsMap := map[string]any{}
		effMap := map[string]any{}
		for pid, p := range cat.Providers {
			if p == nil {
				continue
			}
			pEff := map[string]any{}
			for _, m := range p.Models {
				modsMap[m.ID] = map[string]any{
					"display_name":      m.Name,
					"context_window":    float64(m.ContextWindow),
					"max_output_tokens": float64(m.MaxOutput),
				}
				if len(m.Efforts) > 0 {
					pEff[m.ID] = strings.Join(m.Efforts, ",")
				}
			}
			if len(pEff) > 0 {
				effMap[pid] = pEff
			}
		}
		return map[string]any{"models": modsMap, "efforts": effMap}
	}
	raw, err := os.ReadFile(filepath.Join(platform.NowtHome(), "models.json"))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func ModelEfforts(cfg map[string]any, modelOverride ...string) []string {
	model := fhruntime.CfgString(cfg, "model", "")
	if len(modelOverride) > 0 && modelOverride[0] != "" {
		model = modelOverride[0]
	}
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	base := fhruntime.CfgString(cfg, "api_base", fhruntime.DefaultAPIBases[prov])
	var tables []map[string]map[string]string
	if cache := LoadModelsCache(); cache != nil {
		if rawEff, ok := cache["efforts"].(map[string]any); ok {
			tbl := map[string]map[string]string{}
			for svc, sub := range rawEff {
				if subMap, ok := sub.(map[string]any); ok {
					tbl[svc] = map[string]string{}
					for mk, mv := range subMap {
						if s, ok := mv.(string); ok {
							tbl[svc][mk] = s
						}
					}
				}
			}
			tables = append(tables, tbl)
		}
	}
	tables = append(tables, models.BundledEfforts())
	if lvls, found := models.Efforts(tables, base, model); found {
		return lvls
	}
	return append([]string{}, models.DefaultEfforts...)
}

func FitEffort(effort string, offered []string) string {
	return models.FitEffort(effort, offered)
}

// Create provisions a new session directory under $NOWT_HOME/sessions/<id>/.
func Create(opts CreateOptions) (string, error) {
	root := SessionsDir()
	sid := NewSessionID(root)
	sessDir := filepath.Join(root, sid)
	if err := platform.EnsurePrivateDir(sessDir); err != nil {
		return "", err
	}
	_ = platform.EnsurePrivateDir(filepath.Join(sessDir, "log"))
	_ = platform.EnsurePrivateDir(filepath.Join(sessDir, ".state"))

	cwd := opts.CWD
	var projVal any = nil
	if opts.Project && cwd != "" {
		abs, err := filepath.Abs(cwd)
		if err == nil {
			cwd = abs
		}
		projVal = ProjectKey(cwd)
		if opts.Worktree != nil {
			if wp, _ := opts.Worktree["project"].(string); wp != "" {
				projVal = wp
			}
		}
	} else if !opts.Project {
		if cwd == "" {
			cwd = filepath.Join(WorkspacesDir(), sid)
			_ = platform.EnsurePrivateDir(cwd)
		}
	}

	cfg := NewConfig(cwd, opts.Interactive, opts.Overrides)
	cfg["project_instructions"] = opts.Project

	sessMeta := map[string]any{
		"id":          sid,
		"cwd":         cwd,
		"project":     projVal,
		"created":     time.Now().Format("2006-01-02T15:04:05-0700"),
		"interactive": opts.Interactive,
	}
	if opts.Worktree != nil {
		sessMeta["worktree"] = opts.Worktree
	}
	if err := AtomicWriteJSON(filepath.Join(sessDir, "session.json"), sessMeta); err != nil {
		return "", err
	}
	if err := AtomicWriteYAML(filepath.Join(sessDir, "config.yaml"), cfg); err != nil {
		return "", err
	}
	promptText := assets.PromptMD
	if err := platform.AtomicWriteFile(filepath.Join(sessDir, "prompt.md"), []byte(promptText), 0o600); err != nil {
		return "", err
	}
	return sessDir, nil
}

// Info reads summary metadata for a session directory.
func Info(sessDir string) map[string]any {
	raw, err := os.ReadFile(filepath.Join(sessDir, "session.json"))
	if err != nil {
		return nil
	}
	var info map[string]any
	if json.Unmarshal(raw, &info) != nil || info == nil {
		return nil
	}
	info["id"] = filepath.Base(sessDir)
	info["path"] = sessDir
	if _, hasTitle := info["title"]; !hasTitle {
		info["title"] = ""
	}
	if prev := FirstPromptSnippet(sessDir); prev != "" {
		info["preview"] = prev
	}

	var meta map[string]any
	if mRaw, err := os.ReadFile(filepath.Join(sessDir, ".state", "meta.json")); err == nil {
		_ = json.Unmarshal(mRaw, &meta)
	}
	info["meta"] = meta
	if meta != nil {
		info["turns"] = int(jsonFloat(meta["turn"]))
	} else {
		info["turns"] = 0
	}

	updated := 0.0
	if st, err := os.Stat(filepath.Join(sessDir, "session.json")); err == nil {
		updated = float64(st.ModTime().UnixMilli()) / 1000.0
	}
	for _, cand := range []string{
		filepath.Join(sessDir, ".state", "meta.json"),
		filepath.Join(sessDir, "log", "journal.jsonl"),
		filepath.Join(sessDir, "transcript.json"),
	} {
		if st, err := os.Stat(cand); err == nil {
			t := float64(st.ModTime().UnixMilli()) / 1000.0
			if t > updated {
				updated = t
			}
		}
	}
	info["updated"] = updated

	asked := updated
	if msgRaw, err := os.ReadFile(filepath.Join(sessDir, "messages.json")); err == nil {
		var msgs []map[string]any
		if json.Unmarshal(msgRaw, &msgs) == nil && len(msgs) > 0 {
			if t := jsonFloat(msgs[len(msgs)-1]["time"]); t > 0 {
				asked = t
			}
		}
	}
	info["asked"] = asked
	return info
}

// AllSessions returns all sessions under $NOWT_HOME/sessions sorted newest-first by updated/asked.
func AllSessions() []map[string]any {
	root := SessionsDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		d := filepath.Join(root, entry.Name())
		if info := Info(d); info != nil {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return jsonFloat(out[i]["updated"]) > jsonFloat(out[j]["updated"])
	})
	return out
}

// ProjectPath returns the canonical project folder for session info s, or "" if No project.
func ProjectPath(s map[string]any) string {
	if s == nil {
		return ""
	}
	if wt, ok := s["worktree"].(map[string]any); ok {
		if p, _ := wt["project"].(string); p != "" {
			return p
		}
	}
	if p, ok := s["project"].(string); ok && p != "" {
		return p
	}
	if _, hasProj := s["project"]; hasProj && s["project"] == nil {
		return ""
	}
	cwd, _ := s["cwd"].(string)
	return cwd
}

func SetTitle(sessDir, title string) error {
	p := filepath.Join(sessDir, "session.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	if title == "" {
		delete(data, "title")
	} else {
		data["title"] = title
	}
	return AtomicWriteJSON(p, data)
}

// TUILockPath returns the interactive TUI pane lock path for a session directory.
func TUILockPath(sessDir string) string {
	return filepath.Join(sessDir, ".state", "tui.lock")
}

// IsActive reports whether another Nowt TUI or agent run currently holds a lock on sessDir.
func IsActive(sessDir string) bool {
	if strings.TrimSpace(sessDir) == "" {
		return false
	}
	return platform.IsLocked(TUILockPath(sessDir)) || platform.IsLocked(filepath.Join(sessDir, ".state", "session.lock"))
}

// Trash moves a session directory to $NOWT_HOME/trash/<id>, refusing if active in another process.
func Trash(sessDir string) error {
	lockPath := filepath.Join(sessDir, ".state", "session.lock")
	l, err := platform.LockFile(lockPath, false, true)
	if err != nil {
		return fmt.Errorf("session is busy in another process")
	}
	_ = l.Unlock()

	if err := platform.EnsurePrivateDir(TrashDir()); err != nil {
		return err
	}
	sid := filepath.Base(sessDir)
	target := filepath.Join(TrashDir(), sid)
	if _, err := os.Stat(target); err == nil {
		target = filepath.Join(TrashDir(), fmt.Sprintf("%s-%d", sid, time.Now().Unix()))
	}
	_ = platform.AtomicWriteFile(filepath.Join(sessDir, TrashedAtSentinel), []byte(fmt.Sprintf("%d\n", time.Now().Unix())), 0o600)
	return os.Rename(sessDir, target)
}

// FirstPromptSnippet returns a concise cleaned snippet of the first user prompt in sessDir's journal.
func FirstPromptSnippet(sessDir string) string {
	f, err := os.Open(filepath.Join(sessDir, "log", "journal.jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 8192), 256*1024)
	for lines := 0; lines < 64 && sc.Scan(); lines++ {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if kind, _ := ev["kind"].(string); kind != "user" {
			continue
		}
		if ctxOnly, _ := ev["context_only"].(bool); ctxOnly {
			continue
		}
		txt, _ := ev["text"].(string)
		clean := strings.Join(strings.Fields(txt), " ")
		if clean == "" {
			continue
		}
		r := []rune(clean)
		if len(r) > 48 {
			return strings.TrimSpace(string(r[:47])) + "…"
		}
		return clean
	}
	return ""
}

// FindByPrefix resolves a session by exact ID, ID prefix, short-ID word or 2-char suffix, or title substring.
func FindByPrefix(query string) (string, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", fmt.Errorf("empty session query")
	}
	all := AllSessions()

	var prefixMatches, partMatches, titleMatches []string
	for _, s := range all {
		id, _ := s["id"].(string)
		lowID := strings.ToLower(id)
		if lowID == q {
			return filepath.Join(SessionsDir(), id), nil
		}
		if strings.HasPrefix(lowID, q) {
			prefixMatches = append(prefixMatches, id)
		}
		if word, suffix, ok := strings.Cut(lowID, "-"); ok {
			// Match either the short word ("moor"), 2-char suffix ("9x"), or legacy trailing hex segment.
			lastDash := strings.LastIndex(lowID, "-")
			tail := lowID[lastDash+1:]
			if word == q || suffix == q || tail == q || (len(q) >= 2 && strings.HasPrefix(tail, q)) {
				partMatches = append(partMatches, id)
			}
		}
		if title, _ := s["title"].(string); title != "" && strings.Contains(strings.ToLower(title), q) {
			titleMatches = append(titleMatches, id)
		}
	}

	pick := func(matches []string, kind string) (string, bool, error) {
		if len(matches) == 1 {
			return filepath.Join(SessionsDir(), matches[0]), true, nil
		}
		if len(matches) > 1 {
			return "", true, fmt.Errorf("ambiguous session %s %q (%d matches: %s)", kind, query, len(matches), strings.Join(matches, ", "))
		}
		return "", false, nil
	}

	if path, handled, err := pick(prefixMatches, "prefix"); handled {
		return path, err
	}
	if path, handled, err := pick(partMatches, "token"); handled {
		return path, err
	}
	if path, handled, err := pick(titleMatches, "title"); handled {
		return path, err
	}
	return "", fmt.Errorf("no session matching %q", query)
}

// LatestForCWD returns the most recent session matching cwd (optionally requiring interactive).
func LatestForCWD(cwd string, interactiveOnly bool) string {
	key := ProjectKey(cwd)
	for _, s := range AllSessions() {
		if interactiveOnly {
			if inter, _ := s["interactive"].(bool); !inter {
				continue
			}
		}
		scwd, _ := s["cwd"].(string)
		if ProjectKey(scwd) == key || scwd == cwd {
			return s["path"].(string)
		}
	}
	return ""
}

func SaveSessionSetting(sessCfg map[string]any, key string, val any) {
	_ = WithSettingsLock(func() error {
		s, err := ReadSettings()
		if err != nil {
			return err
		}
		activeCID, _ := s["active_connection"].(string)
		sessCID, _ := sessCfg["connection_id"].(string)
		if activeCID != "" && sessCID != "" && activeCID != sessCID {
			return nil
		}
		s[key] = val
		SyncConnection(s)
		return WriteSettings(s)
	})
}

func AtomicWriteYAML(path string, v any) error {
	b, err := fhruntime.MarshalYAML2(v)
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(path, b, 0o600)
}

func AtomicWriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(path, append(b, '\n'), 0o600)
}

func jsonFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}
