package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"strconv"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nowt/internal/assets"
	"nowt/internal/auth"
	"nowt/internal/models"
	"nowt/internal/platform"
)

var ErrCancelled = errors.New("cancelled")
var ErrSessionBusy = errors.New("session is busy in another process")

const (
	localRefusedMaxTries = 3
	keepaliveGrace       = 4
)

// PendingMessage represents a user message queued for mid-turn delivery.
type PendingMessage struct {
	Text   string
	Images []map[string]any
}

// Agent runs the Nowt core loop inside a session directory.
type Agent struct {
	Root      string
	LogDir    string
	OutDir    string
	StateDir  string
	Cfg       map[string]any
	Meta      map[string]any
	Prompt    string
	Tools     []map[string]any
	Items     []json.RawMessage
	Provider  Provider
	Shell     platform.ShellSpec
	Trace     *Trace
	Store     *auth.Store
	Registry  *auth.Registry
	User      string
	UserAgent string

	StateLoaded     bool
	TranscriptSHA   string
	SavedLen        int
	EditedPending   bool
	RequestEnds     []int
	LastTransport   string
	WSOff           bool
	NoStreamOptions bool
	ContextEst      *int
	Steerable       bool
	LogToStderr     bool

	// UserInput is the host-side question store behind request_user_input. Nil keeps the tool off the wire (e.g. headless).
	UserInput *Questions

	// SummaryFailed is set when CompactContext could not produce a summary for the last turn. It
	// drives the same-turn context_full retry (meta.retry_compaction), mirroring FreeHand.
	SummaryFailed bool
	// SummaryKey fingerprints the last summary request (FreeHand's _summary_key); saved as
	// meta.rejected_compaction when the service rejects the compacted transcript.
	SummaryKey string

	Notes []string

	// Optional external hooks / gates / listeners
	Observer       func(kind string, data map[string]any)
	StreamListener func(event string, data map[string]any)
	ToolsGate      func(ctx context.Context) error
	PreBashHook    func(cmd string) string
	PostBashHook   func(cmd string, exitCode int, durS float64)
	CatalogLookup  func(model string) *PriceTier

	mu              sync.Mutex
	stateMu         sync.RWMutex
	cancelFlag      bool
	cancelFn        context.CancelFunc
	procGroup       *platform.ProcessGroup
	steerFn         func(text string)
	responseStarted bool
	inbox           []PendingMessage
	sessionLock     *platform.FileLock
}

func NewAgent(root string) *Agent {
	uName := "the current user"
	if u, err := user.Current(); err == nil && u.Username != "" {
		uName = u.Username
	}
	shellSpec, _ := platform.ResolveShell("auto")
	return &Agent{
		Root:        root,
		LogDir:      filepath.Join(root, "log"),
		OutDir:      filepath.Join(root, "log", "outputs"),
		StateDir:    filepath.Join(root, ".state"),
		Cfg:         DefaultConfig(),
		Meta:        defaultMeta(),
		Shell:       shellSpec,
		Trace:       NewTrace(TraceDir(root)),
		Store:       auth.NewStore(""),
		Registry:    auth.DefaultRegistry(),
		User:        uName,
		UserAgent:   "nowt/" + Version,
		LogToStderr: true,
	}
}

func defaultMeta() map[string]any {
	return map[string]any{
		"turn":                    0,
		"t0":                      float64(time.Now().UnixMilli()) / 1000.0,
		"elapsed_s":               0.0,
		"status":                  "idle",
		"finish_summary":          nil,
		"model_calls":             0,
		"input_tokens":            0,
		"cached_tokens":           0,
		"cache_write_tokens":      0,
		"output_tokens":           0,
		"reasoning_tokens":        0,
		"cost_usd":                0.0,
		"last_context_tokens":     0,
		"model_latency_s":         0.0,
		"throttle_waits":          0,
		"throttle_wait_s":         0.0,
		"tool_calls":              0,
		"bash_calls":              0,
		"patches":                 0,
		"images":                  0,
		"restarts":                0,
		"crashes":                 0,
		"transcript_edits":        0,
		"config_reloads":          0,
		"prompt_reloads":          0,
		"src_hash":                "",
		"transcript_sha":          "",
		"transcript_edit_pending": false,
		"version":                 Version,
		"cost_known":              true,
		"session_id":              newSessionUUIDHex(),
		"auth":                    "",
	}
}

