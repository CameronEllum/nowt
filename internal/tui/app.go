package tui

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"nowt/internal/attachments"
	"nowt/internal/backend"
	"nowt/internal/cli"
	"nowt/internal/export"
	"nowt/internal/hooks"
	"nowt/internal/models"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/snapshots"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

type queuedPrompt struct {
	Text   string
	Images []map[string]any
}

func normalizeBusyMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "steer") {
		return "steer"
	}
	return "queue"
}

type agentEventMsg struct {
	Kind string
	Data map[string]any
}

type turnDoneMsg struct {
	Status  string
	Summary string
	Err     error
	Dur     time.Duration
}

type sessionTitledMsg struct {
	SessDir string
	Title   string
}

type shellDoneMsg struct {
	Command string
	Output  string
	Exit    int
	Share   bool
}

type waitOutputMsg struct {
	Text string
}

type loginDoneMsg struct {
	Plugin    string
	Providers []string
	Err       error
}

type editorDoneMsg struct {
	Err   error
	Path  string
	Label string
	Draft bool
}

type catalogRefreshDoneMsg struct {
	Count  int
	Err    error
	Reopen bool
}

type copiedMsg struct {
	Chars int
	Err   error
}

type imagePastedMsg struct {
	Data   []byte
	MIME   string
	Name   string
	Err    error
	Silent bool // empty-paste fallback: stay quiet when there is no image
}

type pathAttachedMsg struct {
	Data []byte
	MIME string
	Name string
	Err  error
}
type tickMsg struct {
	At time.Time
}

type submitInitialMsg struct {
	Text string
}

type updateAvailableMsg struct {
	Info *fhruntime.UpdateInfo
}

type backendEventMsg struct {
	Ev backend.Event
}

type backendUsage struct {
	InputTokens   int
	OutputTokens  int
	CachedTokens  int
	ContextWindow int
	CostUSD       float64
}

type selfUpdateDoneMsg struct {
	Res       *fhruntime.UpdateResult
	CheckOnly bool
	Err       error
}

type rebuildDoneMsg struct {
	Res *fhruntime.RebuildResult
	Err error
}

type Model struct {
	SessDir      string
	CWD          string
	Agent        *fhruntime.Agent
	Snaps        *snapshots.Snapshots
	lastSnap     <-chan struct{}
	Doc          *LogDocument
	Input        *InputModel
	Files        *FileIndex
	Modal        *ModalState
	Slam         *Slam
	Palette      Palette
	Width        int
	Height       int
	ScrollY      int
	Follow       bool
	Busy         bool
	TurnStart    time.Time
	TurnCount    int
	Activity     string
	RetryReason      string
	RetryUntil       time.Time
	StreamReply      strings.Builder
	streamCacheSrc   string
	streamCacheW     int
	streamCachePal   string
	streamCacheMath  string
	streamCacheLines []string
	ShowThinking      bool
	MouseEnabled      bool
	NotifySound       bool
	NotifySoundVolume int
	NotifySoundStyle  string
	BusyMode          string
	PlanMode          bool
	SessionTitle      string
	QueuedPrompts     []queuedPrompt
	queuePanelRows     []string
	queuePanelItems    []int
	BarKind       string
	MaxLineWidth  int
	ShowAllModels bool
	UpdateInfo    *fhruntime.UpdateInfo
	Backend       backend.Backend
	BackendName   string
	BackendURL    string
	BackendUsage  backendUsage
	backendStop   context.CancelFunc

	SearchMode   bool
	SearchQuery  string
	PendingCtrlC time.Time
	PendingEsc   time.Time
	lastKeyAt    time.Time
	TurnRetryID  int

	DragActive     bool
	CompSelDrag    bool
	HasSelection   bool
	DragStartY     int
	DragStartX     int
	DragEndY       int
	DragEndX       int
	CopyToast      string
	CopyToastOK    bool
	CopyToastUntil time.Time
	pendingSteer   []string
	pasteOpen       bool
	pasteGotText    bool

	program         *tea.Program
	quitting        bool
	draftTmp        string
	slashComps      []CompletionItem
	slashCompsValid bool
	cachedCtxModel    string
	cachedCtxWin      int
	cachedMetaKey     string
	cachedNiceModel   string
	cachedProvName    string
	gitBranch         string
	footerCWDStart    int
	footerCWDEnd      int
	footerSessStart   int
	footerSessEnd     int
	footerCmdStart    int
	footerCmdEnd      int
	footerHelpStart   int
	footerHelpEnd     int
	openDirFunc       func(dir string) error
	soundPlayer       func(ok bool, volume int, style string)
	lastTermState     xansi.ProgramState
	tuiLock           *platform.FileLock
	titleRequested    bool
	ctxPending        bool

	// request_user_input modal state: the group being asked, its question index and answers so far.
	questionReqID   string
	questionIndex   int
	questionAnswers []string
}

func NewModel(sessDir, cwd string, ag *fhruntime.Agent) *Model {
	cfg := ag.Cfg
	settings := session.LoadSettings()
	themePref := fhruntime.CfgString(cfg, "theme", "auto")
	if v, _ := settings["theme"].(string); strings.TrimSpace(v) != "" {
		themePref = v
	}
	pal := DetectTheme(themePref)
	vi := cfg["vim_mode"] == true
	if v, ok := settings["vim_mode"].(bool); ok {
		vi = v
	}
	mouse := cfg["mouse"] != false
	if v, ok := settings["mouse"].(bool); ok {
		mouse = v
	}
	showThink := cfg["show_thinking"] == true
	if v, ok := settings["show_thinking"].(bool); ok {
		showThink = v
	}
	barKind := fhruntime.CfgString(cfg, "context_bar", "line")
	maxLineW := fhruntime.CfgInt(cfg, "max_line_width", fhruntime.DefaultMaxLineWidth)
	if maxLineW < 0 {
		maxLineW = 0
	}
	cmdDisplay := fhruntime.CfgString(cfg, "command_display", "summary")
	if v, _ := settings["command_display"].(string); strings.TrimSpace(v) != "" {
		cmdDisplay = v
	}
	cmdLvl := parseCommandLevel(cmdDisplay)

	m := &Model{
		SessDir:      sessDir,
		CWD:          cwd,
		Agent:        ag,
		Snaps:        snapshots.NewSnapshots(sessDir, fhruntime.CfgString(cfg, "workdir", cwd)),
		Doc:          NewLogDocument(pal, 100),
		Input:        NewInputModel(cwd, vi),
		Files:        LoadFileIndex(cwd),
		Palette:      pal,
		Width:        100,
		Height:       32,
		Follow:       true,
		ShowThinking: showThink,
		MouseEnabled:      mouse,
		NotifySound:       fhruntime.CfgBool(cfg, "notify_sound", false),
		NotifySoundVolume: normalizeSoundVolume(fhruntime.CfgInt(cfg, "notify_sound_volume", platform.DefaultNotifySoundVolume)),
		NotifySoundStyle:  platform.NormalizeNotifySoundStyle(fhruntime.CfgString(cfg, "notify_sound_style", platform.DefaultNotifySoundStyle)),
		BusyMode:          normalizeBusyMode(fhruntime.CfgString(cfg, "busy_submit_mode", "queue")),
		PlanMode:          ag.PlanMode(),
		BarKind:           barKind,
		MaxLineWidth:      maxLineW,
		lastTermState:     tea.ProgramStateIdle,
	}
	m.ctxPending = len(ag.Items) == 0
	m.attachUserInput()
	m.syncDocWidths(false)
	m.Doc.CommandLevel = cmdLvl
	m.Doc.ExpandAll = cmdLvl == CommandsExpanded
	m.Doc.MathMode = fhruntime.CfgString(cfg, "math_mode", "auto")
	m.Doc.MathRendererCmd = fhruntime.CfgString(cfg, "math_renderer_cmd", "")
	m.gitBranch = readGitBranch(cwd)
	if info := session.Info(sessDir); info != nil {
		if tStr, _ := info["title"].(string); tStr != "" {
			m.SessionTitle = tStr
			m.titleRequested = true
		}
	}
	timeline := export.Timeline(sessDir)
	if len(timeline) == 0 {
		m.appendWelcomeBanner()
	}
	m.replayTimeline(timeline)
	return m
}

func (m *Model) appendWelcomeBanner() {
	m.Doc.AppendHeader("n o w t", "")
}

func (m *Model) replaySessionHistory() {
	m.replayTimeline(export.Timeline(m.SessDir))
}

func (m *Model) replayTimeline(timeline []map[string]any) {
	for _, ev := range timeline {
		kind, _ := ev["kind"].(string)
		switch kind {
		case "user":
			txt, _ := ev["text"].(string)
			m.TurnCount++
			m.Doc.AppendUserBand(txt, m.TurnCount)
		case "assistant":
			txt, _ := ev["text"].(string)
			m.Doc.AppendReply(txt)
		case "bash", "shell":
			args, _ := ev["args"].(map[string]any)
			cmdStr, _ := args["command"].(string)
			var outStr string
			exit := 0
			if res, ok := ev["result"].(map[string]any); ok {
				outStr, _ = res["output"].(string)
				exit = int(jsonFloat(res["exit"]))
			}
			m.Doc.AppendCommand(cmdStr, outStr, exit)
		case "edit":
			label, _ := ev["label"].(string)
			if label == "" {
				label = "Context updated"
			}
			note, _ := ev["note"].(string)
			m.Doc.AppendContextEdit(label, note)
		}
	}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.scheduleTick(), m.checkForUpdateCmd())
}

func (m *Model) checkForUpdateCmd() tea.Cmd {
	if !fhruntime.CfgBool(m.Agent.CfgSnapshot(), "check_updates", true) {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		info, err := fhruntime.CheckForUpdate(ctx, fhruntime.Version)
		if err != nil || info == nil || !info.Available {
			return nil
		}
		return updateAvailableMsg{Info: info}
	}
}

func (m *Model) runRebuildCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		res, err := fhruntime.RebuildSelf(ctx, fhruntime.SelfUpdateOptions{})
		return rebuildDoneMsg{Res: res, Err: err}
	}
}

func (m *Model) runSelfUpdateCmd(checkOnly, force bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		res, err := fhruntime.SelfUpdate(ctx, fhruntime.SelfUpdateOptions{
			Check: checkOnly,
			Force: force,
		})
		return selfUpdateDoneMsg{Res: res, CheckOnly: checkOnly, Err: err}
	}
}

// WaitSnapshots blocks until all background snapshot checkpoints launched by this model finish.
func (m *Model) WaitSnapshots() {
	if m != nil && m.lastSnap != nil {
		<-m.lastSnap
	}
}

