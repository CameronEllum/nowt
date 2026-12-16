package workbench

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"freehand/internal/connections"
	"freehand/internal/control"
	"freehand/internal/gitflow"
	"freehand/internal/limits"
	"freehand/internal/platform"
	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
	"freehand/internal/terminals"
)

type WorkbenchError struct {
	Status  int
	Code    string
	Message string
}

func (e *WorkbenchError) Error() string { return e.Message }

// HubAPI decouples Workbench from server.Hub.
type HubAPI interface {
	CWD() string
	Build() string
	Busy() bool
	Controller(sid string) (*control.Controller, error)
	ControllerIfLoaded(sid string) *control.Controller
	ListedSessions() []map[string]any
	Projects(cwd string, limit int) []map[string]any
	Row(s map[string]any) map[string]any
	Credentials() []map[string]any
	ListProject(raw string, listed bool) (string, error)
}

var AdvancedKeys = map[string]bool{
	"provider": true, "model": true, "api_base": true, "api_key_env": true, "auth": true,
	"reasoning_effort": true, "gateway": true, "request_extra": true, "bash_timeout_s": true,
	"retry_budget_s": true, "shell_environment_policy": true, "request_max_retries": true,
	"stream_max_retries": true, "unbounded_connection_retries": true, "stream_idle_timeout_ms": true,
	"compaction": true, "context_window": true, "max_output_tokens": true,
	"image_max_bytes": true, "model_options": true, "service_tier": true, "shell": true,
}

var (
	commitHexRe   = regexp.MustCompile(`^[a-fA-F0-9]{4,64}$`)
	trashIDRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	skillNameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,80}$`)
	envVarUpperRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,100}$`)
	remoteNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

type Workbench struct {
	Hub       HubAPI
	Started   float64
	mu        sync.RWMutex
	Terminals map[string]*terminals.Terminal
}

func New(hub HubAPI) *Workbench {
	_ = platform.EnsurePrivateDir(platform.FreehandHome())
	return &Workbench{
		Hub:       hub,
		Started:   float64(time.Now().UnixMilli()) / 1000.0,
		Terminals: map[string]*terminals.Terminal{},
	}
}

func (w *Workbench) TerminalsRunning() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for _, t := range w.Terminals {
		if t.Running() {
			return true
		}
	}
	return false
}

func (w *Workbench) Close() {
	w.mu.Lock()
	terms := make([]*terminals.Terminal, 0, len(w.Terminals))
	for _, t := range w.Terminals {
		terms = append(terms, t)
	}
	w.Terminals = map[string]*terminals.Terminal{}
	w.mu.Unlock()
	for _, t := range terms {
		t.Close()
	}
}

func Inside(root, raw string, mustExist bool) (string, error) {
	for _, r := range raw {
		if r < 32 {
			return "", &WorkbenchError{Status: 400, Code: "workbench", Message: "Invalid path."}
		}
	}
	absRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		absRoot, _ = filepath.Abs(root)
	}
	if raw == "" {
		raw = "."
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(absRoot, raw)
	}
	var resolved string
	if mustExist {
		resolved, err = filepath.EvalSymlinks(target)
		if err != nil {
			return "", &WorkbenchError{Status: 404, Code: "workbench", Message: "That path no longer exists."}
		}
	} else {
		resolved, _ = filepath.Abs(target)
	}
	rel, rErr := filepath.Rel(absRoot, resolved)
	if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", &WorkbenchError{Status: 403, Code: "workbench", Message: "That path is outside this working folder."}
	}
	return resolved, nil
}

// InRelatedWorktree checks whether path resides inside another registered live worktree of cwd's git repo.
func InRelatedWorktree(cwd, path string) bool {
	return gitflow.InRelatedWorktree(cwd, path)
}

func (w *Workbench) IdleFolder(cwd string, checkTerms bool) error {
	var running []string
	if checkTerms {
		w.mu.RLock()
		for _, t := range w.Terminals {
			if t.Running() {
				running = append(running, t.CWD)
			}
		}
		w.mu.RUnlock()
	}
	return w.checkFolderIdle(cwd, running)
}

func (w *Workbench) idleFolderLocked(cwd string, checkTerms bool) error {
	var running []string
	if checkTerms {
		for _, t := range w.Terminals {
			if t.Running() {
				running = append(running, t.CWD)
			}
		}
	}
	return w.checkFolderIdle(cwd, running)
}