func newSessionUUIDHex() string {
	var b [16]byte
	_, _ = io.ReadFull(randReader{}, b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

type randReader struct{}

func (randReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(rand.Intn(256))
	}
	return len(p), nil
}

func (a *Agent) ConfigPath() string {
	yp := filepath.Join(a.Root, "config.yaml")
	if _, err := os.Stat(yp); err == nil {
		return yp
	}
	jp := filepath.Join(a.Root, "config.json")
	if _, err := os.Stat(jp); err == nil {
		return jp
	}
	return yp
}
func (a *Agent) PromptPath() string         { return filepath.Join(a.Root, "prompt.md") }
func (a *Agent) TaskPath() string           { return filepath.Join(a.Root, "task.md") }
func (a *Agent) TranscriptPath() string     { return filepath.Join(a.Root, "transcript.json") }
func (a *Agent) LastGoodPath() string       { return filepath.Join(a.StateDir, "transcript.last_good.json") }
func (a *Agent) MetaPath() string           { return filepath.Join(a.StateDir, "meta.json") }
func (a *Agent) JournalPath() string        { return filepath.Join(a.LogDir, "journal.jsonl") }
func (a *Agent) HarnessLogPath() string     { return filepath.Join(a.LogDir, "harness.log") }
func (a *Agent) SessionLockPath() string    { return filepath.Join(a.StateDir, "session.lock") }

func (a *Agent) metaInt(key string) int {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return int(jsonFloat(a.Meta[key]))
}

func (a *Agent) metaFloat(key string) float64 {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return jsonFloat(a.Meta[key])
}

// MetaValue returns a single metadata field safely across concurrent readers/writers.
func (a *Agent) MetaValue(key string) any {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.Meta[key]
}

// SetMeta sets a single metadata field safely across concurrent readers/writers.
func (a *Agent) SetMeta(key string, val any) {
	a.stateMu.Lock()
	if a.Meta == nil {
		a.Meta = defaultMeta()
	}
	a.Meta[key] = val
	a.stateMu.Unlock()
}

func (a *Agent) addMetaInt(key string, delta int) {
	a.stateMu.Lock()
	if a.Meta == nil {
		a.Meta = defaultMeta()
	}
	a.Meta[key] = int(jsonFloat(a.Meta[key])) + delta
	a.stateMu.Unlock()
}

func (a *Agent) addMetaFloat(key string, delta float64, decimals int) {
	a.stateMu.Lock()
	if a.Meta == nil {
		a.Meta = defaultMeta()
	}
	a.Meta[key] = roundTo(jsonFloat(a.Meta[key])+delta, decimals)
	a.stateMu.Unlock()
}

// MetaSnapshot returns a cloned copy of Agent.Meta safe for concurrent UI/HTTP reads.
func (a *Agent) MetaSnapshot() map[string]any {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return CloneMap(a.Meta)
}

// CfgSnapshot returns a cloned copy of Agent.Cfg safe for concurrent UI/HTTP reads.
func (a *Agent) CfgSnapshot() map[string]any {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return CloneMap(a.Cfg)
}

// SetCfg updates a single configuration field safely across concurrent readers/writers.
func (a *Agent) SetCfg(key string, val any) {
	a.stateMu.Lock()
	if a.Cfg == nil {
		a.Cfg = DefaultConfig()
	}
	a.Cfg[key] = val
	a.stateMu.Unlock()
}

// SaveConfig persists the current agent configuration to its session config file.
func (a *Agent) SaveConfig() error {
	p := a.ConfigPath()
	cfg := a.CfgSnapshot()
	if strings.HasSuffix(p, ".json") {
		b, err := json.MarshalIndent(cfg, "", " ")
		if err != nil {
			return err
		}
		return platform.AtomicWriteFile(p, append(b, '\n'), 0o600)
	}
	b, err := MarshalYAML2(cfg)
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(p, b, 0o600)
}

func (a *Agent) Observe(kind string, data map[string]any) {
	if a.Observer != nil {
		a.Observer(kind, data)
	}
}

func (a *Agent) EmitStream(event string, data map[string]any) {
	if a.StreamListener != nil {
		a.StreamListener(event, data)
	}
	a.Observe("stream", map[string]any{"event": event, "data": data})
}

func (a *Agent) Log(msg string) {
	_ = platform.EnsurePrivateDir(a.LogDir)
	line := fmt.Sprintf("%s %s\n", time.Now().Format("15:04:05"), msg)
	if f, err := os.OpenFile(a.HarnessLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
	a.Observe("log", map[string]any{"message": msg})
	if a.LogToStderr {
		_, _ = fmt.Fprintln(os.Stderr, msg)
	}
}

func (a *Agent) Journal(kind string, fields map[string]any) {
	_ = platform.EnsurePrivateDir(a.LogDir)
	rec := map[string]any{
		"ts":   float64(time.Now().UnixMilli()) / 1000.0,
		"turn": a.metaInt("turn"),
		"kind": kind,
	}
	for k, v := range fields {
		rec[k] = v
	}
	if b, err := json.Marshal(rec); err == nil {
		if f, err := os.OpenFile(a.JournalPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
}

// Start initializes state, config, provider, shell, and prompt. Returns true if resuming an existing session.
func (a *Agent) Start() (bool, error) {
	resumed := a.loadState()
	a.StateLoaded = true
	a.loadConfig()

	shellMode := CfgString(a.Cfg, "shell", "auto")
	if sp, err := platform.ResolveShell(shellMode); err == nil {
		a.Shell = sp
	} else {
		// Fall back cleanly if configured shell missing, unless explicitly set
		if sp2, err2 := platform.ResolveShell("auto"); err2 == nil {
			a.Shell = sp2
		}
	}

	if a.Provider != nil {
		_ = a.Provider.Close()
	}
	provName := CfgString(a.Cfg, "provider", ProviderResponses)
	prov, err := GetProvider(provName)
	if err != nil {
		return resumed, err
	}
	a.Provider = prov
	a.LoadPrompt()
	a.SetMeta("version", Version)

	if resumed {
		a.RepairToolPairs()
	}
	return resumed, nil
}

func (a *Agent) loadState() bool {
	resumed := false
	if raw, err := os.ReadFile(a.MetaPath()); err == nil {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m != nil {
			a.stateMu.Lock()
			for k, v := range m {
				a.Meta[k] = v
			}
			a.stateMu.Unlock()
			resumed = true
		}
	}
	a.EditedPending, _ = a.MetaValue("transcript_edit_pending").(bool)
	if raw, err := os.ReadFile(a.TranscriptPath()); err == nil {
		if items, pErr := ParseTranscriptItems(raw); pErr == nil {
			a.Items = items
			a.SavedLen = len(items)
			a.TranscriptSHA = sha256Hex(raw)
			resumed = true
		} else if lg, lgErr := os.ReadFile(a.LastGoodPath()); lgErr == nil {
			if items2, pErr2 := ParseTranscriptItems(lg); pErr2 == nil {
				a.Items = items2
				a.SavedLen = len(items2)
				a.TranscriptSHA = ""
				resumed = true
			}
		}
	}
	return resumed
}

func (a *Agent) loadConfig() {
	raw, err := os.ReadFile(a.ConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			cfg := DefaultConfig()
			a.stateMu.Lock()
			a.Cfg = cfg
			a.stateMu.Unlock()
			b, _ := MarshalYAML2(cfg)
			_ = platform.AtomicWriteFile(filepath.Join(a.Root, "config.yaml"), b, 0o600)
		}
		return
	}
	loaded, err := UnmarshalYAMLMap(raw)
	if err != nil {
		a.Notes = append(a.Notes, fmt.Sprintf("[harness] config is invalid (%v); using previous settings.", err))
		return
	}
	cfg := DefaultConfig()
	for k, v := range loaded {
		cfg[k] = v
	}
	if _, _, compErr := ValidateCompaction(cfg["compaction"]); compErr != nil {
		a.Notes = append(a.Notes, fmt.Sprintf("[harness] invalid compaction config (%v); using default compaction settings.", compErr))
		cfg["compaction"] = DefaultConfig()["compaction"]
	}
	if pu, ok := cfg["progress_updates"]; ok {
		if _, isBool := pu.(bool); !isBool {
			cfg["progress_updates"] = false
		}
	}
	if ake, _ := cfg["api_key_env"].(string); ake == "" {
		cfg["api_key_env"] = nil
	}
	a.stateMu.Lock()
	a.Cfg = cfg
	a.stateMu.Unlock()
}

// LoadPrompt loads prompt.md (falling back to embedded prompt.md), expanding {transcript_path}, {image_part}, and shell tool name.
func (a *Agent) LoadPrompt() {
	raw, err := os.ReadFile(a.PromptPath())
	text := string(raw)
	if err != nil || strings.TrimSpace(text) == "" {
		text = assets.PromptMD
	}
	text = strings.ReplaceAll(text, "{transcript_path}", a.TranscriptPath())
	if a.Provider != nil {
		text = strings.ReplaceAll(text, "{image_part}", a.Provider.ImagePart())
	} else {
		text = strings.ReplaceAll(text, "{image_part}", "an input_image part")
	}
	toolLine := a.Shell.PromptLine()
	if a.userInputEnabled(toolLine) {
		toolLine = strings.Replace(toolLine, "Tool: ", "Tools: ", 1)
		toolLine = strings.TrimSuffix(toolLine, ".") + ", request_user_input."
	}
	text = strings.ReplaceAll(text, "Tool: bash.", toolLine)
	if CfgBool(a.Cfg, "progress_updates", false) {
		text = strings.TrimRight(text, "\n") + "\n" + ProgressPrompt
	}
	a.Prompt = text

	workdir := CfgString(a.Cfg, "workdir", ".")
	a.Tools = []map[string]any{
		{
			"type":        "function",
			"name":        a.Shell.ToolName,
			"description": a.Shell.ToolDescription(a.User, workdir),
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string"},
					"timeout_s":   map[string]any{"type": "integer", "description": "seconds before the command is killed"},
					"description": map[string]any{"type": "string", "description": "Required: a clear, concise description of what this command does in active voice"},
				},
				"required":             []string{"command", "description"},
				"additionalProperties": false,
			},
		},
	}
	if a.userInputEnabled("") {
		a.Tools = append(a.Tools, QuestionSpec)
	}
}

// userInputEnabled mirrors FreeHand's _user_input_enabled: the interactive host
// installed a question store and the config has not turned the tool off.
func (a *Agent) userInputEnabled(_ string) bool {
	if a.UserInput == nil {
		return false
	}
	if v, ok := a.Cfg["request_user_input"]; ok {
		if b, isBool := v.(bool); isBool && !b {
			return false
		}
	}
	return true
}

func (a *Agent) SaveMeta() {
	_ = platform.EnsurePrivateDir(a.StateDir)
	a.stateMu.Lock()
	if a.Meta == nil {
		a.Meta = defaultMeta()
	}
	a.Meta["elapsed_s"] = roundTo(float64(time.Now().UnixMilli())/1000.0-jsonFloat(a.Meta["t0"]), 1)
	b, _ := json.MarshalIndent(a.Meta, "", " ")
	a.stateMu.Unlock()
	_ = platform.AtomicWriteFile(a.MetaPath(), append(b, '\n'), 0o600)
}

func (a *Agent) SaveTranscript(good bool) {
	workdir := CfgString(a.Cfg, "workdir", ".")
	maxImg := CfgInt(a.Cfg, "image_max_bytes", 4_000_000)
	captured, changed := CaptureImages(a.Items, a.Root, workdir, maxImg)
	if changed {
		a.Items = captured
	}
	a.SetMeta("transcript_edit_pending", a.EditedPending)
	raw, err := MarshalTranscript(a.Items)
	if err != nil {
		return
	}
	_ = platform.AtomicWriteFile(a.TranscriptPath(), raw, 0o600)
	a.TranscriptSHA = sha256Hex(raw)
	a.SavedLen = len(a.Items)
	a.SetMeta("transcript_sha", a.TranscriptSHA)
	if good && !a.EditedPending {
		_ = platform.AtomicWriteFile(a.LastGoodPath(), raw, 0o600)
	}
}

func (a *Agent) Sync() {
	raw, err := os.ReadFile(a.MetaPath())
	if err != nil {
		return
	}
	var diskMeta map[string]any
	if json.Unmarshal(raw, &diskMeta) != nil {
		return
	}
	diskMetaSHA, _ := diskMeta["transcript_sha"].(string)
	if diskMetaSHA == "" || diskMetaSHA == a.TranscriptSHA {
		return
	}
	if trRaw, err := os.ReadFile(a.TranscriptPath()); err == nil && sha256Hex(trRaw) == diskMetaSHA {
		a.loadState()
		a.ContextEst = nil
	}
}

func (a *Agent) LoadTranscriptIfEdited(when string) {
	raw, err := os.ReadFile(a.TranscriptPath())
	if err != nil {
		return
	}
	curSHA := sha256Hex(raw)
	if curSHA == a.TranscriptSHA {
		return
	}
	items, parseErr := ParseTranscriptItems(raw)
	if parseErr != nil {
		a.Notes = append(a.Notes, fmt.Sprintf("[harness] transcript.json edit could not be parsed (%v); keeping in-memory transcript.", parseErr))
		a.TranscriptSHA = curSHA
		return
	}

	var tail []json.RawMessage
	if a.SavedLen <= len(a.Items) {
		tail = a.Items[a.SavedLen:]
	}
	oldItems := a.Items
	merged := make([]json.RawMessage, 0, len(items)+len(tail))
	merged = append(merged, items...)
	merged = append(merged, tail...)

	a.Trace.RecordEdit(a.metaInt("turn"), when, oldItems, merged)
	a.Items = merged
	a.EditedPending = true
	a.addMetaInt("transcript_edits", 1)
	a.TranscriptSHA = curSHA

	beforeTok := EstimateItemsTokens(oldItems)
	afterTok := EstimateItemsTokens(merged)
	viewed := DetectViewedImages(oldItems, merged, a.Root)
	ev := map[string]any{
		"when":             when,
		"before":           len(oldItems),
		"after":            len(merged),
		"items_before":     len(oldItems),
		"items_after":      len(merged),
		"tokens_before":    beforeTok,
		"tokens_after_est": afterTok,
		"images_before":    CountImages(oldItems),
		"images_after":     CountImages(merged),
		"viewed":           viewed,
	}
	a.Journal("transcript_edit", ev)
	a.Observe("transcript_edit", ev)
}

func (a *Agent) flushNotes() {
	if len(a.Notes) == 0 {
		return
	}
	joined := strings.Join(a.Notes, "\n")
	a.Notes = nil
	a.Items = append(a.Items, a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": joined}}))
}

func (a *Agent) AppendNote(note string) {
	if note != "" {
		a.Items = append(a.Items, a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": note}}))
	}
}

func (a *Agent) RepairToolPairs() bool {
	open := a.Provider.OpenCalls(a.Items)
	if len(open) == 0 {
		return false
	}
	for _, cid := range open {
		a.Items = append(a.Items, a.Provider.ToolResultMessage(cid, NoResultNote))
		a.Journal("tool_result_repair", map[string]any{"call_id": cid})
	}
	a.SaveTranscript(true)
	return true
}

func (a *Agent) acquireSessionLock() error {
	l, err := platform.LockFile(a.SessionLockPath(), false, true)
	if err != nil {
		if errors.Is(err, platform.ErrWouldBlock) {
			return ErrSessionBusy
		}
		return err
	}
	a.sessionLock = l
	return nil
}

func (a *Agent) releaseSessionLock() {
	if a.sessionLock != nil {
		_ = a.sessionLock.Unlock()
		a.sessionLock = nil
	}
}

// Run runs the headless loop from task.md and returns process exit code (0 or 1).
func (a *Agent) Run(ctx context.Context) (int, error) {
	if err := a.acquireSessionLock(); err != nil {
		return 2, err
	}
	defer a.releaseSessionLock()

	resumed, err := a.Start()
	if err != nil {
		return 1, err
	}
	if !resumed {
		taskText := "No task given."
		if raw, err := os.ReadFile(a.TaskPath()); err == nil && strings.TrimSpace(string(raw)) != "" {
			taskText = string(raw)
		}
		a.Items = append(a.Items, a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": taskText}}))
		a.Journal("user", map[string]any{"text": taskText})
		a.SaveTranscript(true)
	}
	status, summary := a.RunTurn(ctx, false, false)
	a.finish(status, summary)
	if status == "error" || status == "stopped_usage_limit" {
		return 1, nil
	}
	return 0, nil
}

func (a *Agent) finish(status, summary string) {
	a.stateMu.Lock()
	a.Meta["status"] = status
	a.Meta["finish_summary"] = summary
	a.stateMu.Unlock()
	a.SaveMeta()
	_ = platform.EnsurePrivateDir(a.LogDir)
	_ = platform.AtomicWriteFile(filepath.Join(a.LogDir, "result.md"), []byte(fmt.Sprintf("# %s\n\n%s\n", status, summary)), 0o600)
	a.Journal("finish", map[string]any{"status": status, "summary": summary})
}

// Submit sends a user message in an interactive session and runs one turn.
func (a *Agent) Submit(ctx context.Context, text string, images []map[string]any, clearCancel bool, onCancel func()) (string, string, error) {
	return a.submit(ctx, "", text, images, clearCancel, onCancel)
}

// SubmitWithPrefix behaves like Submit but prepends prefix to the text the model
// sees (the first-message <context> block) while the journal still records the raw
// prompt, so replaying the session does not redraw the block as a user message.
func (a *Agent) SubmitWithPrefix(ctx context.Context, prefix, text string, images []map[string]any, clearCancel bool, onCancel func()) (string, string, error) {
	return a.submit(ctx, prefix, text, images, clearCancel, onCancel)
}

func (a *Agent) submit(ctx context.Context, prefix, text string, images []map[string]any, clearCancel bool, onCancel func()) (string, string, error) {
	if err := a.acquireSessionLock(); err != nil {
		return "error", err.Error(), err
	}
	defer a.releaseSessionLock()

	a.Sync()
	if clearCancel {
		a.ResetCancel()
	}
	if a.IsCancelled() || ctx.Err() != nil {
		if onCancel != nil {
			onCancel()
		} else {
			a.Interrupted()
		}
		return "interrupted", "", ErrCancelled
	}
	a.LoadTranscriptIfEdited("between turns")
	a.flushNotes()

	modelText := text
	if prefix != "" {
		modelText = prefix + text
	}
	parts := []map[string]any{{"type": "input_text", "text": modelText}}
	parts = append(parts, images...)
	a.Items = append(a.Items, a.Provider.UserMessage(parts))
	a.Journal("user", map[string]any{"text": text, "images": len(images)})
	a.SetMeta("status", "running")
	a.SaveTranscript(true)

	retrySummary, _ := a.MetaValue("retry_compaction").(bool)
	a.stateMu.Lock()
	delete(a.Meta, "retry_compaction")
	a.stateMu.Unlock()
	status, summary := a.RunTurn(ctx, true, retrySummary)
	if status == "interrupted" {
		if onCancel != nil {
			onCancel()
		} else {
			a.Interrupted()
		}
		return status, summary, ErrCancelled
	}
	a.stateMu.Lock()
	if status == "replied" || status == "done" {
		a.Meta["status"] = "idle"
		a.Meta["finish_summary"] = nil
	} else {
		a.Meta["status"] = status
		a.Meta["finish_summary"] = summary
	}
	if status == "context_full" && a.SummaryFailed {
		a.Meta["retry_compaction"] = true
	}
	a.stateMu.Unlock()
	if a.UserInput != nil {
		// FreeHand's questions.finish_turn: unanswered requests expire when the turn ends.
		a.UserInput.FinishTurn()
	}
	if status == "context_full" {
		a.Journal("turn_end", map[string]any{"status": status, "summary": summary, "retry_compaction": a.SummaryFailed})
	} else if status == "error" {
		a.Journal("turn_end", map[string]any{"status": status, "summary": summary})
	}
	a.SaveMeta()
	return status, summary, nil
}

// AddUserContext appends a user context note (e.g. !command output) between turns.
func (a *Agent) AddUserContext(text string) error {
	if err := a.acquireSessionLock(); err != nil {
		return err
	}
	defer a.releaseSessionLock()
	a.Sync()
	a.LoadTranscriptIfEdited("between turns")
	a.Items = append(a.Items, a.Provider.UserMessage([]map[string]any{{"type": "input_text", "text": text}}))
	a.Journal("user", map[string]any{"text": text, "context_only": true})
	a.SaveTranscript(true)
	return nil
}

// SwitchAPI converts the transcript and swaps to a different provider/model between turns.
func (a *Agent) SwitchAPI(model, providerName string, settings map[string]any) error {
	a.LoadTranscriptIfEdited("between turns")
	workdir := CfgString(a.Cfg, "workdir", ".")
	maxImg := CfgInt(a.Cfg, "image_max_bytes", 4_000_000)
	captured, _ := CaptureImages(a.Items, a.Root, workdir, maxImg)
	a.Items = captured

	oldProv := a.Provider.Name()
	nextProv, err := GetProvider(providerName)
	if err != nil {
		return err
	}
	a.Items = ConvertTranscript(a.Items, oldProv, nextProv.Name())
	_ = a.Provider.Close()
	a.Provider = nextProv
	a.stateMu.Lock()
	a.Cfg["provider"] = providerName
	a.Cfg["model"] = model
	for k, v := range settings {
		a.Cfg[k] = v
	}
	a.stateMu.Unlock()
	a.LoadPrompt()
	a.RequestEnds = nil
	a.EditedPending = false
	a.Notes = append(a.Notes, fmt.Sprintf("[harness] switched model to %s (%s).", model, providerName))
	a.Journal("api_switch", map[string]any{"from": oldProv, "to": providerName, "model": model})
	a.SaveTranscript(true)
	a.SaveMeta()
	return nil
}

// contextFullSummary is FreeHand's _context_full message wording.
func (a *Agent) contextFullSummary() string {
	window := ""
	if cw := CfgInt(a.Cfg, "context_window", 0); cw > 0 {
		window = fmt.Sprintf(" of %s", commaInt(cw))
	}
	tokens := int(jsonFloat(a.MetaValue("last_context_tokens")))
	return fmt.Sprintf("the context no longer fits the model's window%s tokens (last request: %s tokens before this turn)",
		window, commaInt(tokens))
}

// commaInt formats an int with thousands separators (1,048,576).
func commaInt(n int) string {
	s := fmt.Sprintf("%d", n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
type compactionRollback struct {
	items         []json.RawMessage
	editedPending bool
}

// RunTurn runs the model/tool loop until a reply or stop condition. retrySummary forces a
// compaction before the next call (used when a previous turn ended context_full after a
// failed summary), mirroring FreeHand's run_turn(retry_summary=True).
func (a *Agent) RunTurn(ctx context.Context, interactive bool, retrySummary bool) (string, string) {
	startTurn := a.metaInt("turn")
	emptyReplies := 0
	var rollback *compactionRollback
	a.SummaryFailed = false
	var reminder *Reminder
	if CfgBool(a.Cfg, "progress_updates", false) {
		reminder = NewReminder()
	}

	maxTurns := CfgInt(a.Cfg, "max_turns", 1_000_000_000)
	if maxTurns <= 0 {
		maxTurns = 1_000_000_000
	}
	planNoted := false

	for {
		if a.metaInt("turn")-startTurn >= maxTurns {
			return "stopped_max_turns", fmt.Sprintf("Stopped after reaching max_turns=%d.", maxTurns)
		}
		if maxCost := CfgFloat(a.Cfg, "max_cost_usd", 0); maxCost > 0 && a.metaFloat("cost_usd") >= maxCost {
			return "stopped_max_cost", fmt.Sprintf("Stopped after reaching max_cost_usd=$%.2f.", maxCost)
		}
		if a.IsCancelled() || ctx.Err() != nil {
			return "interrupted", ""
		}

		a.LoadTranscriptIfEdited("before the call")
		workdir := CfgString(a.Cfg, "workdir", ".")
		maxImg := CfgInt(a.Cfg, "image_max_bytes", 4_000_000)
		if captured, ch := CaptureImages(a.Items, a.Root, workdir, maxImg); ch {
			a.Items = captured
			a.SaveTranscript(false)
		}
		if !planNoted && a.PlanMode() {
			a.AppendNote(a.PlanModeNote())
			planNoted = true
		}
		a.flushNotes()

		for _, pm := range a.TakePending(0) {
			parts := []map[string]any{{"type": "input_text", "text": pm.Text}}
			parts = append(parts, pm.Images...)
			a.Items = append(a.Items, a.Provider.UserMessage(parts))
			a.Journal("user", map[string]any{"text": pm.Text, "queued": true, "images": len(pm.Images)})
			a.Observe("delivered", map[string]any{"text": pm.Text, "images": pm.Images, "steered": true})
		}

		a.addMetaInt("turn", 1)
		if rollback == nil {
			before := &compactionRollback{items: append([]json.RawMessage(nil), a.Items...), editedPending: a.EditedPending}
			if retrySummary {
				// A manual retry must not resend a known oversized request if the summary fails again.
				retrySummary = false
				if !a.CompactContext(ctx, true) {
					return "context_full", a.contextFullSummary()
				}
				rollback = before
			} else if a.CompactContext(ctx, false) {
				rollback = before
			}
			if maxCost := CfgFloat(a.Cfg, "max_cost_usd", 0); maxCost > 0 && a.metaFloat("cost_usd") >= maxCost {
				return "stopped_max_cost", fmt.Sprintf("Stopped after reaching max_cost_usd=$%.2f.", maxCost)
			}
		}
		if reminder != nil {
			if note := reminder.Note(); note != "" {
				a.AppendNote(note)
				a.Journal("progress_reminder", map[string]any{"count": reminder.Sent})
				a.SaveTranscript(false)
			}
		}

		a.Observe("model_call", map[string]any{"turn": a.metaInt("turn")})

		var checkpoint map[string]any
		if _, enabled, _, _ := EffectiveThreshold(a.Cfg, CfgString(a.Cfg, "model", ""), a.Provider.Name(), CfgInt(a.Cfg, "context_window", 0)); enabled {
			checkpoint = map[string]any{
				"fingerprint": a.requestFingerprint(),
				"items":       len(a.Items),
				"prefix_sha":  itemsPrefixSHA(a.Items),
			}
		}

		resp, err := a.callModel(ctx)
		if err != nil {
			if errors.Is(err, ErrCancelled) || a.IsCancelled() || ctx.Err() != nil {
				return "interrupted", ""
			}
			if auth.IsNeedLogin(err) {
				return "error", err.Error()
			}
			if me, ok := err.(*ModelError); ok {
				// Exact upstream ModelError handling order:
				// 1. Effort validation error
				if me.IsEffortError() {
					return "error", me.Error()
				}
				// 2. Overflow compaction
				if IsCompactionOverflow(me) {
					if rollback == nil && a.CompactContext(ctx, true) {
						rollback = &compactionRollback{items: append([]json.RawMessage(nil), a.Items...), editedPending: a.EditedPending}
						continue
					}
					return "context_full", a.contextFullSummary()
				}
				if me.Status == 413 {
					return "error", me.Error()
				}
				// 3. Transcript edit rejection rollback
				if rollback == nil && a.EditedPending && me.RejectsTranscriptEdit() {
					if lg, lgErr := os.ReadFile(a.LastGoodPath()); lgErr == nil {
						if restored, pErr := ParseTranscriptItems(lg); pErr == nil {
							a.Items = restored
							a.AppendNote(fmt.Sprintf("[harness] your transcript.json edit was rejected by the API and reverted:\n%s", truncateStr(me.Body, 1500)))
							a.Journal("transcript_revert", map[string]any{"error": truncateStr(me.Body, 500)})
							a.EditedPending = false
							a.SaveTranscript(true)
							a.SaveMeta()
							continue
						}
					}
				}
				// 4. Unpaired tool calls
				if me.Status == 400 && unpairedRegex.MatchString(me.Body) && a.RepairToolPairs() {
					continue
				}
				// 5. Rejected image
				if me.IsImageError() {
					if stripped, ch := a.Provider.StripImages(a.Items); ch {
						a.Items = stripped
						if me.Status == 400 || me.Status == 422 {
							a.AppendNote("[harness] an image in the transcript was rejected by the API and removed.")
						}
						a.Journal("image_strip", map[string]any{})
						a.SaveTranscript(false)
						a.SaveMeta()
						continue
					}
				}
				// 6. Rejected reasoning
				if me.IsReasoningError() {
					if stripped, ch := a.Provider.StripReasoning(a.Items); ch {
						a.Items = stripped
						a.AppendNote("[harness] reasoning items rejected by the API were stripped.")
						a.Journal("reasoning_strip", map[string]any{})
						a.SaveTranscript(false)
						a.SaveMeta()
						continue
					}
				}
				// 7. The service rejected the compacted conversation: restore the original
				// and remember the summary key so the same paid summary is not requested again.
				if rollback != nil && me.RejectsTranscriptEdit() {
					if k := a.SummaryKey; k != "" {
						a.SetMeta("rejected_compaction", k)
					}
					a.Items = rollback.items
					a.EditedPending = rollback.editedPending
					a.Journal("transcript_revert", map[string]any{"reason": "compaction", "error": truncateStr(me.Body, 1500)})
					a.SaveTranscript(false)
					a.SaveMeta()
					return "error", "The service rejected the compacted conversation. Restored the original and stopped to avoid repeated summary charges. " + me.Error()
				}
				// 8. ChatGPT usage limit
				if me.Code == "subscription_sharing_usage_limit_exceeded" {
					return "stopped_usage_limit", fmt.Sprintf("ChatGPT usage limit reached. Check usage at %s", auth.UsageURL)
				}
				// 9. Fallback context-full check
				if me.IsContextFull() {
					return "context_full", a.contextFullSummary()
				}
				return "error", me.Error()
			}
			return "error", err.Error()
		}

		a.EditedPending = false
		delete(a.Meta, "rejected_compaction")
		for _, steeredText := range resp.Steered {
			a.Unqueue(steeredText)
			a.Journal("user", map[string]any{"text": steeredText, "queued": true, "steered": true})
			a.Observe("delivered", map[string]any{"text": steeredText, "steered": true})
		}

		a.Account(resp)
		if checkpoint != nil {
			checkpoint["tokens"] = a.metaInt("last_context_tokens")
			a.SetMeta("compaction_usage", checkpoint)
		}

		if resp.Refusal != nil {
			// FreeHand's handle_refusal wording: name the category when present.
			category := ""
			if d, ok := resp.Refusal.(map[string]any); ok {
				category, _ = d["category"].(string)
			}
			msg := "the model's safety classifier declined this turn"
			if category != "" {
				msg += " (" + category + ")"
			}
			msg += "; nothing from that response was kept or run"
			a.Journal("refusal", map[string]any{"details": resp.Refusal})
			a.Log("classifier refusal [" + category + "] on " + CfgString(a.Cfg, "model", "") + ": stopped")
			turn := a.metaInt("turn")
			a.Trace.RecordNote(&turn, "refusal", map[string]any{"details": resp.Refusal})
			a.SaveTranscript(true)
			a.SaveMeta()
			return "stopped_refusal", msg
		}

		keepReasoning := CfgBool(a.Cfg, "keep_reasoning_items", true)
		newItems, calls, reply := a.Provider.Digest(resp, keepReasoning)

		if len(calls) == 0 && strings.TrimSpace(reply) == "" && resp.Status != "incomplete" {
			emptyReplies++
			for _, it := range newItems {
				var m map[string]any
				if json.Unmarshal(it, &m) == nil && m["role"] == "user" {
					a.Items = append(a.Items, it)
				}
			}
			a.SaveTranscript(false)
			a.SaveMeta()
			if emptyReplies >= 3 {
				return "error", "The model returned empty replies 3 times."
			}
			a.Observe("retry", map[string]any{
				"reason":      "the model sent an empty reply",
				"status":      nil,
				"wait_s":      0.2,
				"attempt":     emptyReplies,
				"max_retries": 2,
				"layer":       "empty",
			})
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return "interrupted", ""
			}
			continue
		}

		emptyReplies = 0
		if reminder != nil {
			reminder.Observe(reply)
		}
		a.Items = append(a.Items, newItems...)
		if resp.Status == "incomplete" {
			a.Notes = append(a.Notes, fmt.Sprintf("[harness] your previous response was cut off (%s).", resp.IncompleteReason))
		}
		if reply != "" {
			a.Journal("assistant", map[string]any{"text": reply})
		}
		if resp.InputTransformations != nil {
			a.Journal("input_transformations", map[string]any{"data": resp.InputTransformations})
		}

		// Execute tool calls sequentially.
		for k, call := range calls {
			if a.IsCancelled() || ctx.Err() != nil {
				return "interrupted", ""
			}
			var args map[string]any
			invalidMsg := call.Invalid
			if invalidMsg == "" {
				if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
					invalidMsg = fmt.Sprintf("invalid JSON arguments: %v", err)
				} else if errMsg := invalidToolArgs(call.Name, args, a.Shell.ToolName); errMsg != "" {
					invalidMsg = errMsg
				}
			}
			a.addMetaInt("tool_calls", 1)
			a.Journal("tool_call", map[string]any{"tool": call.Name, "args": args})
			var outPathPtr any
			if (call.Name == "bash" || call.Name == a.Shell.ToolName) && invalidMsg == "" {
				outPathPtr = a.toolOutputPath(k + 1)
			}
			a.Observe("tool_start", map[string]any{"name": call.Name, "args": args, "output": outPathPtr})

			var result string
			if invalidMsg != "" {
				result = "tool error: " + invalidMsg
			} else if call.Name == "bash" || call.Name == a.Shell.ToolName {
				var cancelled bool
				result, cancelled = a.runShellTool(ctx, args, k+1)
				if cancelled {
					return "interrupted", ""
				}
			} else if call.Name == "request_user_input" && a.userInputEnabled("") {
				out, qErr := a.UserInput.Call(ctx, args, false)
				if qErr != nil {
					result = "request_user_input: the tool call failed (ValueError: " + qErr.Error() + ")"
				} else {
					result = out
				}
			} else {
				result = fmt.Sprintf("unknown tool %s", call.Name)
			}

			a.Items = append(a.Items, a.Provider.ToolResultMessage(call.ID, result))
			a.Observe("tool_end", map[string]any{"name": call.Name, "args": args, "result": result})
			// Mid-turn persistence (FreeHand save_mid_turn): write each call/result to
			// transcript.json as it happens so a crash/kill resumes knowing what ran.
			// good=false keeps this unaccepted state out of transcript.last_good.json.
			a.SaveTranscript(false)
			a.SaveMeta()
		}

		a.LoadTranscriptIfEdited("mid-turn")
		if !planNoted && a.PlanMode() {
			a.AppendNote(a.PlanModeNote())
			planNoted = true
		}
		a.flushNotes()
		if CfgBool(a.Cfg, "status_line", true) {
			a.AppendNote(a.StatusLine())
		}
		a.SaveTranscript(true)
		a.SaveMeta()
		sl := a.StatusLine()
		if len(sl) > 10 {
			sl = sl[10:]
		}
		a.Log(fmt.Sprintf("%s | %d tool calls | %d items", sl, len(calls), len(a.Items)))

		if len(calls) == 0 && resp.Status != "incomplete" {
			if a.HasPending() {
				continue
			}
			if interactive {
				return "replied", reply
			}
			return "done", reply
		}
	}
}

func invalidToolArgs(name string, args map[string]any, configuredTool string) string {
	if args == nil {
		return "arguments must be a JSON object"
	}
	if name != "bash" && name != configuredTool {
		return ""
	}
	cmd, ok := args["command"].(string)
	if !ok || cmd == "" {
		return "missing required string field 'command'"
	}
	if rawT, exists := args["timeout_s"]; exists && rawT != nil {
		timeout, okNum := toolTimeoutArg(rawT)
		if !okNum {
			return fmt.Sprintf("timeout_s must be a number of seconds, got %s; the command was not run", truncateStr(rawJSON(rawT), 200))
		}
		if timeout < 1 || timeout > 86400 {
			return fmt.Sprintf("timeout_s must be between 1 and 86400 seconds, got %d; the command was not run", timeout)
		}
	}
	return ""
}

// toolTimeoutArg mirrors FreeHand's int(float(raw_timeout)) coercion for timeout_s.
func toolTimeoutArg(raw any) (int, bool) {
	switch x := raw.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		f, err := x.Float64()
		return int(f), err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
		return int(f), true
	default:
		return 0, false
	}
}

// rawJSON renders a raw argument value for error text (JSON, truncated by the caller).
func rawJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func (a *Agent) toolOutputPath(k int) string {
	return filepath.Join(a.OutDir, fmt.Sprintf("t%03d_c%d.txt", a.metaInt("turn"), k))
}

func (a *Agent) runShellTool(ctx context.Context, args map[string]any, k int) (string, bool) {
	if a.ToolsGate != nil {
		if err := a.ToolsGate(ctx); err != nil {
			if a.IsCancelled() || ctx.Err() != nil {
				return "", true
			}
		}
	}
	workdir := CfgString(a.Cfg, "workdir", ".")
	_ = os.MkdirAll(workdir, 0o755)

	cmdText, _ := args["command"].(string)
	planPath := a.PlanFilePath()
	if a.PlanMode() {
		if blocked := CheckPlanModeCommand(cmdText, planPath, workdir); blocked != "" {
			return "bash: " + blocked, false
		}
		if isStandalonePlanWrite(cmdText, planPath, workdir) {
			_ = os.MkdirAll(filepath.Dir(planPath), 0o755)
		}
	}
	if a.PreBashHook != nil {
		if blocked := a.PreBashHook(cmdText); blocked != "" {
			return "bash: blocked by hook: " + blocked, false
		}
	}

	timeoutS := CfgInt(a.Cfg, "bash_timeout_s", DefaultBashTimeout)
	if rawT, ok := args["timeout_s"]; ok && rawT != nil {
		var parsed int
		switch x := rawT.(type) {
		case float64:
			parsed = int(x)
		case int:
			parsed = x
		case string:
			_, _ = fmt.Sscanf(x, "%d", &parsed)
		}
		if parsed >= 1 && parsed <= 86400 {
			timeoutS = parsed
		}
	}

	_ = platform.EnsurePrivateDir(a.OutDir)
	outfile := a.toolOutputPath(k)
	header := fmt.Sprintf("$ %s\n", cmdText)
	f, err := os.OpenFile(outfile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Sprintf("shell error opening output file: %v", err), false
	}
	_, _ = f.WriteString(header)

	envMap := EnvironMap()
	envList := FilterEnv(envMap, a.Cfg["shell_environment_policy"])
	envList = append(envList, "NOWT_SESSION="+a.Root, "NOWT_PLAN_FILE="+planPath)

	argv := a.Shell.CommandArgs(cmdText)
	cmdCtx, cmdCancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cmdCancel()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = workdir
	cmd.Env = envList
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.Stdin = nil
	platform.PrepareProcessGroup(cmd)

	start := time.Now()
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return fmt.Sprintf("shell start error: %v", err), false
	}
	pg, _ := platform.AttachProcessGroup(cmd)
	a.mu.Lock()
	a.procGroup = pg
	a.mu.Unlock()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	killed := false
	cancelled := false
	select {
	case waitErr = <-waitCh:
	case <-cmdCtx.Done():
		killed = true
		cancelled = a.IsCancelled() || ctx.Err() != nil
		if pg != nil {
			_ = pg.Kill()
		}
		waitErr = <-waitCh
	}

	a.mu.Lock()
	a.procGroup = nil
	a.mu.Unlock()
	if pg != nil {
		_ = pg.Close()
	}
	_ = f.Close()

	dur := time.Since(start).Seconds()
	exitCode := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}

	if cancelled {
		return "", true
	}
	if a.PostBashHook != nil {
		a.PostBashHook(cmdText, exitCode, dur)
	}

	outText := readToolOutputBounded(outfile, header)
	limit := CfgInt(a.Cfg, "tool_output_max_chars", DefaultMaxChars)
	outText = truncateMiddle(outText, limit, outfile)

	if killed {
		outText += fmt.Sprintf("\n[killed after %ds timeout]", timeoutS)
	} else {
		outText += fmt.Sprintf("\n[exit %d, %.1fs]", exitCode, dur)
	}
	a.addMetaInt("bash_calls", 1)
	a.Journal("tool_result", map[string]any{
		"tool":       a.Shell.ToolName,
		"output":     outText,
		"path":       outfile,
		"exit_code":  exitCode,
		"killed":     killed,
		"duration_s": roundTo(dur, 2),
		"ok":         exitCode == 0 && !killed,
	})
	return outText, false
}

func readToolOutputBounded(outfile, header string) string {
	info, err := os.Stat(outfile)
	if err != nil {
		return ""
	}
	size := info.Size()
	f, err := os.Open(outfile)
	if err != nil {
		return ""
	}
	defer f.Close()

	var raw []byte
	if size <= 4_000_000 {
		raw, _ = io.ReadAll(f)
	} else {
		head := make([]byte, 2_000_000)
		_, _ = io.ReadFull(f, head)
		_, _ = f.Seek(size-2_000_000, io.SeekStart)
		tail := make([]byte, 2_000_000)
		_, _ = io.ReadFull(f, tail)
		mid := fmt.Sprintf("\n…[%d bytes omitted here; full output: %s]…\n", size-4_000_000, outfile)
		raw = append(head, []byte(mid)...)
		raw = append(raw, tail...)
	}
	text := strings.ToValidUTF8(string(raw), "\ufffd")
	return strings.TrimPrefix(text, header)
}

func truncateMiddle(text string, limit int, fullPath string) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	head := limit / 2
	tail := limit - head
	removed := len(text) - limit
	return text[:head] + fmt.Sprintf("\n…[%d chars truncated; full output: %s]…\n", removed, fullPath) + text[len(text)-tail:]
}