func (m *Model) scheduleTick() tea.Cmd {
	interval := 125 * time.Millisecond
	if m.Slam != nil {
		interval = time.Second / SlamRefresh
	}
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return tickMsg{At: t}
	})
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case submitInitialMsg:
		return m, m.submitMessage(msg.Text, nil)

	case questionsChangedMsg:
		m.maybeOpenQuestions()
		return m, nil

	case tea.WindowSizeMsg:
		m.Width = msg.Width
		m.Height = msg.Height
		if m.Width < 24 {
			m.Width = 24
		}
		if m.Height < 10 {
			m.Height = 10
		}
		m.syncDocWidths(true)
		m.clampScroll()
		return m, nil

	case tickMsg:
		if m.Modal != nil && m.Modal.Kind == ModalWait {
			m.Modal.WaitFrame++
		}
		if m.Slam != nil && m.Slam.Done(msg.At) {
			m.Doc.AppendContextEdit(m.Slam.DoneLabel, m.Slam.Note)
			m.Slam = nil
			m.followBottom()
		}
		if m.Busy || m.Slam != nil || (m.Modal != nil && m.Modal.Kind == ModalWait) {
			return m, m.scheduleTick()
		}
		return m, nil

	case waitOutputMsg:
		if m.Modal != nil && m.Modal.Kind == ModalWait {
			m.Modal.AppendWaitOutput(msg.Text)
		}
		return m, nil

	case loginDoneMsg:
		if m.Modal != nil && m.Modal.Kind == ModalWait {
			m.Modal = nil
		}
		if msg.Err != nil {
			m.Doc.AppendNotice("Sign-in failed ("+msg.Plugin+"): "+msg.Err.Error(), false)
		} else {
			m.Doc.AppendNotice("Signed in with "+msg.Plugin+".", true)
			if len(msg.Providers) > 0 {
				prov := msg.Providers[0]
				m.Agent.Cfg["provider"] = prov
				m.Agent.Cfg["auth"] = "oauth:" + msg.Plugin
				if msg.Plugin == "chatgpt" {
					m.Agent.Cfg["auth"] = "auto"
				}
				if msg.Plugin == "codex" {
					delete(m.Agent.Cfg, "api_base")
					delete(m.Agent.Cfg, "api_key_env")
					_ = m.Agent.SwitchAPI(fhruntime.CfgString(m.Agent.Cfg, "model", ""), prov, m.Agent.Cfg)
				}
				_ = session.SetDefaultProvider(prov, map[string]any{"auth": m.Agent.Cfg["auth"]})
			}
		}
		m.followBottom()
		return m, nil

	case catalogRefreshDoneMsg:
		m.cachedCtxModel = ""
		m.cachedMetaKey = ""
		if m.Modal != nil && m.Modal.Kind == ModalWait {
			m.Modal = nil
		}
		if msg.Err != nil {
			m.Doc.AppendNotice("Catalog refresh failed: "+msg.Err.Error(), false)
			m.followBottom()
			return m, nil
		}
		m.Doc.AppendNotice(fmt.Sprintf("Saved %d models to %s.", msg.Count, models.CatalogPath()), true)
		m.followBottom()
		if msg.Reopen {
			return m, m.openModelModal()
		}
		return m, nil

	case editorDoneMsg:
		if msg.Draft && m.draftTmp != "" {
			if raw, err := os.ReadFile(m.draftTmp); err == nil {
				m.Input.SetValue(strings.TrimRight(string(raw), "\r\n"))
			}
			_ = os.Remove(m.draftTmp)
			m.draftTmp = ""
		} else if msg.Err == nil && msg.Label != "" {
			m.Agent.LoadTranscriptIfEdited("after editor")
			m.Doc.AppendNotice("Edited "+msg.Label+".", true)
		}
		m.followBottom()
		return m, nil

	case shellDoneMsg:
		if m.Modal != nil && m.Modal.Kind == ModalWait {
			m.Modal = nil
		}
		m.Doc.AppendCommand(msg.Command, msg.Output, msg.Exit)
		if msg.Share {
			shareText := fmt.Sprintf("[user shell] $ %s (exit %d)\n%s", msg.Command, msg.Exit, msg.Output)
			_ = m.Agent.AddUserContext(shareText)
			m.Doc.AppendNotice("Shared shell output into conversation context.", true)
		}
		m.followBottom()
		return m, nil

	case copiedMsg:
		if msg.Err != nil {
			return m, m.showToast("Copy failed: "+msg.Err.Error(), false, 2500*time.Millisecond)
		}
		return m, m.showToast(fmt.Sprintf("Copied %d chars", msg.Chars), true, 2*time.Second)

	case imagePastedMsg:
		if msg.Err != nil {
			if msg.Silent {
				return m, nil
			}
			m.Doc.AppendNotice("Clipboard image error: "+msg.Err.Error(), false)
			m.followBottom()
			return m, nil
		}
		if tok, ok := m.Input.AddImage(msg.Data, msg.MIME, msg.Name); ok {
			return m, m.showToast("Attached "+tok, true, 2*time.Second)
		}
		return m, m.showToast("Image already attached", false, 2*time.Second)

	case pathAttachedMsg:
		if msg.Err != nil {
			m.Doc.AppendNotice("Image attach error: "+msg.Err.Error(), false)
			m.followBottom()
			return m, nil
		}
		if tok, ok := m.Input.AddImage(msg.Data, msg.MIME, msg.Name); ok {
			return m, m.showToast("Attached "+tok, true, 2*time.Second)
		}
		return m, m.showToast("Image already attached", false, 2*time.Second)

	case agentEventMsg:
		m.handleAgentEvent(msg.Kind, msg.Data)
		return m, nil

	case turnDoneMsg:
		m.Busy = false
		m.pendingSteer = nil
		m.Activity = ""
		m.RetryReason = ""
		m.RetryUntil = time.Time{}
		m.slashCompsValid = false
		flushed := strings.TrimSpace(m.StreamReply.String())
		m.resetStreamCache()
		ok := msg.Status == "replied" || msg.Status == "done"
		if flushed != "" {
			m.Doc.AppendReply(flushed)
		} else if ok && strings.TrimSpace(msg.Summary) != "" {
			m.Doc.AppendReply(strings.TrimSpace(msg.Summary))
		}
		dur := msg.Dur
		if dur <= 0 && !m.TurnStart.IsZero() {
			dur = time.Since(m.TurnStart)
		}
		note := ""
		if !ok {
			note = msg.Summary
		} else {
			note = m.turnCloseSummary()
		}
		if msg.Err != nil {
			ok = false
			note = msg.Err.Error()
		}
		m.Doc.AppendTurnClose(dur, ok, note)
		if m.Snaps != nil && m.Snaps.Disabled == "" && m.backendCaps().SupportsUndo {
			prev := m.lastSnap
			ch := make(chan struct{})
			m.lastSnap = ch
			go func() {
				defer close(ch)
				if prev != nil {
					<-prev
				}
				_, _ = m.Snaps.Checkpoint(truncateLabel(msg.Summary, 64))
			}()
		}
		if ok && len(m.QueuedPrompts) > 0 {
			next := m.QueuedPrompts[0]
			m.QueuedPrompts = m.QueuedPrompts[1:]
			if cmd := m.startTurn(next.Text, next.Images); cmd != nil {
				return m, cmd
			}
		} else if !ok && len(m.QueuedPrompts) > 0 {
			m.Doc.AppendNotice(fmt.Sprintf("Paused %d queued prompt(s) (/queue clear to drop).", len(m.QueuedPrompts)), false)
		}
		switch {
		case msg.Status == "interrupted":
			m.lastTermState = tea.ProgramStateIdle
		case ok:
			m.lastTermState = tea.ProgramStateDone
		default:
			m.lastTermState = tea.ProgramStateError
		}
		if m.NotifySound && msg.Status != "interrupted" {
			m.playNotifySound(ok)
		}
		if m.Backend == nil && msg.Status != "interrupted" {
			hooks.RunEvent("post_turn", map[string]any{
				"session":   filepath.Base(m.SessDir),
				"cwd":       m.CWD,
				"status":    msg.Status,
				"elapsed_s": dur.Seconds(),
			}, m.CWD, false)
		}
		m.clampScroll()
		return m, nil

	case sessionTitledMsg:
		if msg.SessDir == m.SessDir && m.SessionTitle == "" && msg.Title != "" {
			curTitle := ""
			if info := session.Info(msg.SessDir); info != nil {
				curTitle, _ = info["title"].(string)
			}
			if curTitle == "" {
				m.SessionTitle = msg.Title
				_ = session.SetTitle(msg.SessDir, msg.Title)
			}
		}
		return m, nil

	case updateAvailableMsg:
		if msg.Info != nil && msg.Info.Available {
			m.UpdateInfo = msg.Info
			m.clampScroll()
		}
		return m, nil

	case rebuildDoneMsg:
		if msg.Err != nil {
			m.Doc.AppendNotice("Rebuild failed: "+msg.Err.Error(), false)
		} else if msg.Res != nil {
			m.Doc.AppendNotice(fmt.Sprintf("Rebuilt nowt (%s). Previous binary kept at %s. Restart nowt to run the new build.", msg.Res.NewPath, msg.Res.BackupPath), true)
		}
		m.followBottom()
		return m, nil

	case selfUpdateDoneMsg:		switch {
		case msg.Err != nil:
			m.Doc.AppendNotice("Update failed: "+msg.Err.Error(), false)
		case msg.Res == nil:
			m.Doc.AppendNotice("Update check returned no result.", false)
		case msg.CheckOnly:
			if fhruntime.IsNewerVersion(msg.Res.Current, msg.Res.Latest) {
				m.UpdateInfo = &fhruntime.UpdateInfo{
					Current:   msg.Res.Current,
					Latest:    msg.Res.Latest,
					URL:       msg.Res.URL,
					Available: true,
				}
				m.Doc.AppendNotice(fmt.Sprintf("Update available: v%s → v%s (run /update to install)", msg.Res.Current, msg.Res.Latest), true)
			} else {
				m.UpdateInfo = nil
				m.Doc.AppendNotice(fmt.Sprintf("Nowt v%s is up to date.", msg.Res.Current), true)
			}
		case !msg.Res.Updated:
			m.UpdateInfo = nil
			m.Doc.AppendNotice(fmt.Sprintf("Nowt v%s is already up to date (latest: v%s).", msg.Res.Current, msg.Res.Latest), true)
		default:
			m.UpdateInfo = nil
			m.Doc.AppendNotice(fmt.Sprintf("Updated Nowt v%s → v%s (%s). Restart Nowt to run the new version.", msg.Res.Current, msg.Res.Latest, msg.Res.ExecPath), true)
		}
		m.followBottom()
		return m, nil

	case backendEventMsg:
		return m.handleBackendEvent(msg.Ev)

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.PasteMsg:
		if msg.Content != "" {
			m.pasteGotText = true
		}
		return m.handlePaste(msg.Content)

	case tea.PasteStartMsg:
		m.pasteOpen = true
		m.pasteGotText = false
		return m, nil

	case tea.PasteEndMsg:
		wasOpen := m.pasteOpen
		m.pasteOpen = false
		// Windows Terminal turns Ctrl+V into a bracketed paste; when the clipboard holds
		// an image there is no text between start and end. Attach the clipboard image.
		if wasOpen && !m.pasteGotText && runtime.GOOS == "windows" && m.Modal == nil && !m.SearchMode && !m.Input.HistSearchActive {
			return m, m.clipboardImageCmdQuiet()
		}
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) handleAgentEvent(kind string, data map[string]any) {
	switch kind {
	case "model_call":
		m.RetryReason = ""
		m.RetryUntil = time.Time{}
		m.Activity = "Thinking"
	case "stream":
		evName, _ := data["event"].(string)
		evData, _ := data["data"].(map[string]any)
		switch evName {
		case "response.output_text.delta":
			m.RetryReason = ""
			m.RetryUntil = time.Time{}
			m.Activity = "Writing"
			if delta, _ := evData["delta"].(string); delta != "" {
				m.StreamReply.WriteString(delta)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_summary_part.added":
			m.Activity = "Reasoning"
			if m.ShowThinking {
				if delta, _ := evData["delta"].(string); delta != "" && strings.Contains(delta, "\n") {
					m.Doc.AppendNotice("thinking: "+truncateLabel(delta, 140), false)
				}
			}
		}
	case "reasoning":
		m.Activity = "Reasoning"
		if m.ShowThinking {
			if txt, _ := data["text"].(string); strings.TrimSpace(txt) != "" {
				m.Doc.AppendNotice("thinking: "+truncateLabel(txt, 140), false)
			}
		}
	case "text":
		m.Activity = "Writing"
		if txt, _ := data["text"].(string); txt != "" {
			m.StreamReply.WriteString(txt)
		} else if delta, _ := data["delta"].(string); delta != "" {
			m.StreamReply.WriteString(delta)
		}
	case "tool_start":
		m.RetryReason = ""
		m.RetryUntil = time.Time{}
		tool, _ := data["name"].(string)
		if tool == "" {
			tool, _ = data["tool"].(string)
		}
		args, _ := data["args"].(map[string]any)
		act := "Running " + tool
		if args != nil {
			if desc, _ := args["description"].(string); strings.TrimSpace(desc) != "" {
				act = truncateLabel(desc, 52)
			} else if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
				act = truncateLabel(cmd, 52)
			}
		}
		m.Activity = act
		if tool == "request_user_input" {
			// The model is asking; open the question modal on the next frame (the
			// runtime store already holds the pending group by the time the tool runs).
			m.maybeOpenQuestions()
		}
		if txt := strings.TrimSpace(m.StreamReply.String()); txt != "" {
			m.Doc.AppendReply(txt)
			m.resetStreamCache()
		}
	case "tool_end":
		tool, _ := data["name"].(string)
		if tool == "" {
			tool, _ = data["tool"].(string)
		}
		args, _ := data["args"].(map[string]any)
		outStr, _ := data["result"].(string)
		if outStr == "" {
			outStr, _ = data["output"].(string)
		}
		if tool == "bash" || tool == "shell" {
			cmdStr, _ := data["command"].(string)
			if cmdStr == "" && args != nil {
				cmdStr, _ = args["command"].(string)
			}
			exit := int(jsonFloat(data["exit"]))
			if exit == 0 {
				if st, _ := data["status"].(string); st != "" {
					exit = parseExitFromOutput(st)
				}
			}
			if exit == 0 {
				exit = parseExitFromOutput(outStr)
			}
			m.Doc.AppendCommand(cmdStr, outStr, exit)
		} else {
			ok := data["ok"] != false && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(outStr)), "error:")
			m.Doc.AppendToolResult(tool, outStr, ok)
		}
	case "transcript_edit", "context_edit":
		note, _ := data["note"].(string)
		if note == "" {
			tb := jsonFloat(data["tokens_before"])
			ta := jsonFloat(data["tokens_after_est"])
			if tb > 0 || ta > 0 {
				note = fmt.Sprintf("%s → %s", formatCompactTokens(tb), formatCompactTokens(ta))
			}
		}
		if note == "" {
			before := jsonFloat(data["before_pct"])
			after := jsonFloat(data["after_pct"])
			if before > 0 || after > 0 {
				note = fmt.Sprintf("%.0f%% → %.0f%%", before*100, after*100)
			}
		}
		label, _ := data["label"].(string)
		if label == "" {
			if kind == "transcript_edit" {
				label = "Context edited"
			} else {
				label = "Context updated"
			}
		}
		m.Doc.AppendContextEdit(label, note)
	case "retry":
		reason, _ := data["reason"].(string)
		if reason == "" {
			reason, _ = data["error"].(string)
		}
		if reason == "" {
			reason = "transient error"
		}
		m.RetryReason = truncateLabel(reason, 40)
		if at := jsonFloat(data["retry_at"]); at > 0 {
			m.RetryUntil = time.UnixMilli(int64(at * 1000))
		} else if ws := jsonFloat(data["wait_s"]); ws > 0 {
			m.RetryUntil = time.Now().Add(time.Duration(ws * float64(time.Second)))
		}
		m.Activity = "Retrying"
	case "delivered":
		if data["steered"] == true {
			if txt := strings.TrimSpace(m.StreamReply.String()); txt != "" {
				m.Doc.AppendReply(txt)
				m.resetStreamCache()
			}
			if txt, _ := data["text"].(string); txt != "" && !m.consumePendingSteer(txt) {
				m.TurnCount++
				m.Doc.AppendUserBand(txt, m.TurnCount)
			}
		}
	case "steered":
		if txt, _ := data["text"].(string); txt != "" && !m.consumePendingSteer(txt) {
			m.TurnCount++
			m.Doc.AppendUserBand(txt, m.TurnCount)
		}
	}
	m.clampScroll()
}