func (w *Workbench) checkFolderIdle(cwd string, runningTermCWDs []string) error {
	absCWD, _ := filepath.Abs(cwd)
	for _, tc := range runningTermCWDs {
		tCWD, _ := filepath.Abs(tc)
		if tCWD == absCWD {
			return &WorkbenchError{Status: 409, Code: "workbench", Message: "Close terminals in this working folder before moving or removing it."}
		}
	}
	for _, rec := range session.AllSessions() {
		scwd, _ := rec["cwd"].(string)
		sAbs, _ := filepath.Abs(scwd)
		if sAbs == absCWD {
			p, _ := rec["path"].(string)
			if ctrl := w.Hub.ControllerIfLoaded(filepath.Base(p)); ctrl != nil && ctrl.Busy() {
				return &WorkbenchError{Status: 409, Code: "workbench", Message: "A session is working in this folder."}
			}
			if platform.IsLocked(filepath.Join(p, ".state", "session.lock")) {
				return &WorkbenchError{Status: 409, Code: "workbench", Message: "A session is working in this folder."}
			}
		}
	}
	return nil
}

func (w *Workbench) context(data map[string]any) (*control.Controller, string, error) {
	sid, _ := data["session"].(string)
	if sid == "" {
		return nil, "", &WorkbenchError{Status: 409, Code: "workbench", Message: "Open or create a conversation first."}
	}
	c, err := w.Hub.Controller(sid)
	if err != nil {
		return nil, "", err
	}
	cwd := fhruntime.CfgString(c.Agent.Cfg, "workdir", c.CWD)
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return nil, "", &WorkbenchError{Status: 409, Code: "workbench", Message: "The working folder is missing."}
	}
	return c, cwd, nil
}