func (a *Agent) callModel(ctx context.Context) (*Response, error) {
	reqMax := clampInt(CfgInt(a.Cfg, "request_max_retries", 4), 0, 100)
	streamMax := clampInt(CfgInt(a.Cfg, "stream_max_retries", 5), 0, 100)
	unbounded := CfgBool(a.Cfg, "unbounded_connection_retries", true)
	budgetS := CfgFloat(a.Cfg, "retry_budget_s", 0)

	cred, err := ResolveCredentials(ctx, a.Cfg, a.Store, a.Registry, false)
	if err != nil {
		return nil, err
	}
	a.SetMeta("auth", cred.Kind)

	refreshed401 := false
	unreadable := 0
	streamRetries := 0
	connRetries := 0
	waited := 0.0

	sleepWait := func(waitS float64, reason string, status any, attempt, maxRetries int, layer string, waitingNet bool) error {
		if budgetS > 0 && waited+waitS > budgetS {
			return fmt.Errorf("retry budget %.1fs exceeded (%s)", budgetS, reason)
		}
		a.addMetaInt("throttle_waits", 1)
		a.addMetaFloat("throttle_wait_s", waitS, 2)
		waited += waitS
		a.Observe("retry", map[string]any{
			"reason":              reason,
			"status":              status,
			"wait_s":              waitS,
			"attempt":             attempt,
			"max_retries":         maxRetries,
			"layer":               layer,
			"retry_at":            float64(time.Now().UnixMilli())/1000.0 + waitS,
			"waiting_for_network": waitingNet,
		})
		t := time.NewTimer(time.Duration(waitS * float64(time.Second)))
		defer t.Stop()
		select {
		case <-t.C:
			return nil
		case <-ctx.Done():
			return ErrCancelled
		}
	}

	for {
		if a.IsCancelled() || ctx.Err() != nil {
			return nil, ErrCancelled
		}

		// Inner request retry loop for 5xx and pre-response network errors.
		var resp *Response
		var sendErr error
		localRefused := 0
		for reqAttempt := 0; ; reqAttempt++ {
			a.mu.Lock()
			a.responseStarted = false
			a.mu.Unlock()
			a.addMetaInt("model_calls", 1)
			callStart := time.Now()
			resp, sendErr = a.Provider.Send(ctx, a, cred)
			a.addMetaFloat("model_latency_s", time.Since(callStart).Seconds(), 1)
			if sendErr == nil {
				return resp, nil
			}
			if a.IsCancelled() || ctx.Err() != nil {
				return nil, ErrCancelled
			}

			a.mu.Lock()
			started := a.responseStarted
			a.mu.Unlock()

			if me, ok := sendErr.(*ModelError); ok {
				if me.Status >= 500 && !NonRetryableCodes[me.Code] && !IsCompactionOverflow(me) && reqAttempt < reqMax {
					waitS := retryDelay(reqAttempt)
					if me.HasRetry && me.RetryAfter > waitS {
						waitS = me.RetryAfter
					}
					if wErr := sleepWait(waitS, fmt.Sprintf("HTTP %d", me.Status), me.Status, reqAttempt+1, reqMax, "request", false); wErr != nil {
						return nil, me
					}
					continue
				}
				break
			}

			// Network/transport error before response started
			if !started && reqAttempt < reqMax && !isCertError(sendErr) {
				if isLocalRefused(sendErr) {
					localRefused++
					if localRefused >= localRefusedMaxTries {
						break
					}
				}
				waitS := retryDelay(reqAttempt)
				if wErr := sleepWait(waitS, sendErr.Error(), nil, reqAttempt+1, reqMax, "request", false); wErr != nil {
					return nil, wErr
				}
				continue
			}
			break
		}

		// Outer stream / auth / rate-limit / connection recovery loop.
		if me, ok := sendErr.(*ModelError); ok {
			if me.Status == 401 && !refreshed401 && (cred.Kind == "chatgpt" || cred.Kind == "google" || strings.HasPrefix(cred.Kind, "oauth:")) {
				refreshed401 = true
				if newCred, rErr := ResolveCredentials(ctx, a.Cfg, a.Store, a.Registry, true); rErr == nil {
					cred = newCred
					continue
				}
			}
			if me.Kind == "json" && unreadable < 1 {
				unreadable++
				if wErr := sleepWait(0.2, "unreadable JSON response", 200, unreadable, 1, "stream", false); wErr != nil {
					return nil, me
				}
				continue
			}
			if NonRetryableCodes[me.Code] || me.IsImageError() || IsCompactionOverflow(me) || (a.EditedPending && me.RejectsTranscriptEdit()) {
				return nil, me
			}
			if (me.Code == "server_overloaded" || me.Code == "policy_capacity_unavailable") && !me.HasRetry {
				return nil, me
			}
			canRetryStream := me.Kind == "stream_interrupted" || me.Kind == "stalled" ||
				me.Status == 408 || me.Status == 409 ||
				(me.Status == 429 && (me.Code == "rate_limit_exceeded" || me.Code == "rate_limit_error" || me.HasRetry)) ||
				(me.Status >= 500 && me.HasRetry) ||
				(me.Kind == "stream_failure" && me.HasRetry)

			if canRetryStream {
				if streamRetries >= streamMax && a.LastTransport == "websocket" && !a.WSOff {
					a.FallbackHTTP("WebSocket retries exhausted")
					streamRetries = 0
					continue
				}
				if streamRetries < streamMax {
					waitS := retryDelay(streamRetries)
					if me.HasRetry && me.RetryAfter > waitS {
						waitS = me.RetryAfter
					}
					streamRetries++
					if wErr := sleepWait(waitS, me.Error(), me.Status, streamRetries, streamMax, "stream", false); wErr != nil {
						return nil, me
					}
					continue
				}
			}
			return nil, me
		}

		// Connection failure recovery (5, 10, 20, 40, 60s)
		if isConnectionFailure(sendErr) && unbounded {
			exp := connRetries
			if exp > 4 {
				exp = 4
			}
			waitS := 5.0 * float64(int(1)<<exp)
			if waitS > 60 {
				waitS = 60
			}
			connRetries++
			if wErr := sleepWait(waitS, sendErr.Error(), nil, connRetries, 0, "connection", true); wErr != nil {
				return nil, sendErr
			}
			continue
		}
		return nil, sendErr
	}
}