var exitBracketRe = regexp.MustCompile(`\[exit (\d+)`)

func parseExitFromOutput(out string) int {
	matches := exitBracketRe.FindAllStringSubmatch(out, -1)
	if len(matches) > 0 {
		if n, err := strconv.Atoi(matches[len(matches)-1][1]); err == nil {
			return n
		}
	}
	trim := strings.TrimSpace(out)
	if strings.HasPrefix(trim, "exit ") {
		rest := strings.TrimPrefix(trim, "exit ")
		fields := strings.FieldsFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if len(fields) > 0 {
			if n, err := strconv.Atoi(fields[0]); err == nil {
				return n
			}
		}
	}
	return 0
}

func (m *Model) agentObserver() func(kind string, data map[string]any) {
	return func(kind string, data map[string]any) {
		if m.program != nil {
			m.program.Send(agentEventMsg{Kind: kind, Data: fhruntime.CloneMap(data)})
		}
	}
}

func (m *Model) showToast(msg string, ok bool, d time.Duration) tea.Cmd {
	if d <= 0 {
		d = 2 * time.Second
	}
	m.CopyToast = msg
	m.CopyToastOK = ok
	m.CopyToastUntil = time.Now().Add(d)
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickMsg{At: t} })
}

func (m *Model) cycleCommandDisplay() tea.Cmd {
	lvl := m.Doc.CycleCommandLevel()
	m.clampScroll()
	lvlName := commandLevelName(lvl)
	_ = session.SaveSetting("command_display", lvlName)
	m.Agent.SetCfg("command_display", lvlName)
	_ = m.Agent.SaveConfig()
	switch lvl {
	case CommandsExpanded:
		return m.showToast("Commands: expanded", true, 1800*time.Millisecond)
	case CommandsHidden:
		return m.showToast("Commands: hidden", true, 1800*time.Millisecond)
	default:
		return m.showToast("Commands: summary", true, 1800*time.Millisecond)
	}
}

func commandLevelName(lvl int) string {
	switch lvl {
	case CommandsExpanded:
		return "expanded"
	case CommandsHidden:
		return "hidden"
	default:
		return "summary"
	}
}

func parseCommandLevel(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "expanded", "expand", "all":
		return CommandsExpanded
	case "hidden", "hide", "none":
		return CommandsHidden
	default:
		return CommandsSummary
	}
}

func normalizeSoundVolume(vol int) int {
	if vol <= 0 {
		return platform.DefaultNotifySoundVolume
	}
	return platform.ClampNotifyVolume(vol)
}

func (m *Model) playNotifySound(ok bool) {
	vol := normalizeSoundVolume(m.NotifySoundVolume)
	style := platform.NormalizeNotifySoundStyle(m.NotifySoundStyle)
	if m.soundPlayer != nil {
		m.soundPlayer(ok, vol, style)
		return
	}
	go platform.PlayNotifySoundStyled(style, vol)
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.Modal != nil {
		return m, nil
	}
	bannerLines, compLines, activityLines, footerLine, vpH := m.layoutChrome()
	docLines := m.Doc.Lines()
	if sl := m.renderedStreamLines(); len(sl) > 0 {
		docLines = append(append([]string(nil), docLines...), sl...)
	}
	scroll := m.effectiveScroll(vpH, len(docLines))

	ev := msg.Mouse()
	if wheel, ok := msg.(tea.MouseWheelMsg); ok {
		switch wheel.Button {
		case tea.MouseWheelUp:
			m.scrollBy(-3)
		case tea.MouseWheelDown:
			m.scrollBy(3)
		}
		return m, nil
	}

	bannerLen := len(bannerLines)
	rowsLen := bannerLen + vpH + len(activityLines) + len(compLines) + 1
	clampRow := func(row int) int {
		if row < bannerLen {
			return bannerLen
		}
		if row > rowsLen-1 {
			return rowsLen - 1
		}
		return row
	}

	switch msg.(type) {
	case tea.MouseClickMsg:
		if ev.Button != tea.MouseLeft || ev.Y < bannerLen {
			return m, nil
		}
		// A drag inside the composer select its text (composer-local selection),
		// not the screen-wide transcript selection.
		if off, ok := m.composerRuneAt(ev.Y, ev.X); ok {
			m.HasSelection = false
			m.DragActive = true
			m.CompSelDrag = true
			m.Input.SelAnchor = off
			m.Input.SelFocus = off
			return m, nil
		}
		row := clampRow(ev.Y)
		m.DragActive = true
		m.HasSelection = true
		m.DragStartY = row
		m.DragStartX = ev.X
		m.DragEndY = row
		m.DragEndX = ev.X
	case tea.MouseMotionMsg:
		if m.DragActive {
			if m.CompSelDrag {
				if off, ok := m.composerRuneAt(ev.Y, ev.X); ok {
					m.Input.SelFocus = off
				}
				return m, nil
			}
			m.DragEndY = clampRow(ev.Y)
			m.DragEndX = ev.X
		}
	case tea.MouseReleaseMsg:
		if m.CompSelDrag {
			m.CompSelDrag = false
			m.DragActive = false
			if off, ok := m.composerRuneAt(ev.Y, ev.X); ok {
				m.Input.SelFocus = off
			}
			if !m.Input.HasTextSelection() {
				m.Input.ClearSelection()
			}
			return m, nil
		}
		if m.DragActive {
			m.DragActive = false
			m.DragEndY = clampRow(ev.Y)
			m.DragEndX = ev.X
			// A click is a press+release without a drag: allow one column of mouse jitter
			// (small hand movements during a click must not swallow clickable UI actions).
			if m.DragStartY == m.DragEndY && absInt(m.DragStartX-m.DragEndX) <= 1 {
				m.HasSelection = false
				return m, m.handleRowClick(m.DragStartY, m.DragStartX)
			}
			rows := m.screenPlainRows(docLines, bannerLen, vpH, scroll, activityLines, compLines, footerLine)
			sel := extractPlainRange(rows, m.DragStartY, m.DragStartX, m.DragEndY, m.DragEndX)
			if strings.TrimSpace(sel) == "" {
				m.HasSelection = false
				return m, nil
			}
			return m, func() tea.Msg {
				err := platform.CopyText(sel)
				return copiedMsg{Chars: len([]rune(sel)), Err: err}
			}
		}
	}
	return m, nil
}

// handleRowClick runs a single click action for the screen row (deferred to release so a
// drag over clickable text selects and copies it instead).
func (m *Model) handleRowClick(screenY, x int) tea.Cmd {
	bannerLines, compLines, activityLines, _, vpH := m.layoutChrome()
	y := screenY - len(bannerLines)
	if y < 0 {
		return nil
	}
	if y < vpH {
		scroll := m.effectiveScroll(vpH, m.Doc.LineCount())
		if m.Doc.ToggleBlockAt(scroll + y) {
			m.clampScroll()
		}
		return nil
	}
	if y < vpH+len(activityLines) {
		if !m.Follow {
			m.followBottom()
		}
		return nil
	}
	compStartY := vpH + len(activityLines)
	panelH := len(m.queuePanelRows)
	if y >= compStartY && y < compStartY+panelH {
		if idx, ok := m.queuePanelHit(y - compStartY); ok {
			m.openQueueItemModal(idx)
		}
		return nil
	}
	if m.Input.LastMetaRowOffset >= 0 && y == compStartY+panelH+m.Input.LastMetaRowOffset {
		switch m.Input.MetaActionAt(x) {
		case "model":
			return m.openModelModal()
		case "effort":
			return m.openEffortModal()
		case "busy":
			return m.toggleBusyMode()
		case "backend":
			return m.openBackendModeModal()
		}
		return nil
	}
	footerY := compStartY + len(compLines)
	if y == footerY {
		if m.footerSessEnd > m.footerSessStart && x >= m.footerSessStart && x < m.footerSessEnd {
			return m.openResumeModal()
		}
		if m.CWD != "" && x >= m.footerCWDStart && x < m.footerCWDEnd {
			return m.openDirInExplorer(m.CWD)
		}
		if m.footerCmdEnd > m.footerCmdStart && x >= m.footerCmdStart && x < m.footerCmdEnd {
			return m.openCommandPalette()
		}
		if m.footerHelpEnd > m.footerHelpStart && x >= m.footerHelpStart && x < m.footerHelpEnd {
			m.Modal = NewHelpModal()
			return nil
		}
	}
	return nil
}

// screenPlainRows returns the stripped text of every screen row (banner rows are empty),
// aligned with the rows rendered in View for selection and row hit-testing.
func (m *Model) screenPlainRows(docLines []string, bannerLen, vpH, scroll int, activityLines, compLines []string, footerLine string) []string {
	docCount := m.Doc.LineCount()
	rows := make([]string, 0, bannerLen+vpH+len(activityLines)+len(compLines)+1)
	for i := 0; i < bannerLen; i++ {
		rows = append(rows, "")
	}
	for i := 0; i < vpH; i++ {
		idx := scroll + i
		switch {
		case idx < 0 || idx >= len(docLines):
			rows = append(rows, "")
		case idx < docCount:
			rows = append(rows, m.Doc.PlainLine(idx))
		default:
			rows = append(rows, xansi.Strip(docLines[idx]))
		}
	}
	for _, ln := range activityLines {
		if IsGraphicsLine(ln) {
			rows = append(rows, "")
		} else {
			rows = append(rows, xansi.Strip(ln))
		}
	}
	for _, ln := range compLines {
		rows = append(rows, xansi.Strip(ln))
	}
	rows = append(rows, xansi.Strip(footerLine))
	return rows
}

// extractPlainRange slices plain rows between screen coordinates (row, column).
func extractPlainRange(rows []string, sY, sX, eY, eX int) string {
	if len(rows) == 0 {
		return ""
	}
	if sY > eY || (sY == eY && sX > eX) {
		sY, eY = eY, sY
		sX, eX = eX, sX
	}
	if sY < 0 {
		sY = 0
		sX = 0
	}
	if eY >= len(rows) {
		eY = len(rows) - 1
	}
	if sY >= len(rows) || eY < sY {
		return ""
	}
	var out []string
	for ln := sY; ln <= eY; ln++ {
		runes := []rune(rows[ln])
		a := 0
		b := len(runes)
		if ln == sY && sX > 0 {
			a = sX
			if a > len(runes) {
				a = len(runes)
			}
		}
		if ln == eY && eX >= 0 && eX+1 < len(runes) {
			b = eX + 1
		}
		if b < a {
			b = a
		}
		out = append(out, string(runes[a:b]))
	}
	return strings.Join(out, "\n")
}

// SelectionText returns the plain text covered by the current screen selection.
func (m *Model) SelectionText() string {
	if !m.HasSelection {
		return ""
	}
	bannerLines, compLines, activityLines, footerLine, vpH := m.layoutChrome()
	docLines := m.Doc.Lines()
	if sl := m.renderedStreamLines(); len(sl) > 0 {
		docLines = append(append([]string(nil), docLines...), sl...)
	}
	scroll := m.effectiveScroll(vpH, len(docLines))
	rows := m.screenPlainRows(docLines, len(bannerLines), vpH, scroll, activityLines, compLines, footerLine)
	return extractPlainRange(rows, m.DragStartY, m.DragStartX, m.DragEndY, m.DragEndX)
}