func (w *Workbench) Get(action string, query map[string]string) (map[string]any, error) {
	switch action {
	case "connections":
		return connections.Overview(), nil
	case "state":
		return ReadUIState(), nil
	case "health":
		_, gitErr := exec.LookPath("git")
		var cfgErrStr any
		if _, err := session.ReadSettings(); err != nil {
			cfgErrStr = err.Error()
		}
		w.mu.RLock()
		nTerms := len(w.Terminals)
		w.mu.RUnlock()
		return map[string]any{
			"version":      fhruntime.Version,
			"pid":          os.Getpid(),
			"started":      w.Started,
			"busy":         w.Hub.Busy(),
			"build":        w.Hub.Build(),
			"home":         platform.FreehandHome(),
			"git":          gitErr == nil,
			"disk_free":    uint64(1024 * 1024 * 1024),
			"ui_bytes":     UIStateSize(),
			"terminals":    nTerms,
			"config_ok":    cfgErrStr == nil,
			"config_error": cfgErrStr,
		}, nil
	case "trash":
		return map[string]any{"items": allTrashRecords()}, nil
	case "workspaces":
		return w.listWorkspaces(), nil
	case "usage", "tasks":
		return w.usageTasks(), nil
	case "limits":
		var items []map[string]any
		fresh := query["fresh"] == "1"
		for _, cred := range w.Hub.Credentials() {
			if cred["present"] == true {
				id, _ := cred["id"].(string)
				if res := limits.Read(id, fresh); res != nil {
					items = append(items, map[string]any{
						"id": id, "name": cred["name"], "state": res.State,
						"plan": res.Plan, "source": res.Source, "windows": res.Windows, "error": res.Error,
					})
				}
			}
		}
		if items == nil {
			items = []map[string]any{}
		}
		return map[string]any{"items": items}, nil
	case "model-metadata":
		m := query["model"]
		if len(m) > 500 {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid model ID."}
		}
		return map[string]any{"model": m, "metadata": session.ModelMetadata(m)}, nil
	case "advanced":
		s, err := session.ReadSettings()
		if err != nil {
			s = map[string]any{}
		}
		vals := map[string]any{}
		for k, v := range s {
			if AdvancedKeys[k] {
				vals[k] = v
			}
		}
		return map[string]any{
			"values": vals,
			"defaults": map[string]any{
				"models":           session.DefaultModels,
				"reasoning_effort": fhruntime.DefaultConfig()["reasoning_effort"],
			},
			"providers": []string{"openai-responses", "openai-chat", "anthropic", "copilot"},
		}, nil
	case "skills":
		root := filepath.Join(platform.FreehandHome(), "skills")
		var items []map[string]any
		if entries, err := os.ReadDir(root); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				skPath := filepath.Join(root, e.Name(), "SKILL.md")
				if raw, err := os.ReadFile(skPath); err == nil && len(raw) <= 1_000_000 {
					items = append(items, map[string]any{"name": e.Name(), "text": string(raw), "path": skPath})
				}
			}
		}
		if items == nil {
			items = []map[string]any{}
		}
		return map[string]any{"items": items}, nil
	case "git-summary", "scripts":
		_, cwd, proj, err := w.place(queryToMap(query))
		if err != nil {
			return nil, err
		}
		if action == "scripts" {
			return map[string]any{"items": readProjectScripts(proj), "project": proj}, nil
		}
		sum, gErr := gitflow.Summary(cwd, query["pr"] != "0")
		if gErr != nil {
			return nil, &WorkbenchError{Status: 409, Message: gErr.Error()}
		}
		return sum, nil
	}

	c, cwd, err := w.context(queryToMap(query))
	if err != nil {
		return nil, err
	}
	switch action {
	case "files":
		base := cwd
		if query["root"] == "session" {
			base = c.Dir
		}
		folder, err := Inside(base, query["path"], true)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			return nil, &WorkbenchError{Status: 400, Message: "Select a directory."}
		}
		var rows []map[string]any
		for _, e := range entries {
			if e.Name() == ".git" {
				continue
			}
			info, iErr := e.Info()
			if iErr != nil {
				continue
			}
			rows = append(rows, map[string]any{
				"name":      e.Name(),
				"path":      filepath.Join(folder, e.Name()),
				"directory": e.IsDir(),
				"bytes":     info.Size(),
				"modified":  float64(info.ModTime().UnixMilli()) / 1000.0,
				"symlink":   info.Mode()&os.ModeSymlink != 0,
			})
			if len(rows) >= 2000 {
				break
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			di, dj := rows[i]["directory"].(bool), rows[j]["directory"].(bool)
			if di != dj {
				return di
			}
			return strings.ToLower(rows[i]["name"].(string)) < strings.ToLower(rows[j]["name"].(string))
		})
		if rows == nil {
			rows = []map[string]any{}
		}
		return map[string]any{"root": base, "folder": folder, "items": rows, "cut": len(rows) == 2000}, nil
	case "git":
		return gitStatus(cwd)
	case "git-commit":
		rev := query["commit"]
		if !commitHexRe.MatchString(rev) {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid commit ID."}
		}
		root, err := gitRootWB(cwd)
		if err != nil {
			return nil, err
		}
		patch, err := runGitCmd(root, "show", "--no-ext-diff", "--no-textconv", "--no-color", rev, "--")
		if err != nil {
			return nil, err
		}
		cut := len(patch) > 400_000
		if cut {
			patch = patch[:400_000]
		}
		return map[string]any{"patch": patch, "cut": cut}, nil
	case "git-diff":
		root, err := gitRootWB(cwd)
		if err != nil {
			return nil, err
		}
		full, err := Inside(root, query["path"], false)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(root, full)
		rel = filepath.ToSlash(rel)
		var patch string
		if query["untracked"] == "1" {
			raw, rErr := os.ReadFile(full)
			if rErr != nil || len(raw) > 1_000_000 {
				return nil, &WorkbenchError{Status: 400, Message: "This file is too large or missing."}
			}
			lines := strings.Split(string(raw), "\n")
			for i, ln := range lines {
				lines[i] = "+" + ln
			}
			patch = strings.Join(lines, "\n")
		} else {
			args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color"}
			if query["staged"] == "1" {
				args = append(args, "--cached")
			}
			args = append(args, "--", rel)
			patch, err = runGitCmd(root, args...)
			if err != nil {
				return nil, err
			}
		}
		cut := len(patch) > 400_000
		if cut {
			patch = patch[:400_000]
		}
		return map[string]any{"patch": patch, "cut": cut, "path": rel}, nil
	case "terminals":
		after, _ := strconv.Atoi(query["after"])
		tid := query["id"]
		sid := filepath.Base(c.Dir)
		w.mu.RLock()
		var items []map[string]any
		for _, t := range w.Terminals {
			if t.Owner == sid && (tid == "" || tid == t.ID) {
				items = append(items, t.Read(after))
			}
		}
		w.mu.RUnlock()
		if items == nil {
			items = []map[string]any{}
		}
		return map[string]any{"items": items}, nil
	case "csv":
		p, err := Inside(cwd, query["path"], true)
		if err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) > 2_000_000 {
			return nil, &WorkbenchError{Status: 400, Message: "CSV preview is limited to 2 MB."}
		}
		r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))))
		if strings.EqualFold(filepath.Ext(p), ".tsv") {
			r.Comma = '\t'
		}
		var rows [][]string
		for {
			rec, rErr := r.Read()
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				return nil, &WorkbenchError{Status: 400, Message: "Could not parse CSV."}
			}
			if len(rec) > 100 {
				rec = rec[:100]
			}
			rows = append(rows, rec)
			if len(rows) > 1000 {
				break
			}
		}
		cut := len(rows) > 1000
		if cut {
			rows = rows[:1000]
		}
		return map[string]any{"rows": rows, "cut": cut, "path": p}, nil
	}
	return nil, &WorkbenchError{Status: 404, Message: "Not found."}
}