func (a *Agent) FallbackHTTP(detail string) {
	a.WSOff = true
	a.LastTransport = "https"
	a.Observe("transport_fallback", map[string]any{
		"message": "Switched to HTTPS streaming.",
		"detail":  detail,
	})
}

func (a *Agent) MarkResponseStarted() {
	a.mu.Lock()
	a.responseStarted = true
	a.mu.Unlock()
}

func (a *Agent) SetSteerFunc(fn func(string)) {
	a.mu.Lock()
	a.steerFn = fn
	a.mu.Unlock()
}

func (a *Agent) UpdateRequestEnds(count int) {
	a.RequestEnds = append(a.RequestEnds, count)
	if len(a.RequestEnds) > 3 {
		a.RequestEnds = a.RequestEnds[len(a.RequestEnds)-3:]
	}
}

func (a *Agent) Account(resp *Response) {
	u := resp.Usage
	cfg := a.CfgSnapshot()
	model := CfgString(cfg, "model", "")
	var catTier *PriceTier
	if a.CatalogLookup != nil {
		catTier = a.CatalogLookup(model)
	} else {
		mi := models.Lookup(model)
		if mi.Pricing != nil {
			catTier = &PriceTier{
				Input:       mi.Pricing.Input,
				CachedInput: mi.Pricing.CachedInput,
				CacheWrite:  mi.Pricing.CacheWrite,
				Output:      mi.Pricing.Output,
			}
		}
	}
	cost, known := CalculateCost(model, cfg, catTier, u.InputTokens, u.CachedTokens, u.CacheWriteTokens, u.OutputTokens, u.CostUSD)

	a.stateMu.Lock()
	a.Meta["input_tokens"] = int(jsonFloat(a.Meta["input_tokens"])) + u.InputTokens
	a.Meta["cached_tokens"] = int(jsonFloat(a.Meta["cached_tokens"])) + u.CachedTokens
	a.Meta["cache_write_tokens"] = int(jsonFloat(a.Meta["cache_write_tokens"])) + u.CacheWriteTokens
	a.Meta["output_tokens"] = int(jsonFloat(a.Meta["output_tokens"])) + u.OutputTokens
	a.Meta["reasoning_tokens"] = int(jsonFloat(a.Meta["reasoning_tokens"])) + u.ReasoningTokens
	a.Meta["last_context_tokens"] = u.InputTokens + u.OutputTokens
	if known {
		a.Meta["cost_usd"] = roundTo(jsonFloat(a.Meta["cost_usd"])+cost, 6)
	} else {
		a.Meta["cost_known"] = false
	}
	a.stateMu.Unlock()
}