// highlightStyledSelection overlays the selection highlight on a styled screen row.
func highlightStyledSelection(styled, plain string, rowIdx, sY, sX, eY, eX int, p Palette) (string, bool) {
	if sY > eY || (sY == eY && sX > eX) {
		sY, eY = eY, sY
		sX, eX = eX, sX
	}
	if rowIdx < sY || rowIdx > eY {
		return "", false
	}
	runes := []rune(plain)
	start := 0
	end := len(runes)
	if rowIdx == sY && sX > 0 {
		start = sX
		if start > len(runes) {
			start = len(runes)
		}
	}
	if rowIdx == eY && eX >= 0 && eX+1 < len(runes) {
		end = eX + 1
	}
	if end <= start {
		return "", false
	}
	total := xansi.StringWidth(styled)
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	if end <= start {
		return "", false
	}
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color(p.Accent)).Foreground(lipgloss.Color(p.Band))
	return xansi.Cut(styled, 0, start) + selStyle.Render(string(runes[start:end])) + xansi.Cut(styled, end, total), true
}

// clipboardImageCmd reads an image from the OS clipboard asynchronously and prepares it
// for the composer. Shared by the Ctrl+V binding and the Windows empty-paste fallback.
func (m *Model) clipboardImageCmd() tea.Cmd { return m.clipboardImageCmdMode(false) }

// clipboardImageCmdQuiet is the empty-paste fallback: it stays silent when the clipboard
// holds no image (e.g. a real copy of nothing), so it never spams a notice.
func (m *Model) clipboardImageCmdQuiet() tea.Cmd { return m.clipboardImageCmdMode(true) }

func (m *Model) clipboardImageCmdMode(silent bool) tea.Cmd {
	budget := attachments.Budget(m.Agent.Cfg)
	return func() tea.Msg {
		imgData, clipName, err := platform.ReadClipboardImage()
		if err != nil {
			return imagePastedMsg{Err: err, Silent: silent}
		}
		if clipName == "" {
			clipName = "clipboard"
		}
		prep, mime, err := attachments.Prepare(imgData, clipName, budget)
		if err != nil {
			return imagePastedMsg{Err: err, Silent: silent}
		}
		return imagePastedMsg{Data: prep, MIME: mime, Name: clipName}
	}
}
func (m *Model) handlePaste(content string) (tea.Model, tea.Cmd) {
	if content == "" {
		// Windows Terminal intercepts Ctrl+V and sends an empty bracketed paste when the
		// clipboard holds an image (no text). Treat that as "attach the clipboard image".
		if runtime.GOOS == "windows" && m.Modal == nil && !m.SearchMode && !m.Input.HistSearchActive {
			return m, m.clipboardImageCmdQuiet()
		}
		return m, nil
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	singleLine := strings.ReplaceAll(strings.TrimRight(norm, "\n"), "\n", " ")

	if m.Modal != nil {
		mod := m.Modal
		switch mod.Kind {
		case ModalSecret:
			mod.Input += strings.ReplaceAll(norm, "\n", "")
		case ModalAsk:
			mod.Input += singleLine
		case ModalSelect:
			if mod.CustomMode {
				mod.Input += singleLine
			} else if mod.Filterable {
				mod.Filter += singleLine
				mod.ApplyFilter()
			}
		}
		return m, nil
	}

	if m.SearchMode {
		m.SearchQuery += singleLine
		hits := m.Doc.SetSearch(m.SearchQuery)
		if len(hits) > 0 {
			m.scrollToLine(hits[0])
		}
		return m, nil
	}

	if m.Input.HistSearchActive {
		m.Input.HistSearchQuery += singleLine
		m.Input.UpdateHistorySearch()
		return m, nil
	}

	if m.Input.ViEnabled && m.Input.ViMode == "normal" {
		return m, nil
	}

	if cmd := m.tryAttachPastedImages(content); cmd != nil {
		return m, cmd
	}

	m.Input.InsertText(content, true)
	m.refreshInputCompletions()
	return m, nil
}

// tryAttachPastedImages turns a paste that looks like one image path per line (a file
// dropped into the terminal, or a copied file:// URI) into image attachments. It
// returns a command when at least one line was a readable image, leaving plain text
// pastes untouched.
func (m *Model) tryAttachPastedImages(content string) tea.Cmd {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var paths []string
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if !attachments.LooksLikeImage(s, m.CWD) {
			return nil
		}
		paths = append(paths, s)
	}
	if len(paths) == 0 {
		return nil
	}
	room := attachments.ImagesMax - m.Input.ImageCount()
	if room <= 0 {
		return m.showToast(fmt.Sprintf("Image limit reached (%d)", attachments.ImagesMax), false, 2*time.Second)
	}
	if len(paths) > room {
		paths = paths[:room]
	}
	budget := attachments.Budget(m.Agent.Cfg)
	sessDir := m.SessDir
	cwd := m.CWD
	return tea.Batch(m.loadImagePaths(paths, cwd, sessDir, budget)...)
}

func (m *Model) loadImagePaths(paths []string, cwd, sessDir string, budget int) []tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(paths))
	for _, p := range paths {
		raw := p
		cmds = append(cmds, func() tea.Msg {
			roots := []string{sessDir, os.TempDir()}
			data, mime, name, err := attachments.FromPath(raw, cwd, budget, roots...)
			if err != nil {
				return pathAttachedMsg{Err: err}
			}
			return pathAttachedMsg{Data: data, MIME: mime, Name: name}
		})
	}
	return cmds
}

func (m *Model) refreshInputCompletions() {
	var slash []CompletionItem
	if m.Input.NeedsSlashCompletions() {
		if !m.slashCompsValid {
			m.slashComps = AllSlashCompletions(m.CWD, m.Agent.Cfg["project_instructions"] != false)
			m.slashCompsValid = true
		}
		slash = m.slashComps
	}
	m.Input.RefreshCompletions(m.Files, slash)
}

func (m *Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	// On Windows a paste is a burst of plain key events with no Paste flag, so an Enter
	// arriving mid-burst is a line break from the paste, not a submit.
	rapid := runtime.GOOS == "windows" && !m.lastKeyAt.IsZero() && time.Since(m.lastKeyAt) < PasteBurstWindow
	m.lastKeyAt = time.Now()

	// Modal intercepts all keystrokes when open.
	if m.Modal != nil {
		return m.handleModalKey(msg)
	}

	// Search bar mode (Ctrl-F).
	if m.SearchMode {
		switch key {
		case "esc":
			m.SearchMode = false
			m.SearchQuery = ""
			m.Doc.SetSearch("")
		case "enter":
			if line, _, total := m.Doc.NextMatch(1); total > 0 && line >= 0 {
				m.scrollToLine(line)
			}
		case "shift+enter", "up":
			if line, _, total := m.Doc.NextMatch(-1); total > 0 && line >= 0 {
				m.scrollToLine(line)
			}
		case "backspace":
			r := []rune(m.SearchQuery)
			if len(r) > 0 {
				m.SearchQuery = string(r[:len(r)-1])
				hits := m.Doc.SetSearch(m.SearchQuery)
				if len(hits) > 0 {
					m.scrollToLine(hits[0])
				}
			}
		default:
			if len(msg.Text) > 0 {
				m.SearchQuery += msg.Text
				hits := m.Doc.SetSearch(m.SearchQuery)
				if len(hits) > 0 {
					m.scrollToLine(hits[0])
				}
			}
		}
		return m, nil
	}

	// Reverse history search (Ctrl-R).
	if m.Input.HistSearchActive {
		switch key {
		case "esc":
			m.Input.HistSearchActive = false
		case "ctrl+r":
			if len(m.Input.HistSearchHits) > 0 {
				m.Input.HistSearchIdx = (m.Input.HistSearchIdx + 1) % len(m.Input.HistSearchHits)
			}
		case "enter":
			if m.Input.HistSearchIdx >= 0 && m.Input.HistSearchIdx < len(m.Input.HistSearchHits) {
				m.Input.SetValue(m.Input.HistSearchHits[m.Input.HistSearchIdx])
			}
			m.Input.HistSearchActive = false
		case "backspace":
			r := []rune(m.Input.HistSearchQuery)
			if len(r) > 0 {
				m.Input.HistSearchQuery = string(r[:len(r)-1])
				m.Input.UpdateHistorySearch()
			}
		default:
			if len(msg.Text) > 0 {
				m.Input.HistSearchQuery += msg.Text
				m.Input.UpdateHistorySearch()
			}
		}
		return m, nil
	}

	// Global shortcuts
	switch key {
	case "ctrl+c":
		if m.Input.HasTextSelection() {
			sel := m.Input.SelectionText()
			return m, func() tea.Msg {
				err := platform.CopyText(sel)
				return copiedMsg{Chars: len([]rune(sel)), Err: err}
			}
		}
		if m.HasSelection && !m.Busy {
			sel := m.SelectionText()
			m.HasSelection = false
			if strings.TrimSpace(sel) != "" {
				return m, func() tea.Msg {
					err := platform.CopyText(sel)
					return copiedMsg{Chars: len([]rune(sel)), Err: err}
				}
			}
			return m, nil
		}
		if m.Busy {
			if m.Backend != nil {
				go func(b backend.Backend) { _ = b.Cancel(context.Background()) }(m.Backend)
			} else {
				m.Agent.Cancel()
			}
			m.RetryReason = ""
			m.RetryUntil = time.Time{}
			return m, m.showToast("Cancelling turn…", false, 2*time.Second)
		}
		now := time.Now()
		if !m.PendingCtrlC.IsZero() && now.Sub(m.PendingCtrlC) < 1500*time.Millisecond {
			m.quitting = true
			return m, tea.Quit
		}
		m.PendingCtrlC = now
		return m, m.showToast("Ctrl-C again to exit", false, 1600*time.Millisecond)

	case "ctrl+x":
		if sel := m.Input.CutSelection(); sel != "" {
			m.refreshInputCompletions()
			return m, func() tea.Msg {
				err := platform.CopyText(sel)
				return copiedMsg{Chars: len([]rune(sel)), Err: err}
			}
		}
		return m, nil

	case "esc":
		if m.Input.HasTextSelection() {
			m.Input.ClearSelection()
			return m, nil
		}
		if m.HasSelection {
			m.HasSelection = false
			return m, nil
		}
		if len(m.Input.Completions) > 0 {
			m.Input.Completions = nil
			m.Input.CompKind = ""
			return m, nil
		}
		if m.Busy {
			if m.Backend != nil {
				go func(b backend.Backend) { _ = b.Cancel(context.Background()) }(m.Backend)
			} else {
				m.Agent.Cancel()
			}
			m.RetryReason = ""
			m.RetryUntil = time.Time{}
			return m, m.showToast("Stopping turn…", false, 2*time.Second)
		}
		if m.Input.ViEnabled && m.Input.ViMode == "insert" {
			m.Input.ViMode = "normal"
			return m, nil
		}
		now := time.Now()
		if !m.PendingEsc.IsZero() && now.Sub(m.PendingEsc) < 600*time.Millisecond {
			m.PendingEsc = time.Time{}
			return m, m.openRewindModal()
		}
		m.PendingEsc = now
		return m, nil

	case "ctrl+o":
		return m, m.cycleCommandDisplay()

	case "ctrl+f":
		m.SearchMode = true
		m.SearchQuery = ""
		return m, nil

	case "ctrl+r":
		m.Input.HistSearchActive = true
		m.Input.HistSearchQuery = ""
		m.Input.UpdateHistorySearch()
		return m, nil

	case "ctrl+v", "ctrl+shift+v", "alt+v":
		if m.Input.ImageCount() >= attachments.ImagesMax {
			return m, m.showToast(fmt.Sprintf("Image limit reached (%d)", attachments.ImagesMax), false, 2*time.Second)
		}
		return m, m.clipboardImageCmd()

	case "ctrl+g":
		tmp, err := os.CreateTemp("", "nowt-draft-*.md")
		if err != nil {
			return m, nil
		}
		_, _ = tmp.WriteString(m.Input.Value())
		_ = tmp.Close()
		m.draftTmp = tmp.Name()
		argv := platform.ResolveTerminalEditor(m.draftTmp, true)
		if len(argv) == 0 {
			return m, nil
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
			return editorDoneMsg{Err: err, Path: m.draftTmp, Draft: true}
		})

	case "ctrl+p":
		return m, m.openCommandPalette()

	case "ctrl+end":
		m.followBottom()
		return m, nil

	case "ctrl+m":
		if !m.Busy {
			return m, m.openModelModalWithEffort(true)
		}
		return m, nil

	case "ctrl+e":
		if !m.Busy {
			return m, m.openEffortModal()
		}
		return m, nil

	case "alt+p":
		if !m.Busy {
			return m, m.openModelModal()
		}
		return m, nil

	case "alt+s":
		return m, m.toggleBusyMode()

	case "shift+tab":
		return m, m.togglePlanMode()

	case "alt+up":
		offs := m.Doc.UserBandOffsets()
		for i := len(offs) - 1; i >= 0; i-- {
			if offs[i] < m.ScrollY {
				m.scrollToLine(offs[i])
				return m, nil
			}
		}
		if len(offs) > 0 {
			m.scrollToLine(offs[0])
		}
		return m, nil

	case "alt+down":
		offs := m.Doc.UserBandOffsets()
		for _, off := range offs {
			if off > m.ScrollY {
				m.scrollToLine(off)
				return m, nil
			}
		}
		m.followBottom()
		return m, nil

	case "pgup":
		m.scrollBy(-maxInt(1, m.viewportHeight()/2))
		return m, nil

	case "pgdown":
		m.scrollBy(maxInt(1, m.viewportHeight()/2))
		return m, nil

	case "?":
		if len(m.Input.Runes) == 0 {
			m.Modal = NewHelpModal()
			return m, nil
		}
	}

	// Vi normal mode navigation in composer
	if m.Input.ViEnabled && m.Input.ViMode == "normal" {
		switch key {
		case "i":
			m.Input.ViMode = "insert"
			return m, nil
		case "a":
			m.Input.MoveRight()
			m.Input.ViMode = "insert"
			return m, nil
		case "h", "left":
			m.Input.MoveLeft()
			return m, nil
		case "l", "right":
			m.Input.MoveRight()
			return m, nil
		case "0":
			m.Input.Home()
			return m, nil
		case "$":
			m.Input.End()
			return m, nil
		case "x":
			m.Input.DeleteForward()
			return m, nil
		case "ctrl+z":
			m.Input.Undo()
			return m, nil
		case "ctrl+shift+z", "ctrl+y":
			m.Input.Redo()
			return m, nil
		case "b":
			m.Input.MoveWordLeft()
			return m, nil
		case "w":
			m.Input.MoveWordRight()
			return m, nil
		case "enter":
			return m.handleSubmit()
		}
		return m, nil
	}

	// Completion navigation
	if len(m.Input.Completions) > 0 && m.Input.CompKind != "slash-hint" {
		switch key {
		case "tab":
			m.Input.AcceptCompletion()
			m.refreshInputCompletions()
			return m, nil
		case "up":
			m.Input.CompIdx--
			if m.Input.CompIdx < 0 {
				m.Input.CompIdx = len(m.Input.Completions) - 1
			}
			return m, nil
		case "down":
			m.Input.CompIdx = (m.Input.CompIdx + 1) % len(m.Input.Completions)
			return m, nil
		}
	}

	switch key {
	case "enter":
		// An Enter inside a pasted block is a line break, not a submit.
		if rapid {
			m.Input.InsertText("\n", false)
			break
		}
		if len(m.Input.Completions) > 0 && strings.HasPrefix(m.Input.Value(), "/") && !strings.Contains(m.Input.Value(), " ") {
			m.Input.AcceptCompletion()
		}
		return m.handleSubmit()
	case "ctrl+j", "alt+enter", "shift+enter":
		m.Input.InsertText("\n", false)
	case "left":
		m.Input.MoveLeft()
	case "right":
		m.Input.MoveRight()
	case "ctrl+a", "home":
		m.Input.Home()
	case "end":
		m.Input.End()
	case "ctrl+u":
		m.Input.KillToStart()
	case "ctrl+k":
		m.Input.KillToEnd()
	case "ctrl+z":
		m.Input.Undo()
	case "ctrl+shift+z", "ctrl+y":
		m.Input.Redo()
	case "ctrl+w", "alt+backspace":
		m.Input.BackspaceWord()
	case "alt+left", "alt+b":
		m.Input.MoveWordLeft()
	case "alt+right", "alt+f":
		m.Input.MoveWordRight()
	case "backspace":
		m.Input.Backspace()
	case "delete":
		m.Input.DeleteForward()
	case "up":
		if m.Input.History != nil {
			if prev, ok := m.Input.History.Prev(m.Input.Value()); ok {
				m.Input.SetValue(prev)
			}
		}
	case "down":
		if m.Input.History != nil {
			if next, ok := m.Input.History.Next(); ok {
				m.Input.SetValue(next)
			}
		}
	default:
		if len(msg.Text) > 0 {
			m.Input.InsertText(msg.Text, false)
		}
	}

	m.refreshInputCompletions()
	return m, nil
}