func (w *Workbench) Post(action string, data map[string]any) (map[string]any, error) {
	switch action {
	case "connection":
		res, status, err := connections.Mutate(data)
		if err != nil {
			return nil, &WorkbenchError{Status: status, Message: err.Error()}
		}
		return res, nil
	case "connection-models":
		cid, _ := data["id"].(string)
		cfg := connections.PickerConfig(cid, w.Hub.CWD())
		if rawCfg, ok := data["config"].(map[string]any); ok {
			for k, v := range rawCfg {
				cfg[k] = v
			}
		}
		list, err := connections.DiscoverModels(context.Background(), cfg)
		if err != nil {
			code, msg := connections.DiscoveryError(err)
			return nil, &WorkbenchError{Status: 502, Code: "discovery_" + code, Message: msg}
		}
		return map[string]any{"models": list}, nil
	case "limits-install":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm the installation first."}
		}
		svc, _ := data["service"].(string)
		return limits.Install(svc), nil
	case "state":
		changes, _ := data["changes"].(map[string]any)
		client, _ := data["client"].(string)
		return PatchUIState(changes, client, data["seq"]), nil
	case "endpoint-key":
		name, _ := data["name"].(string)
		if !envVarUpperRe.MatchString(name) {
			return nil, &WorkbenchError{Status: 400, Message: "Use an uppercase environment-variable name."}
		}
		val, hasVal := data["key"].(string)
		if !hasVal || data["key"] == nil {
			val = ""
		} else {
			val = strings.TrimSpace(val)
		}
		if _, err := fhStoreSetKey(name, val); err != nil {
			return nil, &WorkbenchError{Status: 500, Message: err.Error()}
		}
		return map[string]any{"ok": true}, nil
	case "advanced":
		values, _ := data["values"].(map[string]any)
		if values == nil {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid settings object."}
		}
		for k := range values {
			if !AdvancedKeys[k] {
				return nil, &WorkbenchError{Status: 400, Message: fmt.Sprintf("Unknown advanced setting %q.", k)}
			}
		}
		if err := session.WithSettingsLock(func() error {
			s, err := session.ReadSettings()
			if err != nil {
				return err
			}
			for k, v := range values {
				if v == nil {
					delete(s, k)
				} else {
					s[k] = v
				}
			}
			session.SyncConnection(s)
			return session.WriteSettings(s)
		}); err != nil {
			return nil, &WorkbenchError{Status: 400, Message: err.Error()}
		}
		return map[string]any{"ok": true}, nil
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	switch action {
	case "restore":
		id, _ := data["id"].(string)
		if !trashIDRe.MatchString(id) {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid trash entry."}
		}
		src := filepath.Join(session.TrashDir(), id)
		if _, err := os.Stat(filepath.Join(src, "session.json")); err != nil {
			return nil, &WorkbenchError{Status: 404, Message: "Not a session."}
		}
		dst := filepath.Join(session.SessionsDir(), id)
		if _, err := os.Stat(dst); err == nil {
			return nil, &WorkbenchError{Status: 409, Message: "A session already has this name."}
		}
		_ = os.Remove(filepath.Join(src, session.TrashedAtSentinel))
		if err := os.Rename(src, dst); err != nil {
			return nil, &WorkbenchError{Status: 500, Message: err.Error()}
		}
		return map[string]any{"id": id}, nil
	case "purge":
		id, _ := data["id"].(string)
		if !trashIDRe.MatchString(id) || data["confirm"] != id {
			return nil, &WorkbenchError{Status: 400, Message: "Type the session ID to permanently delete it."}
		}
		p := filepath.Join(session.TrashDir(), id)
		if _, err := os.Stat(filepath.Join(p, "session.json")); err != nil {
			return nil, &WorkbenchError{Status: 404, Message: "Not a session."}
		}
		_ = platform.RemoveAll(p)
		_ = platform.RemoveAll(filepath.Join(platform.FreehandHome(), "trace", id))
		return map[string]any{"ok": true}, nil
	case "cleanup":
		id, _ := data["id"].(string)
		if id == "" || data["confirm"] != id {
			return nil, &WorkbenchError{Status: 400, Message: "Type the workspace ID to confirm removal."}
		}
		p, err := Inside(session.WorkspacesDir(), id, true)
		if err != nil {
			return nil, err
		}
		if err := w.idleFolderLocked(p, true); err != nil {
			return nil, err
		}
		_ = platform.RemoveAll(p)
		return map[string]any{"ok": true}, nil
	case "skill":
		name, _ := data["name"].(string)
		if !skillNameRe.MatchString(name) {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid skill name."}
		}
		root := filepath.Join(platform.FreehandHome(), "skills")
		dir := filepath.Join(root, name)
		target := filepath.Join(dir, "SKILL.md")
		if data["remove"] == true {
			if data["confirm"] != true {
				return nil, &WorkbenchError{Status: 400, Message: "Confirm removal."}
			}
			_ = os.Remove(target)
			return map[string]any{"ok": true}, nil
		}
		text, _ := data["text"].(string)
		if text == "" || len(text) > 1_000_000 {
			return nil, &WorkbenchError{Status: 400, Message: "Skill text is empty or too large."}
		}
		if _, err := os.Stat(target); err == nil && data["replace"] != true {
			return nil, &WorkbenchError{Status: 409, Message: "This skill exists. Confirm replacement."}
		}
		_ = platform.AtomicWriteFile(target, []byte(text), 0o600)
		return map[string]any{"ok": true}, nil
	case "repair-config":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm reset."}
		}
		p := session.SettingsPath()
		backup := filepath.Join(filepath.Dir(p), fmt.Sprintf("config.recovery-%d.json", time.Now().UnixNano()))
		_ = os.Rename(p, backup)
		_ = session.WriteSettings(map[string]any{})
		return map[string]any{"backup": backup}, nil
	case "scripts":
		_, _, proj, err := w.place(data)
		if err != nil || proj == "" {
			return nil, &WorkbenchError{Status: 409, Message: "Project scripts belong to a project."}
		}
		saved, sErr := saveProjectScripts(proj, data["items"])
		if sErr != nil {
			return nil, sErr
		}
		return map[string]any{"items": saved}, nil
	}

	c, cwd, err := w.context(data)
	if err != nil {
		return nil, err
	}
	sid := filepath.Base(c.Dir)

	switch action {
	case "terminal":
		op, _ := data["action"].(string)
		if op == "start" {
			if len(w.Terminals) >= 12 {
				return nil, &WorkbenchError{Status: 409, Code: "workbench", Message: "Close a terminal before opening another (maximum 12)."}
			}
			name, _ := data["name"].(string)
			term, err := terminals.Start(cwd, sid, name)
			if err != nil {
				return nil, &WorkbenchError{Status: 409, Code: "workbench", Message: err.Error()}
			}
			w.Terminals[term.ID] = term
			if cmdText, _ := data["command"].(string); cmdText != "" {
				_ = term.Write(strings.TrimSpace(cmdText) + "\r")
			}
			return term.Read(0), nil
		}
		tid, _ := data["id"].(string)
		term := w.Terminals[tid]
		if term == nil || term.Owner != sid {
			return nil, &WorkbenchError{Status: 404, Code: "workbench", Message: "No such terminal in this session."}
		}
		switch op {
		case "input":
			txt, _ := data["text"].(string)
			if err := term.Write(txt); err != nil {
				return nil, &WorkbenchError{Status: 400, Message: err.Error()}
			}
		case "resize":
			rows := int(jsonFloat(data["rows"]))
			cols := int(jsonFloat(data["cols"]))
			if rows == 0 {
				rows = 30
			}
			if cols == 0 {
				cols = 100
			}
			_ = term.Resize(rows, cols)
		case "close":
			term.Close()
			delete(w.Terminals, tid)
		default:
			return nil, &WorkbenchError{Status: 400, Message: "Unknown terminal operation."}
		}
		return map[string]any{"ok": true}, nil
	case "open-folder":
		_ = platform.OpenPath(cwd)
		return map[string]any{"ok": true}, nil
	case "editor":
		editor, _ := data["editor"].(string)
		if editor == "" {
			editor = "code"
		}
		p, _ := data["path"].(string)
		target, err := Inside(cwd, p, true)
		if err != nil {
			return nil, err
		}
		line := int(jsonFloat(data["line"]))
		if err := platform.OpenInGUIEditor(editor, target, line); err != nil {
			return nil, &WorkbenchError{Status: 409, Message: err.Error()}
		}
		return map[string]any{"ok": true}, nil
	case "git":
		return w.postGit(cwd, data)
	}
	return nil, &WorkbenchError{Status: 404, Message: "Not found."}
}