func (a *Agent) StatusLine() string {
	meta := a.MetaSnapshot()
	used := int(jsonFloat(meta["last_context_tokens"]))
	if a.Provider != nil && a.Provider.Name() == ProviderCopilot && a.ContextEst != nil {
		used = *a.ContextEst
	}
	cw := CfgInt(a.Cfg, "context_window", 0)
	cwPart := ""
	if cw > 0 {
		cwPart = " / " + formatIntCommas(cw)
	}
	costPart := ""
	if known, ok := meta["cost_known"].(bool); !ok || known {
		costPart = fmt.Sprintf(" | $%.2f", jsonFloat(meta["cost_usd"]))
	}
	mins := (float64(time.Now().UnixMilli())/1000.0 - jsonFloat(meta["t0"])) / 60.0
	return fmt.Sprintf(
		"[harness] turn %d | context %s%s tokens | total in %s (cached %s) out %s%s | %.1f min elapsed",
		int(jsonFloat(meta["turn"])),
		formatIntCommas(used),
		cwPart,
		formatIntCommas(int(jsonFloat(meta["input_tokens"]))),
		formatIntCommas(int(jsonFloat(meta["cached_tokens"]))),
		formatIntCommas(int(jsonFloat(meta["output_tokens"]))),
		costPart,
		mins,
	)
}