func (m *Model) handleModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	mod := m.Modal

	switch mod.Kind {
	case ModalHelp:
		if key == "esc" || key == "?" || key == "enter" || key == "q" {
			m.Modal = nil
		}
		return m, nil

	case ModalWait:
		switch key {
		case "ctrl+o":
			mod.WaitExpand = !mod.WaitExpand
		case "esc":
			m.Modal = nil
		}
		return m, nil

	case ModalConfirm:
		switch key {
		case "left", "right", "tab":
			mod.YesFocused = !mod.YesFocused
		case "y", "Y":
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalConfirm, ID: mod.ID, Confirmed: true})
			}
		case "n", "N", "esc":
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalConfirm, ID: mod.ID, Confirmed: false})
			}
		case "enter":
			yes := mod.YesFocused
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalConfirm, ID: mod.ID, Confirmed: yes})
			}
		}
		return m, nil

	case ModalAsk, ModalSecret:
		switch key {
		case "esc":
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: mod.Kind, ID: mod.ID, Confirmed: false})
			}
		case "enter":
			txt := mod.Input
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: mod.Kind, ID: mod.ID, Confirmed: true, Text: txt})
			}
		case "backspace":
			r := []rune(mod.Input)
			if len(r) > 0 {
				mod.Input = string(r[:len(r)-1])
			}
		default:
			if len(msg.Text) > 0 {
				mod.Input += msg.Text
			}
		}
		return m, nil

	case ModalSelect:
		if mod.CustomMode {
			switch key {
			case "esc", "tab":
				mod.CustomMode = false
			case "enter":
				txt := strings.TrimSpace(mod.Input)
				m.Modal = nil
				if mod.OnDone != nil && txt != "" {
					mod.OnDone(ModalAction{Kind: ModalSelect, ID: mod.ID, Confirmed: true, Text: txt})
				}
			case "backspace":
				r := []rune(mod.Input)
				if len(r) > 0 {
					mod.Input = string(r[:len(r)-1])
				}
			default:
				if len(msg.Text) > 0 {
					mod.Input += msg.Text
				}
			}
			return m, nil
		}
		if mod.AllowCustom && key == "tab" {
			mod.CustomMode = true
			return m, nil
		}
		if _, isExtra := mod.ExtraKeys[key]; isExtra && (!mod.Filterable || len(key) > 1) {
			var optPtr *SelectOption
			if len(mod.Filtered) > 0 && mod.Cursor >= 0 && mod.Cursor < len(mod.Filtered) && !mod.Filtered[mod.Cursor].Header {
				opt := mod.Filtered[mod.Cursor]
				optPtr = &opt
			}
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalSelect, ID: mod.ID, Confirmed: true, Option: optPtr, Extra: key})
			}
			if m.Modal != nil && m.Modal.Kind == ModalWait {
				return m, m.scheduleTick()
			}
			return m, nil
		}
		switch key {
		case "esc":
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalSelect, ID: mod.ID, Confirmed: false})
			}
		case "up", "ctrl+p":
			mod.MoveCursor(-1)
		case "down", "ctrl+n":
			mod.MoveCursor(1)
		case "enter":
			if len(mod.Filtered) == 0 || mod.Cursor < 0 || mod.Cursor >= len(mod.Filtered) || mod.Filtered[mod.Cursor].Header {
				return m, nil
			}
			opt := mod.Filtered[mod.Cursor]
			m.Modal = nil
			if mod.OnDone != nil {
				mod.OnDone(ModalAction{Kind: ModalSelect, ID: mod.ID, Confirmed: true, Option: &opt})
			}
		case "backspace":
			if mod.Filterable {
				r := []rune(mod.Filter)
				if len(r) > 0 {
					mod.Filter = string(r[:len(r)-1])
					mod.ApplyFilter()
				}
			}
		default:
			if mod.Filterable && len(msg.Text) > 0 {
				mod.Filter += msg.Text
				mod.ApplyFilter()
			}
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) handleSubmit() (tea.Model, tea.Cmd) {
	text, imgs := m.Input.Expand()
	rawTrim := strings.TrimSpace(m.Input.Value())
	if rawTrim == "" && len(imgs) == 0 {
		return m, nil
	}
	if m.Input.History != nil && rawTrim != "" {
		m.Input.History.Push(rawTrim)
	}
	m.Input.Clear()

	// ! / !! shell escape
	if strings.HasPrefix(strings.TrimLeftFunc(rawTrim, unicode.IsSpace), "!") {
		trim := strings.TrimLeftFunc(rawTrim, unicode.IsSpace)
		share := true
		cmdText := strings.TrimSpace(strings.TrimPrefix(trim, "!"))
		if strings.HasPrefix(trim, "!!") {
			share = false
			cmdText = strings.TrimSpace(strings.TrimPrefix(trim, "!!"))
		}
		if cmdText == "" {
			return m, nil
		}
		return m, m.runUserShell(cmdText, share)
	}

	// Slash command (leading whitespace is ignored, as for the shell escape above, so a
	// stray space or newline in front of /quit still runs the command instead of prompting).
	if trimmed := strings.TrimLeftFunc(text, unicode.IsSpace); strings.HasPrefix(trimmed, "/") {
		return m, m.handleSlashCommand(trimmed)
	}

	return m, m.submitMessage(text, imgs)
}

func (m *Model) runUserShell(cmdText string, share bool) tea.Cmd {
	m.Modal = NewWaitModal("shell_wait", "Running shell command", cmdText)
	argv := m.Agent.Shell.CommandArgs(cmdText)
	return func() tea.Msg {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = m.CWD
		pr, _ := cmd.StdoutPipe()
		cmd.Stderr = cmd.Stdout
		var outBuf strings.Builder
		if err := cmd.Start(); err == nil && pr != nil {
			sc := bufio.NewScanner(pr)
			for sc.Scan() {
				line := sc.Text()
				outBuf.WriteString(line + "\n")
				if m.program != nil {
					m.program.Send(waitOutputMsg{Text: line})
				}
			}
			waitErr := cmd.Wait()
			exit := 0
			if waitErr != nil {
				exit = 1
				if ee, ok := waitErr.(*exec.ExitError); ok {
					exit = ee.ExitCode()
				}
			}
			return shellDoneMsg{Command: cmdText, Output: outBuf.String(), Exit: exit, Share: share}
		}
		rawOut, err := cmd.CombinedOutput()
		exit := 0
		if err != nil {
			exit = 1
			if ee, ok := err.(*exec.ExitError); ok {
				exit = ee.ExitCode()
			}
		}
		return shellDoneMsg{Command: cmdText, Output: string(rawOut), Exit: exit, Share: share}
	}
}

func (m *Model) submitMessage(text string, imgs []PlaceholderToken) tea.Cmd {
	var dataParts []map[string]any
	for _, im := range imgs {
		if len(im.Image) == 0 || im.MIME == "" {
			continue
		}
		b64 := base64.StdEncoding.EncodeToString(im.Image)
		dataParts = append(dataParts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + im.MIME + ";base64," + b64,
			},
		})
	}
	if text == "" && len(dataParts) > 0 {
		text = "(see the image)"
	}

	if m.Busy {
		if m.BusyMode == "steer" {
			return m.steerMessage(text, dataParts)
		}
		return m.queuePrompt(text, dataParts)
	}

	return m.startTurn(text, dataParts)
}

// withImageMarker notes how many images ride along with a prompt. External backends do
// not echo attachments in their session history, so the band is the only record.
func withImageMarker(text string, n int) string {
	if n <= 0 {
		return text
	}
	label := "[image]"
	if n > 1 {
		label = fmt.Sprintf("[%d images]", n)
	}
	if strings.TrimSpace(text) == "" {
		return label
	}
	return text + " " + label
}

// imagePartsFromWire converts the OpenAI-shaped content parts built by submitMessage
// into backend image parts, so external backends can forward the same attachments.
func imagePartsFromWire(dataParts []map[string]any) []backend.ImagePart {
	var out []backend.ImagePart
	for i, part := range dataParts {
		iu, _ := part["image_url"].(map[string]any)
		if iu == nil {
			continue
		}
		url, _ := iu["url"].(string)
		const prefix = "data:"
		if !strings.HasPrefix(url, prefix) {
			continue
		}
		rest := url[len(prefix):]
		mime, b64, found := strings.Cut(rest, ";base64,")
		if !found || mime == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			continue
		}
		out = append(out, backend.ImagePart{
			Name: fmt.Sprintf("image-%d", i+1),
			MIME: mime,
			Data: raw,
		})
	}
	return out
}