func (w *Workbench) postGit(cwd string, data map[string]any) (map[string]any, error) {
	if err := w.IdleFolder(cwd, false); err != nil {
		return nil, err
	}
	root, err := gitRootWB(cwd)
	if err != nil {
		return nil, err
	}
	op, _ := data["action"].(string)
	var paths []string
	if rawPaths, ok := data["paths"].([]any); ok {
		for _, rp := range rawPaths {
			if s, ok := rp.(string); ok {
				full, iErr := Inside(root, s, false)
				if iErr != nil {
					return nil, iErr
				}
				rel, _ := filepath.Rel(root, full)
				paths = append(paths, filepath.ToSlash(rel))
			}
		}
	}
	ref, _ := data["branch"].(string)

	switch op {
	case "stage":
		out, err := runGitCmd(root, append([]string{"add", "--"}, paths...)...)
		return map[string]any{"output": out}, err
	case "unstage":
		args := append([]string{"restore", "--staged", "--"}, paths...)
		out, err := runGitCmd(root, args...)
		return map[string]any{"output": out}, err
	case "discard":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm discarding changes."}
		}
		out, err := runGitCmd(root, append([]string{"restore", "--worktree", "--"}, paths...)...)
		return map[string]any{"output": out}, err
	case "commit":
		msg, _ := data["message"].(string)
		if strings.TrimSpace(msg) == "" {
			return nil, &WorkbenchError{Status: 400, Message: "Write a commit message."}
		}
		out, err := runGitCmd(root, "commit", "-m", msg)
		return map[string]any{"output": out}, err
	case "commit-all":
		msg, _ := data["message"].(string)
		out, err := gitflow.CommitAll(root, msg)
		return map[string]any{"output": out}, err
	case "commit-push":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm the push."}
		}
		msg, _ := data["message"].(string)
		out1, err := gitflow.CommitAll(root, msg)
		if err != nil {
			return nil, err
		}
		out2, err := gitflow.Push(root)
		return map[string]any{"output": out1 + out2}, err
	case "push-auto":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm the push."}
		}
		out, err := gitflow.Push(root)
		return map[string]any{"output": out}, err
	case "create-pr":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm creating PR."}
		}
		if msg, _ := data["message"].(string); strings.TrimSpace(msg) != "" {
			_, _ = gitflow.CommitAll(root, msg)
		}
		title, _ := data["title"].(string)
		body, _ := data["body"].(string)
		return gitflow.CreatePR(root, title, body)
	case "merge-back":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm merge back."}
		}
		return gitflow.MergeBack(root)
	case "switch":
		if err := validateGitBranchRef(root, ref); err != nil {
			return nil, err
		}
		out, err := runGitCmd(root, "switch", ref)
		return map[string]any{"output": out}, err
	case "branch":
		if err := validateGitBranchRef(root, ref); err != nil {
			return nil, err
		}
		out, err := runGitCmd(root, "switch", "-c", ref)
		return map[string]any{"output": out}, err
	case "merge":
		if err := validateGitBranchRef(root, ref); err != nil {
			return nil, err
		}
		out, err := runGitCmd(root, "merge", "--no-edit", ref)
		return map[string]any{"output": out}, err
	case "fetch":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm fetch."}
		}
		out, err := runGitCmd(root, "fetch")
		return map[string]any{"output": out}, err
	case "pull":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm pull."}
		}
		out, err := runGitCmd(root, "pull", "--ff-only")
		return map[string]any{"output": out}, err
	case "push":
		if data["confirm"] != true {
			return nil, &WorkbenchError{Status: 400, Message: "Confirm push."}
		}
		out, err := gitflow.Push(root)
		return map[string]any{"output": out}, err
	case "stash":
		out, err := runGitCmd(root, "stash")
		return map[string]any{"output": out}, err
	case "stash-pop":
		out, err := runGitCmd(root, "stash", "pop")
		return map[string]any{"output": out}, err
	case "worktree-add":
		base, _ := data["base"].(string)
		target, err := gitflow.NewWorktree(root, ref, base)
		if err != nil {
			return nil, &WorkbenchError{Status: 409, Message: err.Error()}
		}
		_, _ = w.Hub.ListProject(target, true)
		return map[string]any{"path": target}, nil
	case "remote-add":
		name, _ := data["name"].(string)
		rawURL, _ := data["url"].(string)
		if !remoteNameRe.MatchString(name) || rawURL == "" {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid remote name or URL."}
		}
		out, err := runGitCmd(root, "remote", "add", name, rawURL)
		return map[string]any{"output": out}, err
	case "remote-remove":
		name, _ := data["name"].(string)
		out, err := runGitCmd(root, "remote", "remove", name)
		return map[string]any{"output": out}, err
	}
	return nil, &WorkbenchError{Status: 400, Message: "Unknown git operation."}
}