func (a *Agent) Cancel() {
	a.mu.Lock()
	a.cancelFlag = true
	pg := a.procGroup
	fn := a.cancelFn
	a.mu.Unlock()
	if fn != nil {
		fn()
	}
	if pg != nil {
		_ = pg.Kill()
	}
	if a.Provider != nil {
		_ = a.Provider.Close()
	}
}

func (a *Agent) ResetCancel() {
	a.mu.Lock()
	a.cancelFlag = false
	a.mu.Unlock()
}

func (a *Agent) IsCancelled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancelFlag
}

func (a *Agent) Interrupted() {
	for _, cid := range a.Provider.OpenCalls(a.Items) {
		a.Items = append(a.Items, a.Provider.ToolResultMessage(cid, InterruptedToolMsg))
	}
	a.Notes = append(a.Notes, "[harness] the user interrupted your previous turn.")
	a.Journal("interrupt", map[string]any{})
	a.SetMeta("status", "idle")
	a.ResetCancel()
	a.SaveTranscript(true)
	a.SaveMeta()
}

func (a *Agent) QueueMessage(text string, images []map[string]any) {
	a.mu.Lock()
	a.inbox = append(a.inbox, PendingMessage{Text: text, Images: images})
	hasImg := false
	for _, pm := range a.inbox {
		if len(pm.Images) > 0 {
			hasImg = true
			break
		}
	}
	sf := a.steerFn
	a.mu.Unlock()
	if sf != nil && !hasImg {
		sf(text)
	}
}