// takeContextPrefix returns the <context> block for the first native turn of a fresh
// session (environment, AGENTS.md, skills, MCP note, the block headless, controller
// and ACP prepend) and clears the pending flag. It returns "" thereafter.
func (m *Model) takeContextPrefix() string {
	if !m.ctxPending {
		return ""
	}
	m.ctxPending = false
	trusted := m.Agent.Cfg["project_instructions"] != false
	return session.ContextBlock(m.CWD, trusted, nil, m.Agent.Shell)
}
func (m *Model) startTurn(text string, dataParts []map[string]any) tea.Cmd {
	if m.Backend != nil {
		m.Busy = true
		m.TurnStart = time.Now()
		m.Activity = "Thinking"
		m.lastTermState = tea.ProgramStateWorking
		m.TurnCount++
		m.Doc.AppendUserBand(withImageMarker(text, len(dataParts)), m.TurnCount)
		m.followBottom()
		b := m.Backend
		return tea.Batch(
			m.scheduleTick(),
			func() tea.Msg {
				if err := b.Submit(context.Background(), backend.TurnRequest{Text: text, Images: imagePartsFromWire(dataParts)}); err != nil {
					return turnDoneMsg{Status: "error", Summary: err.Error(), Err: err, Dur: time.Since(m.TurnStart)}
				}
				return nil
			},
		)
	}

	if prob := session.CredentialsProblem(m.Agent.Cfg); prob != "" {
		m.Doc.AppendNotice(prob+" Run /login to sign in.", false)
		m.followBottom()
		return nil
	}

	m.Busy = true
	m.TurnStart = time.Now()
	m.Activity = "Thinking"
	m.lastTermState = tea.ProgramStateWorking
	m.TurnCount++
	m.Doc.AppendUserBand(text, m.TurnCount)
	m.followBottom()

	prefix := m.takeContextPrefix()
	cmds := []tea.Cmd{
		m.scheduleTick(),
		func() tea.Msg {
			start := time.Now()
			status, summary, err := m.Agent.SubmitWithPrefix(context.Background(), prefix, text, dataParts, true, nil)
			return turnDoneMsg{
				Status:  status,
				Summary: summary,
				Err:     err,
				Dur:     time.Since(start),
			}
		},
	}
	if !m.titleRequested && m.SessionTitle == "" && session.AutoTitles() && strings.TrimSpace(text) != "" {
		m.titleRequested = true
		ag := m.Agent
		sessDir := m.SessDir
		prompt := text
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			title, err := ag.GenerateSessionTitle(ctx, prompt)
			if err != nil || title == "" {
				title = fhruntime.FallbackSessionTitle(prompt)
			}
			if title == "" {
				return nil
			}
			return sessionTitledMsg{SessDir: sessDir, Title: title}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) queuePrompt(text string, dataParts []map[string]any) tea.Cmd {
	m.QueuedPrompts = append(m.QueuedPrompts, queuedPrompt{Text: text, Images: dataParts})
	m.followBottom()
	// The queued panel above the composer already shows the message; no toast needed.
	return nil
}

// consumePendingSteer removes text from the locally-displayed steered queue and
// reports whether it was already shown as a user band on submit.
func (m *Model) consumePendingSteer(text string) bool {
	for i, p := range m.pendingSteer {
		if p == text {
			m.pendingSteer = append(m.pendingSteer[:i], m.pendingSteer[i+1:]...)
			return true
		}
	}
	return false
}

func (m *Model) steerMessage(text string, dataParts []map[string]any) tea.Cmd {
	// Show the steered prompt immediately instead of waiting for the model loop to
	// deliver it; consumePendingSteer suppresses the duplicate band on the event.
	m.pendingSteer = append(m.pendingSteer, text)
	m.TurnCount++
	m.Doc.AppendUserBand(withImageMarker(text, len(dataParts)), m.TurnCount)
	m.followBottom()
	if m.Backend != nil {
		b := m.Backend
		go func() { _ = b.Submit(context.Background(), backend.TurnRequest{Text: text, Images: imagePartsFromWire(dataParts), Delivery: "steer"}) }()
		return m.showToast("Steering: "+truncateLabel(text, 40), true, 2*time.Second)
	}
	m.Agent.QueueMessage(text, dataParts)
	return m.showToast("Steering: "+truncateLabel(text, 40), true, 2*time.Second)
}

func (m *Model) setBusyMode(mode, source string) tea.Cmd {
	m.BusyMode = normalizeBusyMode(mode)
	_ = session.SaveSetting("busy_submit_mode", m.BusyMode)
	session.SaveSessionSetting(m.Agent.Cfg, "busy_submit_mode", m.BusyMode)
	msg := "Busy mode: queue"
	if m.BusyMode == "steer" {
		msg = "Busy mode: steer"
	}
	if source != "" {
		msg += " (" + source + ")"
	}
	return m.showToast(msg, true, 2*time.Second)
}

func (m *Model) toggleBusyMode() tea.Cmd {
	if m.BusyMode == "steer" {
		return m.setBusyMode("queue", "Alt+S")
	}
	return m.setBusyMode("steer", "Alt+S")
}

func (m *Model) setPlanMode(on bool, source string) tea.Cmd {
	if m.Backend != nil && !m.backendCaps().SupportsPlanMode {
		m.backendFeatureNotice("Plan mode")
		return nil
	}
	m.PlanMode = on
	if m.Backend != nil {
		b := m.Backend
		go func() { _ = b.SetPlanMode(context.Background(), on) }()
	} else {
		m.Agent.SetPlanMode(on)
		_ = m.Agent.SaveConfig()
	}
	msg := "Mode: Build"
	if on {
		msg = "Mode: Plan (read-only)"
	}
	if source != "" {
		msg += " (" + source + ")"
	}
	return m.showToast(msg, true, 2*time.Second)
}

func (m *Model) togglePlanMode() tea.Cmd {
	return m.setPlanMode(!m.PlanMode, "Shift+Tab")
}

func (m *Model) acquireTUILock(sessDir string) {
	m.releaseTUILock()
	if strings.TrimSpace(sessDir) == "" {
		return
	}
	if l, err := platform.LockFile(session.TUILockPath(sessDir), false, true); err == nil {
		m.tuiLock = l
	}
}

func (m *Model) releaseTUILock() {
	if m.tuiLock != nil {
		_ = m.tuiLock.Unlock()
		m.tuiLock = nil
	}
}

func (m *Model) activeSessionID() string {
	if m.Backend != nil {
		if sid := m.Backend.SessionID(); sid != "" {
			return sid
		}
	}
	sid := filepath.Base(m.SessDir)
	if sid == "." || sid == string(filepath.Separator) {
		return ""
	}
	return sid
}

func (m *Model) termTitle() string {
	base := "nowt"
	if m.PlanMode {
		base = "nowt (plan)"
	}
	prefix := ""
	switch {
	case m.waitingForInput():
		prefix = "❓ "
	case m.Busy:
		prefix = "⏳ "
	}
	base = prefix + base
	if sid := m.activeSessionID(); sid != "" {
		base += " · " + sid
	}
	if m.SessionTitle != "" {
		base += " — " + truncateLabel(m.SessionTitle, 36)
	}
	return base
}

// waitingForInput reports whether a modal is asking the user something (permission
// prompt, question or form), so status and title can show the blocked state.
func (m *Model) waitingForInput() bool {
	if m.Modal == nil || m.quitting {
		return false
	}
	switch m.Modal.Kind {
	case ModalAsk, ModalSecret, ModalConfirm, ModalSelect:
		return true
	}
	return false
}

// blockedKind maps the open modal to the OSC 7501 blocked kind.
func (m *Model) blockedKind() tea.ProgramStatusKind {
	if m.Modal == nil {
		return ""
	}
	if m.Modal.ID == "permission" {
		return tea.ProgramStatusKindPermission
	}
	switch m.Modal.Kind {
	case ModalAsk, ModalSecret:
		return tea.ProgramStatusKindQuestion
	case ModalConfirm, ModalSelect:
		return tea.ProgramStatusKindQuestion
	}
	return ""
}

func (m *Model) termProgramStatus() *tea.ProgramStatus {
	st := m.lastTermState
	if st == "" {
		st = tea.ProgramStateIdle
	}
	msg := ""
	if m.quitting {
		if st == tea.ProgramStateWorking || st == tea.ProgramStateBlocked {
			st = tea.ProgramStateIdle
		}
	} else if kind := m.blockedKind(); kind != "" {
		if m.Modal != nil && m.Modal.Title != "" {
			msg = m.Modal.Title
		}
		return &tea.ProgramStatus{
			State:   tea.ProgramStateBlocked,
			App:     "nowt",
			Kind:    kind,
			Title:   m.termTitle(),
			Message: msg,
		}
	} else if m.Busy {
		st = tea.ProgramStateWorking
		msg = m.Activity
	}
	return &tea.ProgramStatus{
		State:   st,
		App:     "nowt",
		Title:   m.termTitle(),
		Message: msg,
	}
}

func (m *Model) View() tea.View {
	var content string
	if !m.quitting {
		p := m.Palette
		bannerLines, compLines, activityLines, footerLine, vpH := m.layoutChrome()

		docLines := m.Doc.Lines()
		if streamLines := m.renderedStreamLines(); len(streamLines) > 0 {
			docLines = append([]string(nil), docLines...)
			docLines = append(docLines, streamLines...)
		}
		scroll := m.effectiveScroll(vpH, len(docLines))

		var matchSet map[int]bool
		if m.SearchMode {
			matchSet = m.Doc.MatchSet()
		}
		viewLines := make([]string, vpH)
		for i := 0; i < vpH; i++ {
			idx := scroll + i
			if idx < len(docLines) {
				ln := docLines[idx]

				if matchSet != nil && matchSet[idx] {
					ln = StyleFGBold(p.Warn).Render("▸") + " " + ln
				}
				viewLines[i] = ln
			} else {
				viewLines[i] = ""
			}
		}

		all := make([]string, 0, len(bannerLines)+vpH+len(activityLines)+len(compLines)+1)
		all = append(all, bannerLines...)
		all = append(all, viewLines...)
		all = append(all, activityLines...)
		all = append(all, compLines...)
		all = append(all, footerLine)
		for i, ln := range all {
			if IsGraphicsLine(ln) {
				all[i] = ln
				continue
			}
			ln = strings.ReplaceAll(ln, "\n", " ")
			if m.Width > 0 {
				ln = xansi.Truncate(ln, m.Width, "")
			}
			all[i] = ln
		}
		if m.HasSelection {
			plainRows := m.screenPlainRows(docLines, len(bannerLines), vpH, scroll, activityLines, compLines, footerLine)
			for i := len(bannerLines); i < len(all) && i < len(plainRows); i++ {
				if hl, ok := highlightStyledSelection(all[i], plainRows[i], i, m.DragStartY, m.DragStartX, m.DragEndY, m.DragEndX, p); ok {
					all[i] = hl
				}
			}
		}
		if m.Modal != nil {
			content = m.Modal.RenderOver(all, m.Width, m.Height, m.Palette)
		} else {
			content = strings.Join(all, "\n")
		}
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.WindowTitle = m.termTitle()
	v.ProgramStatus = m.termProgramStatus()
	if m.MouseEnabled {
		v.MouseMode = tea.MouseModeCellMotion
	} else {
		v.MouseMode = tea.MouseModeNone
	}
	return v
}

func (m *Model) renderActivity() []string {
	p := m.Palette
	if m.Slam != nil && !m.Slam.Done(time.Now()) {
		return m.Slam.StageLines(m.Width, p, maxInt(8, m.Width-52), maxInt(12, BarWidth(m.Width, m.BarKind)), time.Now(), m.BarKind)
	}
	var left string
	if m.Busy {
		secs := float64(time.Since(m.TurnStart).Seconds())
		phase := 0.5 - 0.5*cosWave(secs, BreathSecs)
		dotCol := Tint(p.Dim, p.Accent, 0.25+0.75*phase, 0)
		label := m.Activity
		if label == "" {
			label = "Working"
		}
		if m.RetryReason != "" {
			dotCol = p.Warn
			rem := time.Until(m.RetryUntil).Round(time.Second)
			if rem < 0 {
				rem = 0
			}
			label = fmt.Sprintf("Retrying in %s (%s)", rem, m.RetryReason)
		}
		turnPart := ""
		if m.TurnCount > 0 {
			turnPart = fmt.Sprintf("turn %d · ", m.TurnCount)
		}
		el := FormatDuration(time.Since(m.TurnStart))
		qPart := ""
		if len(m.QueuedPrompts) > 0 {
			qPart = fmt.Sprintf(" · %d queued", len(m.QueuedPrompts))
		}
		left = " " + StyleFGBold(dotCol).Render("●") + " " + StyleFG(p.Text).Render(label) + StyleFG(p.Dim).Render(fmt.Sprintf(" · %s%s%s · Esc to stop", turnPart, el, qPart))
	} else if len(m.QueuedPrompts) > 0 {
		left = " " + StyleFGBold(p.Code).Render("☰") + " " + StyleFG(p.Text).Render(fmt.Sprintf("%d queued", len(m.QueuedPrompts))) + StyleFG(p.Dim).Render(fmt.Sprintf(" (%s) · /queue clear", truncateLabel(m.QueuedPrompts[0].Text, 36)))
	}

	var right string
	if !m.Follow {
		pillText := " ↓ Follow (ctrl+end) "
		if m.Busy {
			pillText = " ↓ New output (ctrl+end) "
		}
		right = lipgloss.NewStyle().Background(lipgloss.Color(p.Band)).Foreground(lipgloss.Color(p.Code)).Render(pillText) + " "
	}

	if left == "" && right == "" {
		return nil
	}
	if left == "" {
		gap := m.Width - lipgloss.Width(right)
		if gap < 0 {
			gap = 0
		}
		return []string{strings.Repeat(" ", gap) + right}
	}
	if right == "" {
		return []string{left}
	}
	gap := m.Width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		maxLeft := m.Width - lipgloss.Width(right) - 1
		if maxLeft < 8 {
			return []string{right}
		}
		left = xansi.Truncate(left, maxLeft, "…")
		gap = m.Width - lipgloss.Width(left) - lipgloss.Width(right)
		if gap < 1 {
			gap = 1
		}
	}
	return []string{left + strings.Repeat(" ", gap) + right}
}

func cosWave(secs, period float64) float64 {
	if period <= 0 {
		return 1
	}
	rad := 2 * 3.141592653589793 * (secs / period)
	// fast Taylor-free math.Cos alternative via standard cos? Let's keep clean:
	_ = rad
	x := (secs / period) - float64(int(secs/period))
	if x < 0.5 {
		return 1 - 4*x
	}
	return -1 + 4*(x-0.5)
}

func readGitBranch(cwd string) string {
	root := session.GitRoot(cwd)
	if root == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(root, ".git", "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(raw))
	const refPrefix = "ref: refs/heads/"
	if strings.HasPrefix(head, refPrefix) {
		return strings.TrimPrefix(head, refPrefix)
	}
	if len(head) >= 7 {
		return head[:7]
	}
	return ""
}

func (m *Model) resolveModelDisplay(cfg map[string]any) (niceModel, provName string) {
	proto := fhruntime.CfgString(cfg, "provider", "")
	apiBase := fhruntime.CfgString(cfg, "api_base", "")
	envVar := fhruntime.CfgString(cfg, "api_key_env", "")
	rawModel := fhruntime.CfgString(cfg, "model", "")
	key := proto + "|" + apiBase + "|" + envVar + "|" + rawModel
	if key == m.cachedMetaKey && m.cachedNiceModel != "" {
		return m.cachedNiceModel, m.cachedProvName
	}

	pid, pname := inferProviderMeta(proto, apiBase, envVar)
	nice := ""
	if cat, err := models.LoadCatalog(models.CatalogPath()); err == nil && cat != nil {
		if pc, entry := models.FindModel(cat, pid, rawModel); entry != nil {
			if entry.Name != "" {
				nice = entry.Name
			}
			if pc != nil && pc.Name != "" {
				pname = pc.Name
			}
		} else if pc := cat.Providers[pid]; pc != nil && pc.Name != "" {
			pname = pc.Name
		}
	}
	if nice == "" {
		nice = models.FriendlyModelName(rawModel)
	}
	if nice == "" {
		nice = rawModel
	}
	m.cachedMetaKey = key
	m.cachedNiceModel = nice
	m.cachedProvName = pname
	return nice, pname
}

// backendModeLabel is the agent-loop mode shown in the composer meta row and clickable
// to switch backends: "OpenCode" when an OpenCode server is attached, else "FreeHand".
func (m *Model) backendModeLabel() string {
	if m.Backend != nil {
		return "OpenCode"
	}
	return "FreeHand"
}
func (m *Model) composerMeta(cfg map[string]any) ComposerMeta {
	niceModel, provName := m.resolveModelDisplay(cfg)
	eff := fhruntime.CfgString(cfg, "reasoning_effort", "")
	if m.Backend != nil {
		_, bProvName, bModelID, bModelName, bEff := m.Backend.ModelDisplay()
		if bModelName != "" {
			niceModel = models.FriendlyModelName(bModelName)
		} else if bModelID != "" {
			niceModel = models.FriendlyModelName(bModelID)
		}
		if bProvName != "" {
			provName = bProvName
		}
		if bEff != "" {
			eff = bEff
		}
	}
	mode := "Do"
	if m.Input.IsShellInput() {
		mode = "Shell"
	} else if m.PlanMode {
		mode = "Plan"
	}
	var extras []string
	if m.BusyMode != "" {
		extras = append(extras, m.BusyMode)
	}
	if len(m.QueuedPrompts) > 0 {
		extras = append(extras, fmt.Sprintf("%d queued", len(m.QueuedPrompts)))
	}
	// Backend/agent-loop mode sits after the busy-mode hints: "FreeHand" for the
	// native one-shell-tool loop, "OpenCode" when driving an OpenCode server.
	extras = append(extras, m.backendModeLabel())
	if m.Input.ViEnabled {
		extras = append(extras, "vi:"+m.Input.ViMode)
	}
	if m.CopyToast != "" && time.Now().Before(m.CopyToastUntil) {
		extras = append(extras, m.CopyToast)
	}
	return ComposerMeta{
		Mode:     mode,
		Model:    niceModel,
		Provider: provName,
		Effort:   eff,
		Extra:    strings.Join(extras, " · "),
	}
}

func (m *Model) turnCloseSummary() string {
	cfg := m.Agent.CfgSnapshot()
	model := fhruntime.CfgString(cfg, "model", "")
	if m.Backend != nil {
		if _, _, bModelID, _, _ := m.Backend.ModelDisplay(); bModelID != "" {
			model = bModelID
		}
		used := float64(m.BackendUsage.InputTokens + m.BackendUsage.CachedTokens)
		win := float64(m.BackendUsage.ContextWindow)
		if win <= 0 {
			win = float64(m.contextWindowFor(cfg, model))
		}
		var parts []string
		if used > 0 {
			pct := 0.0
			if win > 0 {
				pct = (used / win) * 100
			}
			parts = append(parts, fmt.Sprintf("%s (%.0f%%)", formatCompactTokens(used), pct))
		}
		if cost := m.BackendUsage.CostUSD; cost > 0 {
			if cost < 0.01 {
				parts = append(parts, fmt.Sprintf("$%.4f", cost))
			} else {
				parts = append(parts, fmt.Sprintf("$%.2f", cost))
			}
		}
		return strings.Join(parts, " · ")
	}
	meta := m.Agent.MetaSnapshot()
	used := jsonFloat(meta["last_context_tokens"])
	win := float64(m.contextWindowFor(cfg, model))
	var parts []string
	if used > 0 {
		pct := 0.0
		if win > 0 {
			pct = (used / win) * 100
		}
		parts = append(parts, fmt.Sprintf("%s (%.0f%%)", formatCompactTokens(used), pct))
	}
	if known, ok := meta["cost_known"].(bool); !ok || known {
		if cost := jsonFloat(meta["cost_usd"]); cost > 0 {
			if cost < 0.01 {
				parts = append(parts, fmt.Sprintf("$%.4f", cost))
			} else {
				parts = append(parts, fmt.Sprintf("$%.2f", cost))
			}
		}
	}
	return strings.Join(parts, " · ")
}

func formatCompactTokens(n float64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", n/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", n/1_000)
	}
	return fmt.Sprintf("%.0f", n)
}