func (w *Workbench) place(data map[string]any) (*control.Controller, string, string, error) {
	if sid, _ := data["session"].(string); sid != "" {
		c, cwd, err := w.context(data)
		if err != nil {
			return nil, "", "", err
		}
		return c, cwd, session.ProjectPath(session.Info(c.Dir)), nil
	}
	folder, _ := data["folder"].(string)
	if folder == "" {
		folder = w.Hub.CWD()
	}
	return nil, folder, folder, nil
}

func (w *Workbench) listWorkspaces() map[string]any {
	var items []map[string]any
	root := session.WorkspacesDir()
	entries, err := os.ReadDir(root)
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(root, e.Name())
			items = append(items, map[string]any{
				"id":     e.Name(),
				"path":   p,
				"owners": []any{},
			})
		}
	}
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"items": items, "free": uint64(1024 * 1024 * 1024)}
}

func (w *Workbench) usageTasks() map[string]any {
	var rows []map[string]any
	for _, s := range w.Hub.ListedSessions() {
		row := w.Hub.Row(s)
		meta, _ := s["meta"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
		}
		p, _ := s["path"].(string)
		var cfg map[string]any
		if raw, err := os.ReadFile(filepath.Join(p, "config.yaml")); err == nil {
			cfg, _ = fhruntime.UnmarshalYAMLMap(raw)
		} else if raw, err := os.ReadFile(filepath.Join(p, "config.json")); err == nil {
			_ = json.Unmarshal(raw, &cfg)
		}
		row["cost"] = meta["cost_usd"]
		row["cost_known"] = meta["cost_known"]
		row["model"] = cfg["model"]
		row["service"] = control.ServiceText(cfg, fmt.Sprint(meta["auth"]))
		row["input"] = meta["input_tokens"]
		row["output"] = meta["output_tokens"]
		row["status"] = meta["status"]
		rows = append(rows, row)
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	return map[string]any{
		"items": rows,
		"note":  "Local session estimates, not a provider bill or remaining subscription quota.",
	}
}

func allTrashRecords() []map[string]any {
	entries, err := os.ReadDir(session.TrashDir())
	if err != nil {
		return []map[string]any{}
	}
	var out []map[string]any
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(session.TrashDir(), e.Name())
		if info := session.Info(p); info != nil {
			out = append(out, map[string]any{
				"id":      e.Name(),
				"title":   info["title"],
				"cwd":     info["cwd"],
				"updated": info["updated"],
			})
		}
	}
	if out == nil {
		return []map[string]any{}
	}
	return out
}