func (a *Agent) Unqueue(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.steerFn != nil {
		return false
	}
	for i := len(a.inbox) - 1; i >= 0; i-- {
		if a.inbox[i].Text == text && len(a.inbox[i].Images) == 0 {
			a.inbox = append(a.inbox[:i], a.inbox[i+1:]...)
			return true
		}
	}
	return false
}

// WithdrawPending takes back the latest queued message matching text (FreeHand's
// withdraw_pending). It returns the message's image parts and ok=true when withdrawn.
// ok=false with nil images means the live steer transport may already hold the text,
// so the message cannot be taken back.
func (a *Agent) WithdrawPending(text string) (images []map[string]any, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.steerFn != nil {
		// A later text-only steer may already be in the running response; do not withdraw then.
		return nil, false
	}
	for i := len(a.inbox) - 1; i >= 0; i-- {
		if a.inbox[i].Text == text {
			imgs := a.inbox[i].Images
			a.inbox = append(a.inbox[:i], a.inbox[i+1:]...)
			return imgs, true
		}
	}
	return nil, false
}

// CanResume reports whether a failed turn (error, or context_full after a failed
// compaction) can be retried in the same session (FreeHand's can_resume).
func (a *Agent) CanResume(turn int) bool {
	status, _ := a.MetaValue("status").(string)
	cur := a.metaInt("turn")
	if len(a.Items) == 0 || cur != turn {
		return false
	}
	if status == "error" {
		return true
	}
	if status == "context_full" {
		retry, _ := a.MetaValue("retry_compaction").(bool)
		return retry
	}
	return false
}
func (a *Agent) HasPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.inbox) > 0
}