func (m *Model) openDirInExplorer(dir string) tea.Cmd {
	opener := m.openDirFunc
	if opener == nil {
		opener = func(d string) error {
			switch runtime.GOOS {
			case "windows":
				return exec.Command("explorer.exe", d).Start()
			case "darwin":
				return exec.Command("open", d).Start()
			default:
				return exec.Command("xdg-open", d).Start()
			}
		}
	}
	if err := opener(dir); err != nil {
		return m.showToast("Failed to open folder: "+err.Error(), false, 2200*time.Millisecond)
	}
	msg := "Opened folder"
	if runtime.GOOS == "windows" {
		msg = "Opened in Explorer"
	}
	return m.showToast(msg, true, 1800*time.Millisecond)
}

func (m *Model) renderFooter() string {
	p := m.Palette
	cfg := m.Agent.CfgSnapshot()
	model := fhruntime.CfgString(cfg, "model", "")
	used := jsonFloat(m.Agent.MetaValue("last_context_tokens"))
	win := float64(m.contextWindowFor(cfg, model))
	if m.Backend != nil {
		used = float64(m.BackendUsage.InputTokens + m.BackendUsage.CachedTokens)
		if m.BackendUsage.ContextWindow > 0 {
			win = float64(m.BackendUsage.ContextWindow)
		}
	}
	pct := 0.0
	if win > 0 {
		pct = (used / win) * 100
	}

	ctxPart := fmt.Sprintf("%.0f%%", pct)
	if used > 0 {
		ctxPart = fmt.Sprintf("%s (%.0f%%)", formatCompactTokens(used), pct)
	}
	backendPart := ""
	if m.Backend != nil {
		name := m.BackendName
		if name == "" {
			name = m.Backend.Name()
		}
		if !strings.EqualFold(name, "native") {
			backendPart = StyleFG(p.Warn).Render(name) + StyleFG(p.Dim).Render("  ")
		}
	}

	// Footer right-hand hints: "ctrl+p commands · ? help". Each hint is clickable; record
	// its screen span relative to the right-aligned block (m.Width - rw).
	cmdKey := "ctrl+p"
	cmdLabel := " commands"
	helpKey := "?"
	helpLabel := " help "
	right := backendPart + StyleFG(p.Dim).Render(ctxPart+"  ") +
		StyleFG(p.Text).Render(cmdKey) + StyleFG(p.Dim).Render(cmdLabel+" · ") +
		StyleFG(p.Text).Render(helpKey) + StyleFG(p.Dim).Render(helpLabel)

	rw := lipgloss.Width(right)
	m.footerCmdStart, m.footerCmdEnd, m.footerHelpStart, m.footerHelpEnd = 0, 0, 0, 0
	if rightStart := m.Width - rw; rightStart >= 0 {
		prefix := lipgloss.Width(backendPart) + lipgloss.Width(ctxPart) + 2 // ctxPart + "  "
		cmdStart := rightStart + prefix
		m.footerCmdStart = cmdStart
		m.footerCmdEnd = cmdStart + len(cmdKey) + len(cmdLabel)
		helpStart := m.footerCmdEnd + 3 // " · "
		m.footerHelpStart = helpStart
		m.footerHelpEnd = helpStart + len(helpKey) + len(helpLabel) - 1 // drop trailing space
	}
	cwdLabel := m.CWD
	if m.gitBranch != "" {
		cwdLabel += ":" + m.gitBranch
	}

	m.footerSessStart = 0
	m.footerSessEnd = 0
	sessID := m.activeSessionID()
	if sessID != "" {
		mid := StyleFG(p.Code).Render(sessID)
		mw := lipgloss.Width(mid)
		if m.Width >= 14+mw+4+rw {
			midStart := (m.Width - mw) / 2
			maxLeft := midStart - 2
			if limit := m.Width - rw - mw - 4; maxLeft > limit {
				maxLeft = limit
			}
			left := " " + StyleFG(p.Dim).Render(truncateLabel(cwdLabel, maxLeft))
			lw := lipgloss.Width(left)
			m.footerCWDStart = 1
			m.footerCWDEnd = lw
			gap1 := midStart - lw
			gap2 := (m.Width - rw) - (midStart + mw)
			if gap1 >= 1 && gap2 >= 1 {
				m.footerSessStart = midStart
				m.footerSessEnd = midStart + mw
				return left + strings.Repeat(" ", gap1) + mid + strings.Repeat(" ", gap2) + right
			}
		}
	}

	maxLeft := m.Width - rw - 3
	if maxLeft < 8 {
		maxLeft = 8
	}
	left := " " + StyleFG(p.Dim).Render(truncateLabel(cwdLabel, maxLeft))
	lw := lipgloss.Width(left)
	m.footerCWDStart = 1
	m.footerCWDEnd = lw
	gap := m.Width - lw - rw
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *Model) renderUpdateBanner() []string {
	if m.UpdateInfo == nil || !m.UpdateInfo.Available {
		return nil
	}
	p := m.Palette
	bg := lipgloss.Color(p.Band)
	bar := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(p.Warn)).Render("▌")
	head := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(p.Warn)).Bold(true).Render(" Update available ")
	ver := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(p.Text)).Render("v"+m.UpdateInfo.Current+" → ") +
		lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(p.OK)).Bold(true).Render("v"+m.UpdateInfo.Latest)
	hint := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(p.Dim)).Render("  ·  run /update")
	line := bar + head + ver + hint
	if m.Width > 0 {
		if xansi.StringWidth(line) > m.Width {
			line = xansi.Truncate(line, m.Width, "")
		}
		if pad := m.Width - xansi.StringWidth(line); pad > 0 {
			line += lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", pad))
		}
	}
	return []string{line}
}