func readProjectScripts(project string) []map[string]any {
	s := session.LoadSettings()
	all, _ := s["project_scripts"].(map[string]any)
	rawList, _ := all[project].([]any)
	var out []map[string]any
	for _, item := range rawList {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	if out == nil {
		return []map[string]any{}
	}
	return out
}

func saveProjectScripts(project string, items any) ([]map[string]any, error) {
	arr, ok := items.([]any)
	if !ok || len(arr) > 30 {
		return nil, &WorkbenchError{Status: 400, Message: "Save up to 30 scripts."}
	}
	var clean []map[string]any
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, &WorkbenchError{Status: 400, Message: "Invalid script."}
		}
		name := strings.TrimSpace(fmt.Sprint(m["name"]))
		cmd := strings.TrimSpace(fmt.Sprint(m["command"]))
		if name == "" || cmd == "" || len(name) > 60 || len(cmd) > 4000 || strings.Contains(cmd, "\n") {
			return nil, &WorkbenchError{Status: 400, Message: "Each script needs a name and single-line command."}
		}
		clean = append(clean, map[string]any{"name": name, "command": cmd, "setup": m["setup"] == true})
	}
	err := session.WithSettingsLock(func() error {
		s, err := session.ReadSettings()
		if err != nil {
			return err
		}
		all, _ := s["project_scripts"].(map[string]any)
		if all == nil {
			all = map[string]any{}
		}
		if len(clean) > 0 {
			all[project] = clean
		} else {
			delete(all, project)
		}
		s["project_scripts"] = all
		return session.WriteSettings(s)
	})
	return clean, err
}