func (a *Agent) TakePending(limit int) []PendingMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.inbox) == 0 {
		return nil
	}
	if limit <= 0 || limit >= len(a.inbox) {
		out := a.inbox
		a.inbox = nil
		return out
	}
	out := make([]PendingMessage, limit)
	copy(out, a.inbox[:limit])
	a.inbox = a.inbox[limit:]
	return out
}

func (a *Agent) requestFingerprint() string {
	toolsBytes, _ := json.Marshal(a.Tools)
	raw, _ := json.Marshal([]string{
		CfgString(a.Cfg, "model", ""),
		a.Provider.Name(),
		a.Prompt,
		string(toolsBytes),
	})
	return sha256Hex(raw)
}

func (a *Agent) recordTraceRequest(rawBody []byte, listKey string, cachePoints []int) int {
	if a.Trace == nil {
		return 0
	}
	return a.Trace.RecordRequest(a.metaInt("turn"), rawBody, listKey, a.Items, cachePoints)
}

func (a *Agent) recordTraceSuccess(n int, lat float64, resp *Response) {
	if a.Trace == nil || n == 0 {
		return
	}
	a.Trace.RecordResponse(n, true, roundTo(lat, 3), map[string]any{
		"status": resp.Status,
		"usage":  resp.Usage,
	})
}

func (a *Agent) recordTraceHTTPError(n int, lat float64, me *ModelError) {
	if a.Trace == nil || n == 0 {
		return
	}
	a.Trace.RecordResponse(n, false, roundTo(lat, 3), map[string]any{
		"error_type": "http",
		"status":     me.Status,
		"code":       me.Code,
		"error":      truncateStr(me.Body, 500),
	})
}

func (a *Agent) recordTraceError(n int, lat float64, err error) {
	if a.Trace == nil || n == 0 {
		return
	}
	a.Trace.RecordResponse(n, false, roundTo(lat, 3), map[string]any{
		"error_type": "transport",
		"error":      err.Error(),
	})
}

// stallWatch aborts a streaming response if no data arrives within idleTimeout or only keepalives arrive for keepaliveTimeout.
type stallWatch struct {
	mu      sync.Mutex
	stalled bool
	stopped bool
	timer   *time.Timer
	kaTimer *time.Timer
	idle    time.Duration
	ka      time.Duration
	abort   func()
}

func newStallWatch(idle, ka time.Duration, abort func()) *stallWatch {
	sw := &stallWatch{idle: idle, ka: ka, abort: abort}
	sw.timer = time.AfterFunc(idle, sw.trigger)
	sw.kaTimer = time.AfterFunc(ka, sw.trigger)
	return sw
}

func (s *stallWatch) trigger() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stalled = true
	s.mu.Unlock()
	if s.abort != nil {
		s.abort()
	}
}

func (s *stallWatch) FeedLine(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.timer.Reset(s.idle)
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "data:") {
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if !strings.Contains(payload, `"type":"ping"`) && !strings.Contains(payload, `"type": "ping"`) &&
			!strings.Contains(payload, `"type":"keepalive"`) && !strings.Contains(payload, `"type": "keepalive"`) {
			s.kaTimer.Reset(s.ka)
		}
	}
}

func (s *stallWatch) Stalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stalled
}

func (s *stallWatch) Stop() {
	s.mu.Lock()
	s.stopped = true
	s.timer.Stop()
	s.kaTimer.Stop()
	s.mu.Unlock()
}

func retryDelay(attempt int) float64 {
	if attempt > 32 {
		attempt = 32
	}
	base := 0.2 * float64(uint64(1)<<attempt)
	jitter := 0.9 + rand.Float64()*0.2
	return base * jitter
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func roundTo(v float64, decimals int) float64 {
	pow := 1.0
	for i := 0; i < decimals; i++ {
		pow *= 10
	}
	return float64(int64(v*pow+0.5)) / pow
}

func formatIntCommas(n int) string {
	s := fmt.Sprintf("%d", n)
	if n < 0 {
		s = s[1:]
	}
	var out []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, byte(c))
	}
	if n < 0 {
		return "-" + string(out)
	}
	return string(out)
}

func isCertError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "certificate") || strings.Contains(msg, "x509")
}

func isLocalRefused(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") && (strings.Contains(msg, "127.0.0.1") || strings.Contains(msg, "localhost") || strings.Contains(msg, "[::1]"))
}

func isConnectionFailure(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection") || strings.Contains(msg, "no such host") || strings.Contains(msg, "network is unreachable")
}

var _ = sha256.New