func (m *Model) layoutChrome() (bannerLines, compLines, activityLines []string, footerLine string, vpH int) {
	p := m.Palette
	bannerLines = m.renderUpdateBanner()
	cfg := m.Agent.CfgSnapshot()
	compLines = m.Input.RenderLinesWithMeta(m.Width, p, "Ask anything… (/help, @file, !shell)", !m.SearchMode, m.composerMeta(cfg))
	if m.SearchMode {
		matchNote := ""
		if line, cur, total := m.Doc.NextMatch(0); total > 0 && line >= 0 {
			matchNote = fmt.Sprintf("  (%d/%d matches)", cur, total)
		} else if m.SearchQuery != "" {
			matchNote = "  (0 matches)"
		}
		compLines = []string{
			StyleFG(p.Rule).Render(strings.Repeat("─", m.Width)),
			" " + StyleFGBold(p.Accent).Render("Search: ") + StyleFG(p.Text).Render(m.SearchQuery) + lipgloss.NewStyle().Reverse(true).Render(" ") + StyleFG(p.Dim).Render(matchNote),
			StyleFG(p.Rule).Render(strings.Repeat("─", m.Width)),
		}
	}
	// Queued-prompt panel sits above the composer rule (----) when queue mode is busy.
	m.queuePanelRows = m.renderQueuePanel()
	if len(m.queuePanelRows) > 0 {
		compLines = append(append([]string(nil), m.queuePanelRows...), compLines...)
	}
	footerLine = m.renderFooter()
	activityLines = m.renderActivity()
	reserved := len(bannerLines) + len(compLines) + 1 + len(activityLines)
	vpH = m.Height - reserved
	if vpH < 3 {
		vpH = 3
	}
	return bannerLines, compLines, activityLines, footerLine, vpH
}

func (m *Model) effectiveScroll(vpH, totalLines int) int {
	maxScroll := totalLines - vpH
	if maxScroll < 0 {
		maxScroll = 0
	}
	scroll := m.ScrollY
	if m.Follow || scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	return scroll
}

func (m *Model) viewportHeight() int {
	_, _, _, _, vpH := m.layoutChrome()
	return vpH
}

func (m *Model) scrollBy(delta int) {
	vpH := m.viewportHeight()
	maxScroll := m.Doc.LineCount() - vpH
	if maxScroll < 0 {
		maxScroll = 0
	}
	m.ScrollY += delta
	if m.ScrollY < 0 {
		m.ScrollY = 0
	}
	if m.ScrollY >= maxScroll {
		m.ScrollY = maxScroll
		m.Follow = true
	} else {
		m.Follow = false
	}
}

func (m *Model) scrollToLine(line int) {
	vpH := m.viewportHeight()
	maxScroll := m.Doc.LineCount() - vpH
	if maxScroll < 0 {
		maxScroll = 0
	}
	if line < 0 {
		line = 0
	}
	if line > maxScroll {
		line = maxScroll
	}
	m.ScrollY = line
	m.Follow = line >= maxScroll
}

func (m *Model) followBottom() {
	m.Follow = true
	m.clampScroll()
}

func (m *Model) clampScroll() {
	vpH := m.viewportHeight()
	maxScroll := m.Doc.LineCount() - vpH
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.Follow || m.ScrollY > maxScroll {
		m.ScrollY = maxScroll
	}
	if m.ScrollY < 0 {
		m.ScrollY = 0
	}
}

func (m *Model) contextWindowFor(cfg map[string]any, model string) int {
	if def := fhruntime.CfgInt(cfg, "context_window", 0); def > 0 {
		return def
	}
	if model != m.cachedCtxModel {
		m.cachedCtxModel = model
		m.cachedCtxWin = models.Lookup(model).ContextWindow
	}
	if m.cachedCtxWin > 0 {
		return m.cachedCtxWin
	}
	return 200000
}

func contextWindowFor(cfg map[string]any, model string) int {
	if def := fhruntime.CfgInt(cfg, "context_window", 0); def > 0 {
		return def
	}
	if info := models.Lookup(model); info.ContextWindow > 0 {
		return info.ContextWindow
	}
	return 200000
}

func jsonFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}

func (m *Model) resetStreamCache() {
	m.StreamReply.Reset()
	m.streamCacheSrc = ""
	m.streamCacheW = 0
	m.streamCachePal = ""
	m.streamCacheMath = ""
	m.streamCacheLines = nil
}

func closeOpenMarkdownFence(s string) string {
	var openFence string
	for _, raw := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(raw)
		if openFence == "" {
			if strings.HasPrefix(trim, "```") {
				openFence = "```"
			} else if strings.HasPrefix(trim, "~~~") {
				openFence = "~~~"
			}
		} else if strings.HasPrefix(trim, openFence) && strings.TrimSpace(strings.TrimPrefix(trim, openFence)) == "" {
			openFence = ""
		}
	}
	if openFence != "" {
		return s + "\n" + openFence
	}
	return s
}

func (m *Model) renderedStreamLines() []string {
	raw := strings.TrimSpace(m.StreamReply.String())
	if raw == "" {
		return nil
	}
	contentW := maxInt(16, m.docWidth()-4)
	if raw == m.streamCacheSrc && contentW == m.streamCacheW && m.Palette.Name == m.streamCachePal && m.Doc.MathMode == m.streamCacheMath {
		return m.streamCacheLines
	}
	prepared := closeOpenMarkdownFence(raw)
	rendered, _ := RenderMarkdownWithMath(prepared, m.Palette, contentW, m.Doc.MathMode, m.Doc.MathRendererCmd)
	out := make([]string, 0, len(rendered))
	for _, ln := range rendered {
		if IsGraphicsLine(ln) {
			out = append(out, ln)
			continue
		}
		out = append(out, "  "+ln)
	}
	m.streamCacheSrc = raw
	m.streamCacheW = contentW
	m.streamCachePal = m.Palette.Name
	m.streamCacheMath = m.Doc.MathMode
	m.streamCacheLines = out
	return out
}

func (m *Model) syncDocWidths(reflow bool) {
	docW := m.docWidth()
	panelW := m.Width
	if panelW < 24 {
		panelW = 24
	}
	m.Input.MaxTextWidth = m.MaxLineWidth
	if reflow {
		m.Doc.ReflowWithPanel(docW, panelW)
		return
	}
	m.Doc.Width = docW
	m.Doc.PanelWidth = panelW
}

func (m *Model) docWidth() int {
	w := m.Width
	if w < 24 {
		w = 24
	}
	if m.MaxLineWidth > 0 && m.MaxLineWidth < w {
		if m.MaxLineWidth < 24 {
			return 24
		}
		return m.MaxLineWidth
	}
	return w
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

const exitScrollbackLines = 10

func writeExitSummary(out, errW io.Writer, doc *LogDocument, sessDir string) {
	if doc != nil {
		if sb := doc.ScrollbackPlain(exitScrollbackLines); strings.TrimSpace(sb) != "" {
			_, _ = fmt.Fprintln(out, sb)
		}
	}
	if strings.TrimSpace(sessDir) != "" {
		id := filepath.Base(sessDir)
		p := DarkPalette
		if doc != nil && doc.Palette.Accent != "" {
			p = doc.Palette
		}
		label := StyleFG(p.Dim)
		_, _ = fmt.Fprintf(
			errW,
			"\n%s %s\n%s %s\n%s %s\n\n",
			label.Render("Session:"), StyleFGBold(p.Accent).Render(id),
			label.Render("Path:   "), StyleFGBold(p.Text).Render(sessDir),
			label.Render("Resume: "), StyleFGBold(p.Code).Render("nowt --resume "+id),
		)
	}
}

// RunInteractive launches the full-screen Bubble Tea TUI for interactive sessions.
func RunInteractive(opts cli.RunOptions) int {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	trustedPtr := session.Trust(cwd)
	trusted := trustedPtr != nil && *trustedPtr
	if trustedPtr == nil {
		fmt.Fprintf(os.Stderr, "\nWorkspace %s is not trusted yet.\nTrusting loads repo AGENTS.md, skills, and local hooks.\nTrust this workspace? [Y/n]: ", cwd)
		var ans string
		_, _ = fmt.Scanln(&ans)
		trusted = ans == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(ans)), "y")
		_ = session.SetTrust(cwd, trusted)
	}

	var sessDir string
	if opts.HasResume {
		if opts.Resume == "" {
			sessDir = session.LatestForCWD(cwd, false)
			if sessDir == "" {
				fmt.Fprintln(os.Stderr, "No recent session found in this folder.")
				return 1
			}
		} else {
			d, rErr := session.FindByPrefix(opts.Resume)
			if rErr != nil {
				fmt.Fprintln(os.Stderr, rErr)
				return 1
			}
			sessDir = d
		}
	} else if opts.Continue {
		sessDir = session.LatestForCWD(cwd, false)
		if sessDir == "" && opts.ContinueExplicit {
			fmt.Fprintln(os.Stderr, "No recent session found in this folder.")
			return 1
		}
		if sessDir != "" && !opts.ContinueExplicit && session.IsActive(sessDir) {
			// Another Herdr/terminal pane already owns the latest session; start a fresh one cleanly.
			sessDir = ""
		}
	}

	if opts.Fork && sessDir != "" {
		newDir, fErr := session.Create(session.CreateOptions{
			CWD:         cwd,
			Interactive: true,
			Project:     trusted,
			Overrides:   opts.Overrides(),
		})
		if fErr != nil {
			fmt.Fprintln(os.Stderr, fErr)
			return 1
		}
		for _, rel := range []string{"transcript.json", "context.md", "messages.json", filepath.Join("log", "journal.jsonl"), filepath.Join(".state", "meta.json")} {
			if data, rErr := os.ReadFile(filepath.Join(sessDir, rel)); rErr == nil {
				_ = os.MkdirAll(filepath.Dir(filepath.Join(newDir, rel)), 0o700)
				_ = platform.AtomicWriteFile(filepath.Join(newDir, rel), data, 0o600)
			}
		}
		sessDir = newDir
	}

	if sessDir == "" {
		created, cErr := session.Create(session.CreateOptions{
			CWD:         cwd,
			Interactive: true,
			Project:     trusted,
			Overrides:   opts.Overrides(),
		})
		if cErr != nil {
			fmt.Fprintln(os.Stderr, cErr)
			return 1
		}
		sessDir = created
	}

	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	ag.Steerable = true
	hooks.Attach(ag, sessDir, cwd)
	if _, sErr := ag.Start(); sErr != nil {
		fmt.Fprintln(os.Stderr, sErr)
		return 1
	}
	defer ag.Cancel()

	m := NewModel(sessDir, cwd, ag)
	m.acquireTUILock(sessDir)
	defer m.releaseTUILock()
	p := tea.NewProgram(m)
	m.program = p
	ag.Observer = m.agentObserver()

	// Optionally attach external backend (e.g. OpenCode v2 HTTP + SSE server).
	settings := session.LoadSettings()
	wantBackend := opts.Backend
	if wantBackend == "" {
		if b, _ := settings["backend"].(string); strings.TrimSpace(b) != "" {
			wantBackend = strings.ToLower(strings.TrimSpace(b))
		}
	}
	if wantBackend == "opencode" || opts.OpenCodeURL != "" {
		ocURL := opts.OpenCodeURL
		if ocURL == "" {
			ocURL, _ = settings["opencode_url"].(string)
		}
		resolvedURL, dErr := backend.DiscoverOpenCodeURL(ocURL)
		if dErr != nil {
			fmt.Fprintln(os.Stderr, dErr)
			return 1
		}
		sm := backend.LoadSessionMap("")
		shortID := filepath.Base(sessDir)
		var remoteID string
		if opts.HasResume && opts.Resume != "" {
			if sid, rid, rErr := sm.ResolveShortID(opts.Resume, "opencode"); rErr == nil {
				shortID, remoteID = sid, rid
			}
		}
		oc := backend.NewOpenCodeBackend(backend.OpenCodeConfig{
			BaseURL:    resolvedURL,
			Password:   backend.DiscoverOpenCodePassword(""),
			Workdir:    cwd,
			ShortID:    shortID,
			RemoteID:   remoteID,
			SessionMap: sm,
			MintID:     func() string { return session.NewSessionID(session.SessionsDir()) },
		})
		startCtx, startCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if sErr := oc.Start(startCtx); sErr != nil {
			startCancel()
			fmt.Fprintf(os.Stderr, "Failed to connect to OpenCode backend at %s: %v\n", resolvedURL, sErr)
			return 1
		}
		startCancel()
		defer oc.Close()
		m.attachBackend(oc, resolvedURL)
		if remoteID != "" {
			if entries, title, swErr := oc.SwitchSession(context.Background(), remoteID); swErr == nil {
				m.SessionTitle = title
				m.replayBackendTimeline(entries)
			}
		}
	}

	if strings.TrimSpace(opts.FirstMessage) != "" {
		go func() {
			time.Sleep(50 * time.Millisecond)
			p.Send(submitInitialMsg{Text: opts.FirstMessage})
		}()
	}

	// A signal from outside the terminal (kill, service stop) unwinds through p.Quit so the
	// session is still reported below.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		for range sigCh {
			p.Quit()
		}
	}()
	defer signal.Stop(sigCh)

	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	if m.lastTermState == tea.ProgramStateWorking || m.Busy {
		_, _ = fmt.Fprint(os.Stdout, xansi.SetProgramStatus(xansi.ProgramStatus{
			State: xansi.ProgramStateIdle,
			App:   "nowt",
			Title: "nowt",
		}))
	}

	// Preserve the trailing conversation lines outside alt-screen and report the session clearly.
	writeExitSummary(os.Stdout, os.Stderr, m.Doc, m.SessDir)
	hooks.RunEvent("on_session_end", map[string]any{"session": filepath.Base(m.SessDir), "cwd": cwd}, cwd, false)
	return 0
}