func gitRootWB(cwd string) (string, error) {
	out, err := runGitCmd(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitStatus(cwd string) (map[string]any, error) {
	root, err := gitRootWB(cwd)
	if err != nil {
		return nil, err
	}
	stOut, _ := runGitCmd(root, "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	var files []map[string]any
	parts := strings.Split(stOut, "\x00")
	for i := 0; i < len(parts); i++ {
		row := parts[i]
		if len(row) < 4 {
			continue
		}
		var from any
		if row[0] == 'R' || row[0] == 'C' || row[1] == 'R' || row[1] == 'C' {
			if i+1 < len(parts) {
				from = parts[i+1]
				i++
			}
		}
		files = append(files, map[string]any{
			"index":    string(row[0]),
			"worktree": string(row[1]),
			"path":     row[3:],
			"from":     from,
		})
	}
	if files == nil {
		files = []map[string]any{}
	}
	branchOut, _ := runGitCmd(root, "branch", "--show-current")
	branchesOut, _ := runGitCmd(root, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	remotesOut, _ := runGitCmd(root, "remote")
	stashOut, _ := runGitCmd(root, "stash", "list")
	logOut := ""
	if strings.TrimSpace(branchesOut) != "" {
		logOut, _ = runGitCmd(root, "log", "-30", "--format=%h\t%an\t%ar\t%s")
	}
	return map[string]any{
		"root":     root,
		"branch":   strings.TrimSpace(branchOut),
		"branches": splitNonEmpty(branchesOut),
		"files":    files,
		"log":      logOut,
		"remotes":  splitNonEmpty(remotesOut),
		"stashes":  splitNonEmpty(stashOut),
	}, nil
}

func validateGitBranchRef(root, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "-") {
		return &WorkbenchError{Status: 400, Message: "Invalid branch name."}
	}
	if _, err := runGitCmd(root, "check-ref-format", "--branch", ref); err != nil {
		return &WorkbenchError{Status: 400, Message: "Invalid branch name."}
	}
	return nil
}

func runGitCmd(cwd string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "credential.interactive=false"}, args...)...)
	cmd.Dir = cwd
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", &WorkbenchError{Status: 409, Message: msg}
	}
	return stdout.String(), nil
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			out = append(out, t)
		}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func queryToMap(q map[string]string) map[string]any {
	m := make(map[string]any, len(q))
	for k, v := range q {
		m[k] = v
	}
	return m
}

func jsonFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func fhStoreSetKey(name, val string) (bool, error) {
	// Imported dynamically without cycle via auth package? Let's keep clean import in server or auth!
	return setAPIKeyHelper(name, val)
}

var _ = url.Parse
var _ = runtime.GOOS
