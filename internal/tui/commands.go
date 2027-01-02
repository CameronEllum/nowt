package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"nowt/internal/attachments"
	"nowt/internal/auth"
	"nowt/internal/connections"
	"nowt/internal/export"
	"nowt/internal/limits"
	"nowt/internal/mcp"
	"nowt/internal/models"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/snapshots"
	"nowt/internal/stats"
	"nowt/internal/usercommands"

	tea "charm.land/bubbletea/v2"
)

type SlashCommandSpec struct {
	Name        string
	Description string
	BusyOK      bool
}

var BuiltinSlashCommands = []SlashCommandSpec{
	{Name: "diff", Description: "Show uncommitted git or session diff", BusyOK: true},
	{Name: "undo", Description: "Restore files changed since last turn", BusyOK: false},
	{Name: "copy", Description: "Copy the last assistant reply", BusyOK: true},
	{Name: "fork", Description: "Fork current session into a new one", BusyOK: false},
	{Name: "context", Description: "Open transcript / context.md in $EDITOR", BusyOK: false},
	{Name: "thinking", Description: "Toggle reasoning visibility", BusyOK: true},
	{Name: "export", Description: "Export session to Markdown or HTML", BusyOK: false},
	{Name: "new", Description: "Start a fresh session in this folder", BusyOK: false},
	{Name: "resume", Description: "Switch to another session (ctrl+p pin, ctrl+a archive, ctrl+d/del delete)", BusyOK: false},
	{Name: "rename", Description: "Set or clear session title", BusyOK: false},
	{Name: "status", Description: "Show model, provider, auth, MCP, and context status", BusyOK: true},
	{Name: "config", Description: "Show config paths & YAML (or /config edit | path)", BusyOK: true},
	{Name: "model", Description: "Switch model (or fetch live catalog)", BusyOK: false},
	{Name: "effort", Description: "Set reasoning effort (low/medium/high/xhigh/max)", BusyOK: false},
	{Name: "usage", Description: "Show session + 7-day token/cost usage & limits", BusyOK: true},
	{Name: "login", Description: "Sign in via OAuth plugin or configure API key", BusyOK: false},
	{Name: "logout", Description: "Clear saved OAuth tokens or API key", BusyOK: false},
	{Name: "mcp", Description: "Inspect MCP server connection status & tools", BusyOK: false},
	{Name: "skills", Description: "List discovered skills in home & workspace", BusyOK: true},
	{Name: "theme", Description: "Switch theme: grit, moor, dark, light, or auto", BusyOK: true},
	{Name: "width", Description: "Set max conversation line width (N, off, or default)", BusyOK: true},
	{Name: "math", Description: "Configure LaTeX math mode (auto/unicode/sixel/kitty)", BusyOK: true},
	{Name: "vim", Description: "Toggle Vi composer keybindings", BusyOK: true},
	{Name: "mouse", Description: "Toggle mouse wheel & drag selection capture", BusyOK: true},
	{Name: "sound", Description: "Audio notify: on/off, 0-100 volume, style (still/settle/tap)", BusyOK: true},
	{Name: "steer", Description: "Switch busy mode to steer mid-turn (or /steer <msg>)", BusyOK: true},
	{Name: "queue", Description: "Switch busy mode to queue after turn (or clear / <msg>)", BusyOK: true},
	{Name: "plan", Description: "Enter/configure read-only Plan Mode (/plan open | path [file])", BusyOK: true},
	{Name: "build", Description: "Switch from Plan Mode back to Build Mode", BusyOK: true},
	{Name: "backend", Description: "Switch agent backend (/backend [status | native | opencode [url]])", BusyOK: true},
	{Name: "update", Description: "Check for and install the latest Nowt release (/update check | force)", BusyOK: true},
	{Name: "paste", Description: "Attach an image from the clipboard (Ctrl+V / Alt+V)", BusyOK: true},
	{Name: "rebuild", Description: "Rebuild nowt from the local source tree (renames running exe, applies on restart)", BusyOK: true},
	{Name: "help", Description: "Show keyboard shortcuts & slash commands", BusyOK: true},
	{Name: "quit", Description: "Exit Nowt", BusyOK: true},
}

var slashAliases = map[string]string{
	"exit":    "quit",
	"clear":   "new",
	"branch":  "fork",
	"session": "resume",
}

var builtinTakenNames = func() []string {
	var out []string
	for _, c := range BuiltinSlashCommands {
		out = append(out, c.Name)
	}
	for k := range slashAliases {
		out = append(out, k)
	}
	return out
}()

func ResolveSlashCommand(raw string) (name, args string, isSlash bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "/") {
		return "", "", false
	}
	s = strings.TrimPrefix(s, "/")
	idx := strings.IndexAny(s, " \t")
	if idx < 0 {
		name = strings.ToLower(s)
	} else {
		name = strings.ToLower(s[:idx])
		args = strings.TrimSpace(s[idx+1:])
	}
	if canonical, ok := slashAliases[name]; ok {
		name = canonical
	}
	return name, args, true
}

func IsSlashBusyOK(name string) bool {
	for _, c := range BuiltinSlashCommands {
		if c.Name == name {
			return c.BusyOK
		}
	}
	return false
}

func AllSlashCompletions(cwd string, project bool) []CompletionItem {
	var out []CompletionItem
	descByName := make(map[string]string, len(BuiltinSlashCommands))
	for _, c := range BuiltinSlashCommands {
		descByName[c.Name] = c.Description
		out = append(out, CompletionItem{
			Label:       "/" + c.Name,
			Description: c.Description,
			Insert:      "/" + c.Name + " ",
		})
	}
	aliasNames := make([]string, 0, len(slashAliases))
	for alias := range slashAliases {
		aliasNames = append(aliasNames, alias)
	}
	sort.Strings(aliasNames)
	for _, alias := range aliasNames {
		target := slashAliases[alias]
		desc := "→ /" + target
		if td := descByName[target]; td != "" {
			desc = fmt.Sprintf("→ /%s  %s", target, td)
		}
		out = append(out, CompletionItem{
			Label:       "/" + alias,
			Description: desc,
			Insert:      "/" + alias + " ",
		})
	}
	for _, uc := range usercommands.Available(cwd, project, builtinTakenNames) {
		out = append(out, CompletionItem{
			Label:       "/" + uc.Name,
			Description: uc.Description,
			Insert:      "/" + uc.Name + " ",
		})
	}
	return out
}

func (m *Model) handleSlashCommand(raw string) tea.Cmd {
	name, args, ok := ResolveSlashCommand(raw)
	if !ok {
		return nil
	}
	if m.Busy && !IsSlashBusyOK(name) {
		m.Doc.AppendNotice(fmt.Sprintf("/%s cannot run while the model is working (Wait or Esc to stop).", name), false)
		m.followBottom()
		return nil
	}

	// Custom user commands & skills
	trusted := m.Agent.Cfg["project_instructions"] != false
	if expanded := usercommands.Expand(m.CWD, raw, trusted, builtinTakenNames); expanded != "" {
		return m.submitMessage(expanded, nil)
	}

	switch name {
	case "quit":
		m.quitting = true
		return tea.Quit

	case "help":
		m.Modal = NewHelpModal()
		return nil

	case "backend":
		return m.handleBackendCommand(args)

	case "paste":
		if m.Input.ImageCount() >= attachments.ImagesMax {
			return m.showToast(fmt.Sprintf("Image limit reached (%d)", attachments.ImagesMax), false, 2*time.Second)
		}
		return m.clipboardImageCmd()

	case "rebuild":		if m.Backend != nil {
			m.Doc.AppendNotice("Rebuild applies to the native nowt binary; the OpenCode backend runs its own process.", false)
			m.followBottom()
			return nil
		}
		m.Doc.AppendNotice("Rebuilding nowt from source (renaming running exe)…", true)
		m.followBottom()
		return m.runRebuildCmd()

	case "update":
		sub := strings.ToLower(strings.TrimSpace(args))
		if sub != "" && sub != "check" && sub != "force" {
			m.Doc.AppendNotice("Usage: /update [check | force]", false)
			m.followBottom()
			return nil
		}
		if sub == "check" {
			m.Doc.AppendNotice("Checking for Nowt updates…", true)
		} else {
			m.Doc.AppendNotice("Checking and updating Nowt…", true)
		}
		m.followBottom()
		return m.runSelfUpdateCmd(sub == "check", sub == "force")

	case "thinking":
		m.ShowThinking = !m.ShowThinking
		_ = session.SaveSetting("show_thinking", m.ShowThinking)
		state := "hidden"
		if m.ShowThinking {
			state = "visible"
		}
		return m.showToast("Reasoning traces "+state, true, 2*time.Second)

	case "vim":
		m.Input.ViEnabled = !m.Input.ViEnabled
		m.Input.ViMode = "insert"
		_ = session.SaveSetting("vim_mode", m.Input.ViEnabled)
		state := "disabled"
		if m.Input.ViEnabled {
			state = "enabled"
		}
		return m.showToast("Vi mode "+state, true, 2*time.Second)

	case "mouse":
		m.MouseEnabled = !m.MouseEnabled
		_ = session.SaveSetting("mouse", m.MouseEnabled)
		if m.MouseEnabled {
			return m.showToast("Mouse capture enabled", true, 2*time.Second)
		}
		return m.showToast("Mouse capture disabled", true, 2*time.Second)

	case "sound":
		fields := strings.Fields(strings.ToLower(strings.TrimSpace(args)))
		if len(fields) == 0 {
			m.NotifySound = !m.NotifySound
			_ = session.SaveSetting("notify_sound", m.NotifySound)
			m.Agent.SetCfg("notify_sound", m.NotifySound)
			session.SaveSessionSetting(m.Agent.CfgSnapshot(), "notify_sound", m.NotifySound)
			if m.NotifySound {
				m.playNotifySound(true)
				return m.showToast(fmt.Sprintf("Audio: %s (%d%%)", platform.NormalizeNotifySoundStyle(m.NotifySoundStyle), normalizeSoundVolume(m.NotifySoundVolume)), true, 2*time.Second)
			}
			return m.showToast("Audio notifications disabled", true, 2*time.Second)
		}

		nextEnabled := m.NotifySound
		hasExplicitEnable := false
		nextVol := normalizeSoundVolume(m.NotifySoundVolume)
		volChanged := false
		nextStyle := platform.NormalizeNotifySoundStyle(m.NotifySoundStyle)
		styleChanged := false
		invalid := false

		for _, tok := range fields {
			tokNum := strings.TrimSuffix(tok, "%")
			switch {
			case tok == "on" || tok == "true" || tok == "enable" || tok == "enabled":
				nextEnabled = true
				hasExplicitEnable = true
			case tok == "off" || tok == "false" || tok == "disable" || tok == "disabled":
				nextEnabled = false
				hasExplicitEnable = true
			case platform.IsValidNotifySoundStyle(tok):
				nextStyle = platform.NormalizeNotifySoundStyle(tok)
				styleChanged = true
				if !hasExplicitEnable {
					nextEnabled = true
				}
			default:
				if v, err := strconv.Atoi(tokNum); err == nil && v >= 0 && v <= 100 {
					if v == 0 {
						nextEnabled = false
						hasExplicitEnable = true
					} else {
						nextVol = v
						volChanged = true
						if !hasExplicitEnable {
							nextEnabled = true
						}
					}
					continue
				}
				invalid = true
			}
		}

		if invalid {
			state := "off"
			if m.NotifySound {
				state = "on"
			}
			m.Doc.AppendNotice(fmt.Sprintf("Audio notifications: %s · style=%s · volume=%d%%\nStyles: still (single warm tone), settle (soft E4→C4 fall), tap (soft wood tap)\nUsage: /sound [on|off|still|settle|tap|0-100]", state, platform.NormalizeNotifySoundStyle(m.NotifySoundStyle), normalizeSoundVolume(m.NotifySoundVolume)), false)
			m.followBottom()
			return nil
		}

		if volChanged {
			m.NotifySoundVolume = nextVol
			_ = session.SaveSetting("notify_sound_volume", nextVol)
			m.Agent.SetCfg("notify_sound_volume", nextVol)
			session.SaveSessionSetting(m.Agent.CfgSnapshot(), "notify_sound_volume", nextVol)
		}
		if styleChanged {
			m.NotifySoundStyle = nextStyle
			_ = session.SaveSetting("notify_sound_style", nextStyle)
			m.Agent.SetCfg("notify_sound_style", nextStyle)
			session.SaveSessionSetting(m.Agent.CfgSnapshot(), "notify_sound_style", nextStyle)
		}
		m.NotifySound = nextEnabled
		_ = session.SaveSetting("notify_sound", m.NotifySound)
		m.Agent.SetCfg("notify_sound", m.NotifySound)
		session.SaveSessionSetting(m.Agent.CfgSnapshot(), "notify_sound", m.NotifySound)

		if m.NotifySound {
			m.playNotifySound(true)
			return m.showToast(fmt.Sprintf("Audio: %s (%d%%)", platform.NormalizeNotifySoundStyle(m.NotifySoundStyle), normalizeSoundVolume(m.NotifySoundVolume)), true, 2*time.Second)
		}
		return m.showToast("Audio notifications disabled", true, 2*time.Second)

	case "steer":
		msgText := strings.TrimSpace(args)
		if msgText == "" {
			return m.setBusyMode("steer", "Enter steers mid-turn")
		}
		if m.Busy {
			return m.steerMessage(msgText, nil)
		}
		return m.submitMessage(msgText, nil)

	case "queue":
		msgText := strings.TrimSpace(args)
		if msgText == "" {
			return m.setBusyMode("queue", "Enter queues after turn")
		}
		if strings.EqualFold(msgText, "clear") {
			n := len(m.QueuedPrompts)
			m.QueuedPrompts = nil
			if n == 0 {
				return m.showToast("Queue is already empty", true, 2*time.Second)
			}
			return m.showToast(fmt.Sprintf("Cleared %d queued prompt(s)", n), true, 2*time.Second)
		}
		if m.Busy {
			return m.queuePrompt(msgText, nil)
		}
		return m.submitMessage(msgText, nil)

	case "plan":
		sub := strings.TrimSpace(args)
		low := strings.ToLower(sub)
		switch {
		case low == "":
			if m.PlanMode {
				return m.showToast("Plan mode ("+filepath.Base(m.Agent.PlanFilePath())+")", true, 2*time.Second)
			}
			return m.setPlanMode(true, "")
		case low == "on":
			return m.setPlanMode(true, "")
		case low == "off":
			return m.setPlanMode(false, "")
		case low == "open" || low == "edit":
			p := m.Agent.PlanFilePath()
			if _, err := os.Stat(p); os.IsNotExist(err) {
				_ = os.MkdirAll(filepath.Dir(p), 0o755)
				_ = os.WriteFile(p, []byte("# Plan\n"), 0o600)
			}
			argv := platform.ResolveTerminalEditor(p, false)
			if len(argv) == 0 {
				m.Doc.AppendNotice("Plan file: "+p, true)
				m.followBottom()
				return nil
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return editorDoneMsg{Err: err, Label: filepath.Base(p)}
			})
		case low == "path":
			m.Doc.AppendNotice("Plan file: "+m.Agent.PlanFilePath(), true)
			m.followBottom()
			return nil
		case strings.HasPrefix(low, "path "):
			target := strings.TrimSpace(sub[len("path "):])
			if target == "" {
				m.Doc.AppendNotice("Usage: /plan path <file>", false)
				m.followBottom()
				return nil
			}
			m.Agent.SetCfg("plan_file", target)
			_ = m.Agent.SaveConfig()
			return m.showToast("Plan file: "+m.Agent.PlanFilePath(), true, 2500*time.Millisecond)
		default:
			m.Doc.AppendNotice("Usage: /plan [off|open|path [file]]", false)
			m.followBottom()
			return nil
		}

	case "build":
		return m.setPlanMode(false, "")

	case "width":
		arg := strings.ToLower(strings.TrimSpace(args))
		if arg == "" {
			cur := fmt.Sprintf("%d chars", m.MaxLineWidth)
			if m.MaxLineWidth <= 0 {
				cur = "unlimited (full terminal width)"
			}
			m.Doc.AppendNotice(fmt.Sprintf("Max line width: %s (active: %d cols). Usage: /width <N|off|default>", cur, m.docWidth()), true)
			m.followBottom()
			return nil
		}
		var next int
		switch arg {
		case "off", "none", "full", "unlimited", "0":
			next = 0
		case "default", "reset":
			next = fhruntime.DefaultMaxLineWidth
		default:
			n, convErr := strconv.Atoi(arg)
			if convErr != nil || n < 24 || n > 1000 {
				return m.showToast("Usage: /width <24..1000|off|default>", false, 2500*time.Millisecond)
			}
			next = n
		}
		m.MaxLineWidth = next
		_ = session.SaveSetting("max_line_width", next)
		m.Agent.SetCfg("max_line_width", next)
		session.SaveSessionSetting(m.Agent.CfgSnapshot(), "max_line_width", next)
		m.syncDocWidths(true)
		m.clampScroll()
		if next == 0 {
			return m.showToast("Line width: full terminal", true, 2*time.Second)
		}
		return m.showToast(fmt.Sprintf("Line width: %d chars", next), true, 2*time.Second)

	case "theme":
		choice := strings.ToLower(strings.TrimSpace(args))
		if choice == "" {
			return m.openThemeModal()
		}
		switch choice {
		case "grit", "moor", "dark", "light", "auto":
			_ = session.SaveSetting("theme", choice)
			m.Palette = DetectTheme(choice)
			m.Doc.SetPalette(m.Palette)
			return m.showToast("Theme: "+m.Palette.Name, true, 2*time.Second)
		default:
			return m.showToast("Usage: /theme [grit|moor|dark|light|auto]", false, 2500*time.Millisecond)
		}

	case "math":
		choice := strings.ToLower(strings.TrimSpace(args))
		if choice == "" {
			proto := DetectGraphicsProtocol()
			if proto == "" {
				proto = "none"
			}
			rendKind, rendPath := DetectMathRenderer(m.Doc.MathRendererCmd)
			if rendKind == "" {
				rendKind = "none (install typst, pdflatex+magick, or set math_renderer_cmd in config.yaml for graphics)"
			} else {
				rendKind += " (" + rendPath + ")"
			}
			m.Doc.AppendNotice(fmt.Sprintf("Math mode: %s · terminal graphics: %s · renderer: %s", m.Doc.MathMode, proto, rendKind), true)
			m.followBottom()
			return nil
		}
		switch choice {
		case "auto", "unicode", "sixel", "kitty":
			_ = session.SaveSetting("math_mode", choice)
			m.Agent.Cfg["math_mode"] = choice
			m.Doc.SetMathMode(choice)
			m.Doc.AppendNotice("Math mode set to "+choice+".", true)
			m.followBottom()
		default:
			m.Doc.AppendNotice("Usage: /math [auto|unicode|sixel|kitty]", false)
			m.followBottom()
		}
		return nil

	case "copy":
		var lastReply string
		for i := len(m.Doc.Blocks) - 1; i >= 0; i-- {
			if m.Doc.Blocks[i].Kind == BlockReplyMarkdown && strings.TrimSpace(m.Doc.Blocks[i].Text) != "" {
				lastReply = m.Doc.Blocks[i].Text
				break
			}
		}
		if lastReply == "" {
			m.Doc.AppendNotice("No assistant reply in this session yet.", false)
			m.followBottom()
			return nil
		}
		if err := platform.CopyText(lastReply); err != nil {
			m.Doc.AppendNotice("Could not copy to clipboard: "+err.Error(), false)
		} else {
			m.Doc.AppendNotice(fmt.Sprintf("Copied last reply (%d chars).", len(lastReply)), true)
		}
		m.followBottom()
		return nil

	case "diff":
		if m.Backend != nil {
			if raw, err := m.Backend.Diff(context.Background()); err == nil && strings.TrimSpace(raw) != "" && strings.TrimSpace(raw) != "[]" {
				m.Doc.AppendDiff("OpenCode session diff", raw)
				m.followBottom()
				return nil
			}
		}
		cmd := exec.Command("git", "diff", "HEAD")
		cmd.Dir = m.CWD
		out, err := cmd.CombinedOutput()
		text := strings.TrimSpace(string(out))
		if err != nil || text == "" {
			if m.Snaps != nil && m.Snaps.Disabled == "" {
				if d, dErr := m.Snaps.Diff("", "", 120000, ""); dErr == nil && strings.TrimSpace(d.Patch) != "" {
					m.Doc.AppendDiff("Session snapshot diff", d.Patch)
					m.followBottom()
					return nil
				}
			}
			m.Doc.AppendNotice("Working tree is clean (no uncommitted diff).", true)
		} else {
			m.Doc.AppendDiff("Git diff HEAD", text)
		}
		m.followBottom()
		return nil

	case "undo":
		if !m.backendCaps().SupportsUndo {
			m.backendFeatureNotice("Undo")
			return nil
		}
		if m.Snaps == nil || m.Snaps.Disabled != "" {
			msg := "Snapshots are unavailable outside a git repository."
			if m.Snaps != nil && m.Snaps.Disabled != "" {
				msg = m.Snaps.Disabled
			}
			m.Doc.AppendNotice(msg, false)
			m.followBottom()
			return nil
		}
		if m.Snaps != nil && m.lastSnap != nil {
			select {
			case <-m.lastSnap:
			case <-time.After(15 * time.Second):
			}
		}
		last, done, err := m.Snaps.Undo(true)
		if err != nil {
			m.Doc.AppendNotice("Undo failed: "+err.Error(), false)
		} else if last == nil {
			m.Doc.AppendNotice("Nothing to undo in this session.", false)
		} else {
			var names []string
			for _, fc := range done {
				names = append(names, fc.Path)
			}
			if len(names) > 0 {
				m.Agent.Notes = append(m.Agent.Notes, fmt.Sprintf("[harness] user undid changes since %q; restored: %s.", last.Label, strings.Join(names, ", ")))
			}
			m.Doc.AppendNotice(fmt.Sprintf("Undid changes since %q (%d files restored).", last.Label, len(done)), true)
		}
		m.followBottom()
		return nil

	case "rename":
		if m.Backend != nil {
			if strings.TrimSpace(args) != "" {
				return m.applyBackendRename(strings.TrimSpace(args))
			}
			m.Modal = NewAskModal("rename", "Rename session", "Enter new title", m.SessionTitle, false, func(act ModalAction) {
				if act.Confirmed {
					m.applyBackendRename(strings.TrimSpace(act.Text))
				}
			})
			return nil
		}
		if strings.TrimSpace(args) != "" {
			return m.applyRename(strings.TrimSpace(args))
		}
		info := session.Info(m.SessDir)
		curTitle, _ := info["title"].(string)
		m.Modal = NewAskModal("rename", "Rename session", "Leave empty to clear custom title", curTitle, false, func(act ModalAction) {
			if act.Confirmed {
				m.applyRename(strings.TrimSpace(act.Text))
			}
		})
		return nil

	case "export":
		format := strings.ToLower(strings.TrimSpace(args))
		if format == "" {
			format = "md"
		}
		var content, ext string
		if format == "html" {
			content = export.ExportHTML(m.SessDir)
			ext = "html"
		} else {
			content = export.ExportMarkdown(m.SessDir)
			ext = "md"
		}
		sid := filepath.Base(m.SessDir)
		outPath := filepath.Join(m.CWD, fmt.Sprintf("nowt-%s.%s", sid, ext))
		if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
			m.Doc.AppendNotice("Export failed: "+err.Error(), false)
		} else {
			m.Doc.AppendNotice("Exported transcript to "+outPath, true)
		}
		m.followBottom()
		return nil

	case "status":
		m.showStatus()
		return nil

	case "config":
		arg := strings.ToLower(strings.TrimSpace(args))
		globalPath := session.SettingsPath()
		if _, err := os.Stat(globalPath); os.IsNotExist(err) {
			if lp := session.LegacySettingsPath(); lp != "" {
				if _, lerr := os.Stat(lp); lerr == nil {
					globalPath = lp
				}
			}
		}
		sessPath := m.Agent.ConfigPath()
		switch arg {
		case "path":
			m.Doc.AppendNotice(fmt.Sprintf("Global config: %s\nSession config: %s", globalPath, sessPath), true)
			m.followBottom()
			return nil
		case "edit", "open":
			if _, err := os.Stat(globalPath); os.IsNotExist(err) {
				_ = os.MkdirAll(filepath.Dir(globalPath), 0o700)
				if b, merr := fhruntime.MarshalYAML2(fhruntime.DefaultConfig()); merr == nil {
					_ = platform.AtomicWriteFile(globalPath, b, 0o600)
				}
			}
			argv := platform.ResolveTerminalEditor(globalPath, false)
			if len(argv) == 0 {
				m.Doc.AppendNotice("Global config: "+globalPath, true)
				m.followBottom()
				return nil
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return editorDoneMsg{Err: err, Label: filepath.Base(globalPath)}
			})
		case "", "show":
			var b strings.Builder
			fmt.Fprintf(&b, "### Config\n\n- Global: `%s`\n- Session: `%s`\n\n", globalPath, sessPath)
			if raw, err := os.ReadFile(globalPath); err == nil {
				b.WriteString("**Global**\n```yaml\n" + strings.TrimRight(string(raw), "\r\n") + "\n```\n\n")
			} else if os.IsNotExist(err) {
				if defBytes, merr := fhruntime.MarshalYAML2(fhruntime.DefaultConfig()); merr == nil {
					b.WriteString("**Global** *(not created yet — using defaults)*\n```yaml\n" + strings.TrimRight(string(defBytes), "\r\n") + "\n```\n\n")
				}
			} else {
				fmt.Fprintf(&b, "**Global**: error reading file (%v)\n\n", err)
			}
			if raw, err := os.ReadFile(sessPath); err == nil {
				b.WriteString("**Session**\n```yaml\n" + strings.TrimRight(string(raw), "\r\n") + "\n```")
			} else if os.IsNotExist(err) {
				b.WriteString("**Session**: *(not created yet)*")
			} else {
				fmt.Fprintf(&b, "**Session**: error reading file (%v)", err)
			}
			m.Doc.AppendReply(b.String())
			m.followBottom()
			return nil
		default:
			m.Doc.AppendNotice("Usage: /config [path|edit]", false)
			m.followBottom()
			return nil
		}

	case "skills":
		m.slashCompsValid = false
		sks := session.DiscoverSkills(m.CWD, trusted)
		if len(sks) == 0 {
			m.Doc.AppendNotice("No skills found in ~/.agents/skills, ~/.nowt/skills, or workspace .agents/skills/.nowt/skills.", false)
		} else {
			var lines []string
			for _, sk := range sks {
				lines = append(lines, fmt.Sprintf("- `/%s`: %s (%s)", sk.Name, sk.Description, sk.Path))
			}
			m.Doc.AppendReply("### Discovered skills\n\n" + strings.Join(lines, "\n"))
		}
		m.followBottom()
		return nil

	case "mcp":
		return m.showMCPModal()

	case "usage":
		m.showUsage()
		return nil

	case "context":
		if !m.backendCaps().SupportsContextEdit {
			m.backendFeatureNotice("Editing context.md")
			return nil
		}
		p := filepath.Join(m.SessDir, "context.md")
		if _, err := os.Stat(p); os.IsNotExist(err) {
			_ = os.WriteFile(p, []byte("# Context\n"), 0o644)
		}
		argv := platform.ResolveTerminalEditor(p, false)
		if len(argv) == 0 {
			return nil
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		return tea.ExecProcess(cmd, func(err error) tea.Msg {
			return editorDoneMsg{Err: err, Label: "context.md"}
		})

	case "model":
		if strings.TrimSpace(args) != "" {
			return m.switchModel(strings.TrimSpace(args))
		}
		return m.openModelModal()

	case "effort":
		if m.Backend != nil {
			pID, _, mID, _, _ := m.Backend.ModelDisplay()
			val := strings.ToLower(strings.TrimSpace(args))
			if val != "" && pID != "" && mID != "" {
				if err := m.Backend.SetModel(context.Background(), pID, mID, val); err != nil {
					m.Doc.AppendNotice("Effort change failed: "+err.Error(), false)
				} else {
					m.Doc.AppendNotice("Reasoning effort set to "+val+".", true)
				}
				m.followBottom()
				return nil
			}
		}
		if strings.TrimSpace(args) != "" {
			offered := session.ModelEfforts(m.Agent.Cfg)
			val := strings.ToLower(strings.TrimSpace(args))
			fit := session.FitEffort(val, offered)
			m.Agent.Cfg["reasoning_effort"] = fit
			session.SaveSessionSetting(m.Agent.Cfg, "reasoning_effort", fit)
			m.Doc.AppendNotice("Reasoning effort set to "+fit+".", true)
			m.followBottom()
			return nil
		}
		return m.openEffortModal()

	case "login":
		return m.openLoginModal()

	case "logout":
		return m.openLogoutModal()

	case "new":
		return m.startNewSession()

	case "fork":
		return m.forkCurrentSession()

	case "resume":
		return m.openResumeModal()
	}
	return nil
}

func (m *Model) applyRename(title string) tea.Cmd {
	if err := session.SetTitle(m.SessDir, title); err != nil {
		m.Doc.AppendNotice("Could not rename session: "+err.Error(), false)
	} else {
		m.SessionTitle = title
		m.titleRequested = title != ""
		if title == "" {
			m.Doc.AppendNotice("Cleared session title.", true)
		} else {
			m.Doc.AppendNotice("Session renamed to "+title+".", true)
		}
	}
	m.followBottom()
	return nil
}

func (m *Model) showStatus() {
	cfg := m.Agent.CfgSnapshot()
	prov := fhruntime.CfgString(cfg, "provider", "")
	model := fhruntime.CfgString(cfg, "model", "")
	eff := fhruntime.CfgString(cfg, "reasoning_effort", "")
	authMode := fhruntime.CfgString(cfg, "auth", "auto")
	base := fhruntime.CfgString(cfg, "api_base", fhruntime.DefaultAPIBases[prov])
	used, win := int(jsonFloat(m.Agent.MetaValue("last_context_tokens"))), contextWindowFor(cfg, model)
	pct := 0.0
	if win > 0 {
		pct = float64(used) / float64(win) * 100
	}
	lines := []string{
		fmt.Sprintf("- **Session**: `%s`", filepath.Base(m.SessDir)),
		fmt.Sprintf("- **Workspace**: `%s`", m.CWD),
		fmt.Sprintf("- **Provider / Model**: `%s` / `%s` (effort `%s`)", prov, model, eff),
		fmt.Sprintf("- **API Base / Auth**: `%s` (`%s`)", base, authMode),
		fmt.Sprintf("- **Shell**: `%s` (`%s`)", m.Agent.Shell.Kind, m.Agent.Shell.Executable),
		fmt.Sprintf("- **Context**: %d / %d tokens (%.1f%%)", used, win, pct),
	}
	m.Doc.AppendReply("### Session status\n\n" + strings.Join(lines, "\n"))
	m.followBottom()
}

func (m *Model) showUsage() {
	meta := m.Agent.MetaSnapshot()
	sessLine := fmt.Sprintf(
		"Session: %v calls · %v in (%v cached) · %v out · $%.4f",
		meta["model_calls"], meta["input_tokens"], meta["cached_tokens"], meta["output_tokens"], jsonFloat(meta["cost_usd"]),
	)
	sums := stats.Collect(7)
	var lines []string
	lines = append(lines, sessLine, "")
	for _, s := range sums {
		lines = append(lines, fmt.Sprintf("- **%s** (7d): %d sessions, %d calls, %d in, %d out ($%.4f)",
			s.Harness, s.Sessions, s.Calls, s.InputTokens, s.OutputTokens, s.CostUSD))
	}
	if lim := limits.Read("chatgpt", false); lim != nil && lim.State == "ok" && len(lim.Windows) > 0 {
		lines = append(lines, "", "**ChatGPT Plan Limits ("+lim.Plan+"):**")
		for _, w := range lim.Windows {
			lines = append(lines, fmt.Sprintf("- `%s`: %.0f%% used", w.ID, w.UsedPercent))
		}
	}
	m.Doc.AppendReply("### Usage & limits\n\n" + strings.Join(lines, "\n"))
	m.followBottom()
}

type modelChoice struct {
	ProviderID   string
	ProviderName string
	API          string
	Protocol     string
	EnvVar       string
	ModelID      string
	ModelName    string
	Efforts      []string
}

func ConnectedProviders(cfg map[string]any, store *auth.Store) map[string]bool {
	out := map[string]bool{}
	keys := store.APIKeys()
	hasEnv := func(env string) bool {
		if env == "" {
			return false
		}
		return keys[env] != "" || os.Getenv(env) != ""
	}
	for id, spec := range session.Services {
		if hasEnv(spec.APIKeyEnv) {
			out[id] = true
		}
	}
	if store.HasChatGPTLogin() {
		out["openai"] = true
		out["chatgpt"] = true
	}
	if _, err := exec.LookPath(fhruntime.ClaudeBin(cfg)); err == nil {
		out["claude-code"] = true
	}
	for _, st := range auth.DefaultRegistry().Statuses(store) {
		if st.SignedIn {
			out[st.Info.Name] = true
			if st.Info.Name == "copilot" {
				out["github-copilot"] = true
			}
			if st.Info.Name == "codex" {
				out["openai-codex"] = true
			}
			for _, p := range st.Info.Providers {
				if p != fhruntime.ProviderChat && p != fhruntime.ProviderResponses {
					out[p] = true
				}
			}
		}
	}
	curEnv := fhruntime.CfgString(cfg, "api_key_env", "")
	curBase := fhruntime.CfgString(cfg, "api_base", "")
	curProto := fhruntime.CfgString(cfg, "provider", "")
	if hasEnv(curEnv) {
		curPID, _ := inferProviderMeta(curProto, curBase, curEnv)
		if curPID != "" {
			out[curPID] = true
		}
	}
	return out
}

func formatPriceVal(v float64) string {
	if v == float64(int(v)) {
		return fmt.Sprintf("$%.0f", v)
	}
	s := fmt.Sprintf("$%.2f", v)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

func formatModelPrice(e models.ModelEntry) string {
	if e.CostInput > 0 || e.CostOutput > 0 {
		return formatPriceVal(e.CostInput) + "/" + formatPriceVal(e.CostOutput)
	}
	return ""
}

func formatModelFooter(pc *models.ProviderCatalog, e models.ModelEntry) string {
	var parts []string
	parts = append(parts, e.ID)
	if e.ContextWindow > 0 {
		if e.ContextWindow >= 1_000_000 {
			parts = append(parts, fmt.Sprintf("%.1fM ctx", float64(e.ContextWindow)/1_000_000))
		} else {
			parts = append(parts, fmt.Sprintf("%dK ctx", e.ContextWindow/1000))
		}
	}
	var caps []string
	if e.Reasoning {
		caps = append(caps, "reasoning")
	}
	if e.Vision {
		caps = append(caps, "vision")
	}
	if len(caps) > 0 {
		parts = append(parts, strings.Join(caps, ", "))
	}
	return strings.Join(parts, " · ")
}

func stringSliceSetting(s map[string]any, key string) []string {
	var out []string
	if arr, ok := s[key].([]any); ok {
		for _, item := range arr {
			if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
				out = append(out, str)
			}
		}
	} else if arr, ok := s[key].([]string); ok {
		out = append(out, arr...)
	}
	return out
}

func recordRecentModel(provID, modelID string) {
	if modelID == "" {
		return
	}
	entry := modelID
	if provID != "" {
		entry = provID + "/" + modelID
	}
	s := session.LoadSettings()
	cur := stringSliceSetting(s, "recent_models")
	next := []string{entry}
	for _, x := range cur {
		if x != entry && x != modelID {
			next = append(next, x)
		}
		if len(next) >= 10 {
			break
		}
	}
	_ = session.SaveSetting("recent_models", next)
}

func toggleFavoriteModel(provID, modelID string) bool {
	if modelID == "" {
		return false
	}
	entry := modelID
	if provID != "" {
		entry = provID + "/" + modelID
	}
	s := session.LoadSettings()
	cur := stringSliceSetting(s, "favorite_models")
	var next []string
	removed := false
	for _, x := range cur {
		if x == entry || (provID == "" && x == modelID) {
			removed = true
			continue
		}
		next = append(next, x)
	}
	if !removed {
		next = append([]string{entry}, next...)
	}
	_ = session.SaveSetting("favorite_models", next)
	return !removed
}

func (m *Model) switchModel(model string) tea.Cmd {
	return m.switchProviderModel(modelChoice{ModelID: model})
}

func (m *Model) switchProviderModel(ch modelChoice) tea.Cmd {
	model := strings.TrimSpace(ch.ModelID)
	if model == "" {
		return nil
	}
	changes := session.ModelChanges(m.Agent.Cfg, model)
	m.Agent.Cfg["model"] = model
	session.SaveSessionSetting(m.Agent.Cfg, "model", model)
	for k, v := range changes {
		m.Agent.Cfg[k] = v
		session.SaveSessionSetting(m.Agent.Cfg, k, v)
	}

	targetProto := ch.Protocol
	if ch.ProviderID != "" {
		if spec, ok := session.Services[ch.ProviderID]; ok {
			if targetProto == "" {
				targetProto = spec.Provider
			}
			if ch.API == "" {
				ch.API = spec.APIBase
			}
			if ch.EnvVar == "" {
				ch.EnvVar = spec.APIKeyEnv
			}
		}
	}
	if ch.API != "" {
		m.Agent.Cfg["api_base"] = ch.API
		session.SaveSessionSetting(m.Agent.Cfg, "api_base", ch.API)
	}
	if ch.EnvVar != "" {
		m.Agent.Cfg["api_key_env"] = ch.EnvVar
		session.SaveSessionSetting(m.Agent.Cfg, "api_key_env", ch.EnvVar)
	}
	if targetProto != "" && targetProto != fhruntime.CfgString(m.Agent.Cfg, "provider", "") {
		m.Agent.Cfg["provider"] = targetProto
		session.SaveSessionSetting(m.Agent.Cfg, "provider", targetProto)
		if targetProto == fhruntime.ProviderCodex {
			delete(m.Agent.Cfg, "api_key_env")
			m.Agent.Cfg["auth"] = "oauth:codex"
			session.SaveSessionSetting(m.Agent.Cfg, "auth", "oauth:codex")
		} else if targetProto == fhruntime.ProviderClaudeCode {
			delete(m.Agent.Cfg, "api_base")
			delete(m.Agent.Cfg, "api_key_env")
			m.Agent.Cfg["auth"] = "auto"
			session.SaveSessionSetting(m.Agent.Cfg, "auth", "auto")
		}
		_ = m.Agent.SwitchAPI(model, targetProto, m.Agent.Cfg)
	} else if gw, ok := m.Agent.Cfg["gateway"].(map[string]any); ok {
		if route := session.GatewayRoute(model, gw); route != nil {
			rp, _ := route["provider"].(string)
			if rp != "" {
				_ = m.Agent.SwitchAPI(model, rp, route)
			}
		}
	}
	if len(ch.Efforts) > 0 {
		curEff := fhruntime.CfgString(m.Agent.Cfg, "reasoning_effort", "medium")
		fit := session.FitEffort(curEff, ch.Efforts)
		m.Agent.Cfg["reasoning_effort"] = fit
		session.SaveSessionSetting(m.Agent.Cfg, "reasoning_effort", fit)
	}
	recordRecentModel(ch.ProviderID, model)

	label := model
	if ch.ModelName != "" && ch.ModelName != model {
		label = ch.ModelName + " (" + model + ")"
	}
	if ch.ProviderName != "" {
		label += " via " + ch.ProviderName
	}
	m.Doc.AppendNotice("Switched model to "+label+".", true)
	m.followBottom()
	return nil
}

func (m *Model) refreshCatalogAsync(reopen bool) tea.Cmd {
	m.Modal = NewWaitModal("catalog_refresh", "Refreshing model catalog", "Fetching models.dev & connected endpoints into models.yaml…")
	cfgCopy := fhruntime.CloneMap(m.Agent.Cfg)
	return func() tea.Msg {
		settings := session.LoadSettings()
		catalogURL, _ := settings["model_catalog_url"].(string)
		cat, err := models.FetchModelsDev(context.Background(), catalogURL)
		if err != nil {
			// Fallback to existing catalog if offline so live endpoints still merge.
			existing, lErr := models.LoadCatalog(models.CatalogPath())
			if lErr != nil || existing == nil {
				return catalogRefreshDoneMsg{Err: err, Reopen: reopen}
			}
			cat = existing
		}
		if live, dErr := connections.DiscoverModels(context.Background(), cfgCopy); dErr == nil && len(live) > 0 {
			var ids []string
			for _, item := range live {
				if slug := item["slug"]; slug != "" {
					ids = append(ids, slug)
				}
			}
			prov := fhruntime.CfgString(cfgCopy, "provider", fhruntime.ProviderChat)
			base := fhruntime.CfgString(cfgCopy, "api_base", "")
			envVar := fhruntime.CfgString(cfgCopy, "api_key_env", "")
			pid, pname := inferProviderMeta(prov, base, envVar)
			var envs []string
			if envVar != "" {
				envs = []string{envVar}
			}
			models.MergeLiveModels(cat, pid, pname, base, prov, envs, ids)
			cat.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if sErr := models.SaveCatalog(models.CatalogPath(), cat); sErr != nil {
			return catalogRefreshDoneMsg{Err: sErr, Reopen: reopen}
		}
		total := 0
		for _, p := range cat.Providers {
			if p != nil {
				total += len(p.Models)
			}
		}
		return catalogRefreshDoneMsg{Count: total, Reopen: reopen}
	}
}

func inferProviderMeta(proto, apiBase, envVar string) (string, string) {
	lowBase := strings.ToLower(apiBase)
	switch {
	case strings.Contains(lowBase, "opencode.ai/zen/go") || envVar == "OPENCODE_API_KEY":
		return "opencode-go", "OpenCode Go"
	case strings.Contains(lowBase, "openrouter.ai"):
		return "openrouter", "OpenRouter"
	case strings.Contains(lowBase, "api.deepseek.com"):
		return "deepseek", "DeepSeek"
	case strings.Contains(lowBase, "api.anthropic.com"):
		return "anthropic", "Anthropic"
	case strings.Contains(lowBase, "githubcopilot.com"):
		return "github-copilot", "GitHub Copilot"
	case strings.Contains(lowBase, "chatgpt.com/backend-api/codex") || proto == fhruntime.ProviderCodex:
		return "openai-codex", "OpenAI Codex"
	case proto == fhruntime.ProviderClaudeCode:
		return "claude-code", "Claude Code"
	case strings.Contains(lowBase, "generativelanguage.googleapis.com"):
		return "google", "Google Gemini"
	case proto == fhruntime.ProviderResponses:
		return "openai", "OpenAI"
	case proto == fhruntime.ProviderAnthropic:
		return "anthropic", "Anthropic"
	case proto == fhruntime.ProviderCopilot:
		return "github-copilot", "GitHub Copilot"
	default:
		if envVar != "" {
			return strings.ToLower(strings.TrimSuffix(envVar, "_API_KEY")), envVar
		}
		return proto, proto
	}
}

func (m *Model) openEffortModal() tea.Cmd {
	if m.Backend != nil {
		return m.openBackendEffortModal()
	}
	offered := session.ModelEfforts(m.Agent.Cfg)
	if len(offered) == 0 {
		m.Doc.AppendNotice("Current model has no configurable effort levels.", true)
		m.followBottom()
		return nil
	}
	var opts []SelectOption
	cur := fhruntime.CfgString(m.Agent.Cfg, "reasoning_effort", "medium")
	for _, e := range offered {
		tag := ""
		if e == cur {
			tag = "active"
		}
		opts = append(opts, SelectOption{ID: e, Label: e, Tag: tag})
	}
	m.Modal = NewSelectModal("effort", "Reasoning effort", "Model: "+fhruntime.CfgString(m.Agent.Cfg, "model", ""), opts, false, func(act ModalAction) {
		if act.Confirmed && act.Option != nil {
			fit := session.FitEffort(act.Option.ID, offered)
			m.Agent.Cfg["reasoning_effort"] = fit
			session.SaveSessionSetting(m.Agent.Cfg, "reasoning_effort", fit)
			m.Doc.AppendNotice("Reasoning effort set to "+fit+".", true)
			m.followBottom()
		}
	})
	return nil
}

func (m *Model) openModelModal() tea.Cmd {
	return m.openModelModalWithEffort(false)
}

func (m *Model) openModelModalWithEffort(chainEffort bool) tea.Cmd {
	if m.Backend != nil {
		return m.openBackendModelModal(chainEffort)
	}
	cur := fhruntime.CfgString(m.Agent.Cfg, "model", "")
	settings := session.LoadSettings()
	store := auth.NewStore("")
	connected := ConnectedProviders(m.Agent.Cfg, store)

	cat, _ := models.LoadCatalog(models.CatalogPath())
	if cat == nil {
		cat = models.NewCatalog()
	}
	if connected["openai-codex"] {
		models.MergeLiveModels(cat, "openai-codex", "OpenAI Codex", fhruntime.DefaultAPIBases[fhruntime.ProviderCodex], fhruntime.ProviderCodex, nil, []string{
			"gpt-5.3-codex",
			"gpt-5.2-codex",
			"gpt-5.1-codex-max",
			"gpt-5.1-codex-mini",
			"gpt-5.4",
			"gpt-5.2",
		})
	}
	if connected["claude-code"] {
		models.MergeLiveModels(cat, "claude-code", "Claude Code", "", fhruntime.ProviderClaudeCode, nil, []string{
			"sonnet",
			"opus",
			"haiku",
			"claude-sonnet-4-6",
			"claude-opus-4-6",
			"claude-haiku-4-5",
		})
	}

	// Ensure active config & connection profiles also appear even before a live refresh.
	curProto := fhruntime.CfgString(m.Agent.Cfg, "provider", fhruntime.ProviderChat)
	curBase := fhruntime.CfgString(m.Agent.Cfg, "api_base", "")
	curEnv := fhruntime.CfgString(m.Agent.Cfg, "api_key_env", "")
	curPID, curPName := inferProviderMeta(curProto, curBase, curEnv)
	if cur != "" {
		var envs []string
		if curEnv != "" {
			envs = []string{curEnv}
		}
		models.MergeLiveModels(cat, curPID, curPName, curBase, curProto, envs, []string{cur})
	}
	_, profs := connections.Materialize(settings)
	for _, prof := range profs {
		if len(prof.Models) == 0 {
			continue
		}
		pProto, _ := prof.Config["provider"].(string)
		pBase, _ := prof.Config["api_base"].(string)
		pEnv, _ := prof.Config["api_key_env"].(string)
		pid, pname := inferProviderMeta(pProto, pBase, pEnv)
		if prof.Name != "" {
			pname = prof.Name
		}
		var envs []string
		if pEnv != "" {
			envs = []string{pEnv}
		}
		models.MergeLiveModels(cat, pid, pname, pBase, pProto, envs, prof.Models)
	}

	favSet := map[string]bool{}
	for _, ref := range stringSliceSetting(settings, "favorite_models") {
		favSet[ref] = true
	}

	makeOpt := func(pc *models.ProviderCatalog, e models.ModelEntry, showProviderRight bool) SelectOption {
		displayName := e.Name
		if displayName == "" {
			displayName = models.FriendlyModelName(e.ID)
		}
		var pid, pname, api, proto, envVar string
		if pc != nil {
			pid, pname, api, proto = pc.ID, pc.Name, pc.API, pc.Protocol
			if len(pc.Env) > 0 {
				envVar = pc.Env[0]
			}
		}
		ref := pid + "/" + e.ID
		label := displayName
		if favSet[ref] || favSet[e.ID] {
			label = "★ " + label
		}
		tag := ""
		if e.ID == cur && (pc == nil || pc.ID == curPID || curPID == "") {
			tag = "active"
		}
		rightCol := formatModelPrice(e)
		if rightCol == "" && showProviderRight && pname != "" {
			rightCol = pname
		}
		return SelectOption{
			ID:           ref,
			Label:        label,
			Right:        rightCol,
			FooterDetail: formatModelFooter(pc, e),
			Tag:          tag,
			Searchable:   pid + " " + pname + " " + displayName + " " + e.ID,
			Value: modelChoice{
				ProviderID:   pid,
				ProviderName: pname,
				API:          api,
				Protocol:     proto,
				EnvVar:       envVar,
				ModelID:      e.ID,
				ModelName:    displayName,
				Efforts:      e.Efforts,
			},
		}
	}

	var opts []SelectOption

	// 1. Recent & Favorite sections
	addRefSection := func(title string, refs []string) {
		var items []SelectOption
		for _, ref := range refs {
			pid, mid := "", ref
			if a, b, ok := strings.Cut(ref, "/"); ok {
				pid, mid = a, b
			}
			pc, ent := models.FindModel(cat, pid, mid)
			if ent != nil {
				items = append(items, makeOpt(pc, *ent, true))
			} else if mid != "" {
				disp := models.FriendlyModelName(mid)
				label := disp
				if favSet[ref] || favSet[mid] {
					label = "★ " + label
				}
				items = append(items, SelectOption{
					ID:           ref,
					Label:        label,
					Right:        pid,
					FooterDetail: mid,
					Value:        modelChoice{ProviderID: pid, ModelID: mid, ModelName: disp},
				})
			}
		}
		if len(items) > 0 {
			opts = append(opts, SelectOption{Header: true, Label: title})
			opts = append(opts, items...)
		}
	}
	addRefSection("★ Favorites", stringSliceSetting(settings, "favorite_models"))
	addRefSection("Recent", stringSliceSetting(settings, "recent_models"))

	// 2. Partition providers into connected vs other, sorted alphabetically by display Name.
	var connList, otherList []*models.ProviderCatalog
	for _, pc := range cat.Providers {
		if pc == nil || len(pc.Models) == 0 {
			continue
		}
		isConn := connected[pc.ID]
		for _, env := range pc.Env {
			if os.Getenv(env) != "" || store.APIKeys()[env] != "" {
				isConn = true
				break
			}
		}
		if isConn {
			connList = append(connList, pc)
		} else {
			otherList = append(otherList, pc)
		}
	}
	sortProviders := func(list []*models.ProviderCatalog) {
		sort.Slice(list, func(i, j int) bool {
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
	}
	sortProviders(connList)
	sortProviders(otherList)

	appendProviderGroup := func(pc *models.ProviderCatalog, connTag string) {
		opts = append(opts, SelectOption{Header: true, Label: pc.Name, Tag: connTag})
		for _, e := range pc.Models {
			opts = append(opts, makeOpt(pc, e, false))
		}
	}
	for _, pc := range connList {
		appendProviderGroup(pc, "● connected")
	}
	showOther := m.ShowAllModels || len(connList) == 0
	if showOther {
		for _, pc := range otherList {
			appendProviderGroup(pc, "not configured")
		}
	}

	scopeText := "Connected providers"
	if showOther && len(otherList) > 0 {
		scopeText = "All providers"
	}
	sub := scopeText
	if cat.UpdatedAt == "" {
		sub += " · Ctrl-R fetch catalog"
	}
	modal := NewSelectModal("model", "Select model", sub, opts, true, func(act ModalAction) {
		if !act.Confirmed {
			return
		}
		switch act.Extra {
		case "ctrl+r":
			return
		case "ctrl+a":
			m.ShowAllModels = !m.ShowAllModels
			m.openModelModalWithEffort(chainEffort)
			return
		case "ctrl+s":
			if act.Option != nil {
				if ch, ok := act.Option.Value.(modelChoice); ok {
					added := toggleFavoriteModel(ch.ProviderID, ch.ModelID)
					if added {
						m.Doc.AppendNotice("Starred "+ch.ModelID+".", true)
					} else {
						m.Doc.AppendNotice("Unstarred "+ch.ModelID+".", true)
					}
					m.openModelModalWithEffort(chainEffort)
				}
			}
			return
		}
		if act.Text != "" {
			m.switchProviderModel(modelChoice{ModelID: act.Text})
		} else if act.Option != nil {
			if ch, ok := act.Option.Value.(modelChoice); ok {
				m.switchProviderModel(ch)
			} else {
				m.switchProviderModel(modelChoice{ModelID: act.Option.ID})
			}
		}
		if chainEffort && len(session.ModelEfforts(m.Agent.Cfg)) > 1 {
			m.openEffortModal()
		}
	})
	modal.Compact = false
	modal.ShowDetailStrip = true
	modal.AllowCustom = true
	allLabel := "all"
	if showOther {
		allLabel = "connected"
	}
	modal.ExtraKeys = map[string]string{
		"ctrl+a": allLabel,
		"ctrl+s": "★ favorite",
		"ctrl+r": "refresh",
	}
	modal.ExtraOrder = []string{"ctrl+a", "ctrl+s", "ctrl+r"}
	// Wrap OnDone so ctrl+r returns the async refresh cmd cleanly via m.program
	origDone := modal.OnDone
	modal.OnDone = func(act ModalAction) {
		if act.Confirmed && act.Extra == "ctrl+r" {
			cmd := m.refreshCatalogAsync(true)
			if m.program != nil && cmd != nil {
				go func() {
					m.program.Send(cmd())
				}()
			}
			return
		}
		origDone(act)
	}
	m.Modal = modal
	return nil
}

func (m *Model) showMCPModal() tea.Cmd {
	srvs := mcp.Servers(session.LoadSettings())
	if len(srvs) == 0 {
		m.Doc.AppendNotice("No MCP servers configured in ~/.nowt/config.yaml.", false)
		m.followBottom()
		return nil
	}
	var names []string
	for k := range srvs {
		names = append(names, k)
	}
	sort.Strings(names)
	var lines []string
	for _, name := range names {
		desc := mcp.Describe(srvs[name])
		lines = append(lines, fmt.Sprintf("- **%s**: `%s`", name, desc))
	}
	m.Doc.AppendReply("### Configured MCP servers\n\n" + strings.Join(lines, "\n"))
	m.followBottom()
	return nil
}

func (m *Model) openLoginModal() tea.Cmd {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	statuses := reg.Statuses(store)

	var opts []SelectOption
	for _, st := range statuses {
		tag := "signed out"
		if st.SignedIn {
			tag = "signed in"
			if st.Account != "" {
				tag = st.Account
			}
		}
		opts = append(opts, SelectOption{
			ID:     "oauth:" + st.Info.Name,
			Label:  st.Info.Label + " (" + st.Info.Flow + ")",
			Tag:    tag,
			Detail: st.Info.Description,
			Value:  st.Info.Name,
		})
	}
	apiKeys := store.APIKeys()
	// Built-in API key services
	for _, id := range []string{"openai", "anthropic", "openrouter", "gemini", "deepseek", "xai", "groq"} {
		spec := session.Services[id]
		tag := "unset"
		if apiKeys[spec.APIKeyEnv] != "" || os.Getenv(spec.APIKeyEnv) != "" {
			tag = "configured"
		}
		opts = append(opts, SelectOption{
			ID:     "key:" + id,
			Label:  spec.Label + " (API key)",
			Tag:    tag,
			Detail: spec.APIKeyEnv,
			Value:  id,
		})
	}

	m.Modal = NewSelectModal("login", "Sign in or configure provider", "Built-in + pluggable OAuth plugins & API key presets", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		id := act.Option.ID
		if strings.HasPrefix(id, "oauth:") {
			plugName := strings.TrimPrefix(id, "oauth:")
			m.Modal = NewWaitModal("oauth_login", "Signing in with "+plugName, "Complete authorization in your browser (Esc to cancel)")
			plug, ok := reg.Get(plugName)
			if !ok {
				m.Modal = nil
				m.Doc.AppendNotice("Unknown auth plugin: "+plugName, false)
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				_, _, err := plug.Login(ctx, store, auth.LoginOptions{
					AllowPlaintext: true,
					OpenBrowser:    platform.OpenBrowser,
					Notify: func(msg string) {
						if m.program != nil {
							m.program.Send(waitOutputMsg{Text: msg})
						}
					},
					OnDeviceCode: func(uri, code string) {
						if m.program != nil {
							m.program.Send(waitOutputMsg{Text: fmt.Sprintf("Open %s and enter code: %s", uri, code)})
						}
					},
				})
				if m.program != nil {
					m.program.Send(loginDoneMsg{Plugin: plugName, Err: err, Providers: plug.Info().Providers})
				}
			}()
		} else if strings.HasPrefix(id, "key:") {
			svcID := strings.TrimPrefix(id, "key:")
			spec := session.Services[svcID]
			m.Modal = NewAskModal("apikey", spec.Label+" API key", "Stored privately in ~/.nowt/auth.json ("+spec.APIKeyEnv+")", "", true, func(kAct ModalAction) {
				if kAct.Confirmed && strings.TrimSpace(kAct.Text) != "" {
					_, err := store.SetAPIKey(spec.APIKeyEnv, strings.TrimSpace(kAct.Text))
					if err != nil {
						m.Doc.AppendNotice("Failed saving API key: "+err.Error(), false)
						return
					}
					if preset, err := session.ServiceSettings(svcID, "", "", "", ""); err == nil {
						_ = session.SetDefaultProvider(spec.Provider, preset)
						for k, v := range preset {
							m.Agent.Cfg[k] = v
						}
					}
					m.Doc.AppendNotice("Saved "+spec.Label+" API key and selected provider.", true)
					m.followBottom()
				}
			})
		}
	})
	return nil
}

func (m *Model) openLogoutModal() tea.Cmd {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	statuses := reg.Statuses(store)
	var opts []SelectOption
	for _, st := range statuses {
		if !st.SignedIn {
			continue
		}
		opts = append(opts, SelectOption{
			ID:     "oauth:" + st.Info.Name,
			Label:  st.Info.Label,
			Tag:    st.Account,
			Detail: "OAuth plugin",
		})
	}
	apiKeys := store.APIKeys()
	for id, spec := range session.Services {
		if spec.APIKeyEnv != "" && apiKeys[spec.APIKeyEnv] != "" {
			opts = append(opts, SelectOption{
				ID:     "key:" + id,
				Label:  spec.Label,
				Tag:    spec.APIKeyEnv,
				Detail: "API key",
			})
		}
	}
	if len(opts) == 0 {
		m.Doc.AppendNotice("No stored credentials to sign out from.", false)
		m.followBottom()
		return nil
	}
	m.Modal = NewSelectModal("logout", "Sign out", "Select credentials to remove", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		if strings.HasPrefix(act.Option.ID, "oauth:") {
			name := strings.TrimPrefix(act.Option.ID, "oauth:")
			if plug, ok := reg.Get(name); ok {
				_, _ = plug.Logout(context.Background(), store)
				m.Doc.AppendNotice("Signed out from "+name+".", true)
			}
		} else if strings.HasPrefix(act.Option.ID, "key:") {
			svcID := strings.TrimPrefix(act.Option.ID, "key:")
			spec := session.Services[svcID]
			_, _ = store.SetAPIKey(spec.APIKeyEnv, "")
			m.Doc.AppendNotice("Cleared API key for "+spec.Label+".", true)
		}
		m.followBottom()
	})
	return nil
}

func (m *Model) startNewSession() tea.Cmd {
	trusted := session.Trust(m.CWD)
	proj := trusted != nil && *trusted
	sidDir, err := session.Create(session.CreateOptions{
		CWD:         m.CWD,
		Interactive: true,
		Project:     proj,
	})
	if err != nil {
		m.Doc.AppendNotice("Could not create new session: "+err.Error(), false)
		return nil
	}
	return m.switchSession(sidDir)
}

func (m *Model) forkCurrentSession() tea.Cmd {
	trusted := session.Trust(m.CWD)
	proj := trusted != nil && *trusted
	newDir, err := session.Create(session.CreateOptions{
		CWD:         m.CWD,
		Interactive: true,
		Project:     proj,
	})
	if err != nil {
		m.Doc.AppendNotice("Fork failed: "+err.Error(), false)
		return nil
	}
	for _, rel := range []string{"transcript.json", "context.md", "messages.json", filepath.Join("log", "journal.jsonl"), filepath.Join(".state", "meta.json")} {
		if data, err := os.ReadFile(filepath.Join(m.SessDir, rel)); err == nil {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(newDir, rel)), 0o700)
			_ = platform.AtomicWriteFile(filepath.Join(newDir, rel), data, 0o600)
		}
	}
	m.Doc.AppendNotice("Forked into session "+filepath.Base(newDir)+".", true)
	return m.switchSession(newDir)
}

func (m *Model) switchSession(sessDir string) tea.Cmd {
	m.Agent.Cancel()
	m.SessDir = sessDir
	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	ag.Steerable = true
	_, _ = ag.Start()
	m.Agent = ag
	m.Agent.Observer = m.agentObserver()
	m.ctxPending = len(ag.Items) == 0
	m.attachUserInput()
	m.slashCompsValid = false
	m.cachedCtxModel = ""
	m.resetStreamCache()
	m.Snaps = snapshots.NewSnapshots(sessDir, fhruntime.CfgString(ag.Cfg, "workdir", m.CWD))
	maxLineW := fhruntime.CfgInt(ag.Cfg, "max_line_width", fhruntime.DefaultMaxLineWidth)
	if maxLineW < 0 {
		maxLineW = 0
	}
	m.MaxLineWidth = maxLineW
	m.NotifySound = fhruntime.CfgBool(ag.Cfg, "notify_sound", false)
	m.NotifySoundVolume = normalizeSoundVolume(fhruntime.CfgInt(ag.Cfg, "notify_sound_volume", platform.DefaultNotifySoundVolume))
	m.NotifySoundStyle = platform.NormalizeNotifySoundStyle(fhruntime.CfgString(ag.Cfg, "notify_sound_style", platform.DefaultNotifySoundStyle))
	m.BusyMode = normalizeBusyMode(fhruntime.CfgString(ag.Cfg, "busy_submit_mode", "queue"))
	m.PlanMode = ag.PlanMode()
	m.SessionTitle = ""
	m.titleRequested = false
	if info := session.Info(sessDir); info != nil {
		if tStr, _ := info["title"].(string); tStr != "" {
			m.SessionTitle = tStr
			m.titleRequested = true
		}
	}
	m.QueuedPrompts = nil
	m.acquireTUILock(sessDir)
	cmdLvl := m.Doc.CommandLevel
	m.Doc = NewLogDocument(m.Palette, m.docWidth())
	m.syncDocWidths(false)
	m.Doc.CommandLevel = cmdLvl
	m.Doc.ExpandAll = cmdLvl == CommandsExpanded
	m.Doc.MathMode = fhruntime.CfgString(ag.Cfg, "math_mode", "auto")
	m.Doc.MathRendererCmd = fhruntime.CfgString(ag.Cfg, "math_renderer_cmd", "")
	m.appendWelcomeBanner()
	m.replaySessionHistory()
	m.followBottom()
	return nil
}

func (m *Model) openResumeModal() tea.Cmd {
	if m.Backend != nil {
		return m.openBackendResumeModal()
	}
	all := session.AllSessions()
	var opts []SelectOption
	curID := filepath.Base(m.SessDir)
	for _, s := range all {
		id, _ := s["id"].(string)
		if s["archived"] == true {
			continue
		}
		title, _ := s["title"].(string)
		preview, _ := s["preview"].(string)
		turns, _ := s["turns"].(int)
		name := title
		if name == "" {
			name = preview
		}
		if name == "" {
			name = "(untitled)"
		}
		lbl := fmt.Sprintf("%-9s  %3d  %s", id, turns, truncateLabel(name, 46))
		tag := ""
		if id == curID {
			tag = "current"
		} else if s["pinned"] == true {
			tag = "pinned"
		}
		opts = append(opts, SelectOption{
			ID:         id,
			Label:      lbl,
			Tag:        tag,
			Searchable: id + " " + name,
			Value:      s,
		})
	}
	if len(opts) == 0 {
		m.Doc.AppendNotice("No sessions available to resume.", false)
		return nil
	}
	var modal *ModalState
	reopen := func(prevCur int) {
		m.openResumeModal()
		if m.Modal != nil && len(m.Modal.Filtered) > 0 {
			if prevCur >= len(m.Modal.Filtered) {
				prevCur = len(m.Modal.Filtered) - 1
			}
			if prevCur < 0 {
				prevCur = 0
			}
			m.Modal.Cursor = prevCur
			if m.Modal.Filtered[m.Modal.Cursor].Header {
				m.Modal.MoveCursor(1)
			}
		}
	}
	modal = NewSelectModal("resume", "Resume session", "Select a session in your history", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		prevCur := modal.Cursor
		id := act.Option.ID
		d := filepath.Join(session.SessionsDir(), id)
		switch act.Extra {
		case "ctrl+d", "delete":
			if d == m.SessDir {
				m.Doc.AppendNotice("Cannot delete the active session.", false)
				reopen(prevCur)
				return
			}
			if err := session.Trash(d); err != nil {
				m.Doc.AppendNotice("Could not delete "+id+": "+err.Error(), false)
			} else {
				m.Doc.AppendNotice("Moved session "+id+" to trash.", true)
			}
			reopen(prevCur)
		case "ctrl+a":
			toggleSessionFlag(d, "archived")
			m.Doc.AppendNotice("Toggled archive for "+id+".", true)
			reopen(prevCur)
		case "ctrl+p":
			toggleSessionFlag(d, "pinned")
			m.Doc.AppendNotice("Toggled pin for "+id+".", true)
			reopen(prevCur)
		default:
			if d != m.SessDir {
				m.switchSession(d)
			}
		}
	})
	modal.ExtraKeys = map[string]string{"ctrl+p": "pin", "ctrl+a": "archive", "ctrl+d": "delete", "delete": ""}
	modal.ExtraOrder = []string{"ctrl+p", "ctrl+a", "ctrl+d"}
	m.Modal = modal
	return nil
}

func toggleSessionFlag(sessDir, key string) {
	p := filepath.Join(sessDir, "session.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return
	}
	cur, _ := m[key].(bool)
	m[key] = !cur
	_ = session.AtomicWriteJSON(p, m)
}

func (m *Model) openRewindModal() tea.Cmd {
	if !m.backendCaps().SupportsUndo {
		m.backendFeatureNotice("Rewind")
		return nil
	}
	if m.Busy {
		m.Doc.AppendNotice("Stop the current turn before rewinding.", false)
		return nil
	}
	rawMsgs, err := os.ReadFile(filepath.Join(m.SessDir, "messages.json"))
	if err != nil {
		m.Doc.AppendNotice("No message checkpoints in this session.", false)
		return nil
	}
	var records []map[string]any
	if json.Unmarshal(rawMsgs, &records) != nil || len(records) == 0 {
		m.Doc.AppendNotice("No message checkpoints in this session.", false)
		return nil
	}
	var opts []SelectOption
	for i := len(records) - 1; i >= 0; i-- {
		rec := records[i]
		txt, _ := rec["text"].(string)
		commit, _ := rec["commit"].(string)
		tag := "chat"
		if commit != "" {
			tag = "code+chat"
		}
		opts = append(opts, SelectOption{
			ID:     fmt.Sprintf("%d", i),
			Label:  truncateLabel(txt, 54),
			Tag:    tag,
			Detail: fmt.Sprintf("Turn #%d", i+1),
			Value:  rec,
		})
	}
	m.Modal = NewSelectModal("rewind_pick", "Rewind to checkpoint", "Choose a turn to restore", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		rec, _ := act.Option.Value.(map[string]any)
		commit, _ := rec["commit"].(string)
		var scopeOpts []SelectOption
		if commit != "" && m.Snaps != nil && m.Snaps.Disabled == "" {
			diffDetail := ""
			if dr, dErr := m.Snaps.Diff(commit, "", 0, ""); dErr == nil && dr != nil {
				diffDetail = formatRewindDiffSummary(dr.Files)
			} else {
				files, _ := m.Snaps.PreviewRestoreTo(commit)
				diffDetail = fmt.Sprintf("%d files would change", len(files))
			}
			scopeOpts = append(scopeOpts,
				SelectOption{ID: "both", Label: "Conversation & code", Detail: diffDetail, FooterDetail: diffDetail},
				SelectOption{ID: "code", Label: "Code only", Detail: diffDetail, FooterDetail: "Keep conversation, restore files (" + diffDetail + ")"},
			)
		}
		scopeOpts = append(scopeOpts, SelectOption{ID: "conversation", Label: "Conversation only", Detail: "Leave working files untouched"})
		sel := NewSelectModal("rewind_scope", "What should be restored?", act.Option.Label, scopeOpts, false, func(sAct ModalAction) {
			if !sAct.Confirmed || sAct.Option == nil {
				return
			}
			m.applyRewind(rec, sAct.Option.ID)
		})
		sel.ShowDetailStrip = true
		m.Modal = sel
	})
	return nil
}

func formatRewindDiffSummary(files []snapshots.FileChange) string {
	if len(files) == 0 {
		return "no file changes"
	}
	var add, del int
	var names []string
	for i, f := range files {
		add += f.Added
		del += f.Deleted
		if i < 3 {
			names = append(names, filepath.Base(f.Path))
		}
	}
	if len(files) > 3 {
		names = append(names, fmt.Sprintf("+%d more", len(files)-3))
	}
	return fmt.Sprintf("+%d/-%d across %d file(s): %s", add, del, len(files), strings.Join(names, ", "))
}

func (m *Model) openThemeModal() tea.Cmd {
	opts := []SelectOption{
		{ID: "grit", Label: "Millstone Grit", Detail: "Warm charcoal & gritstone ochre", Searchable: "grit millstone warm yorkshire"},
		{ID: "moor", Label: "Pennine Moor", Detail: "Deep peat & heather purple", Searchable: "moor heather peat yorkshire"},
		{ID: "dark", Label: "Dark", Detail: "Default dark palette", Searchable: "dark default"},
		{ID: "light", Label: "Light", Detail: "High-contrast light palette", Searchable: "light"},
		{ID: "auto", Label: "Auto", Detail: "Detect from terminal background", Searchable: "auto detect"},
	}
	for i := range opts {
		if opts[i].ID == m.Palette.Name {
			opts[i].Tag = "active"
		}
	}
	sel := NewSelectModal("theme", "Select theme", "Current: "+m.Palette.Name, opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		_ = session.SaveSetting("theme", act.Option.ID)
		m.Palette = DetectTheme(act.Option.ID)
		m.Doc.SetPalette(m.Palette)
		_ = m.showToast("Theme: "+m.Palette.Name, true, 2*time.Second)
	})
	sel.Compact = true
	m.Modal = sel
	return nil
}

func (m *Model) openCommandPalette() tea.Cmd {
	shortcuts := map[string]string{
		"model":  "Alt+P",
		"rewind": "Esc Esc",
		"help":   "?",
		"quit":   "Ctrl-C×2",
	}
	var opts []SelectOption
	for _, c := range BuiltinSlashCommands {
		if m.Busy && !c.BusyOK {
			continue
		}
		opts = append(opts, SelectOption{
			ID:           c.Name,
			Label:        "/" + c.Name,
			Right:        shortcuts[c.Name],
			FooterDetail: c.Description,
			Searchable:   c.Name + " " + c.Description,
		})
	}
	sel := NewSelectModal("palette", "Command palette", "Filter and run any command", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		m.handleSlashCommand("/" + act.Option.ID)
	})
	sel.ShowDetailStrip = true
	m.Modal = sel
	return nil
}

func (m *Model) applyRewind(rec map[string]any, what string) {
	if what == "code" || what == "both" {
		commit, _ := rec["commit"].(string)
		if commit != "" && m.Snaps != nil && m.Snaps.Disabled == "" {
			if _, err := m.Snaps.RestoreTo(commit, true, false); err != nil {
				m.Doc.AppendNotice("Code restore failed: "+err.Error(), false)
			} else {
				m.Doc.AppendNotice("Restored workspace files to checkpoint.", true)
			}
		}
	}
	if what == "conversation" || what == "both" {
		if countF, ok := rec["transcript"].(float64); ok {
			n := int(countF)
			if n >= 0 && n <= len(m.Agent.Items) {
				m.Agent.Items = m.Agent.Items[:n]
				m.Agent.SaveTranscript(true)
			}
		}
		mathMode, mathCmd, cmdLvl := m.Doc.MathMode, m.Doc.MathRendererCmd, m.Doc.CommandLevel
		m.Doc = NewLogDocument(m.Palette, m.docWidth())
		m.syncDocWidths(false)
		m.Doc.MathMode = mathMode
		m.Doc.MathRendererCmd = mathCmd
		m.Doc.CommandLevel = cmdLvl
		m.Doc.ExpandAll = cmdLvl == CommandsExpanded
		m.appendWelcomeBanner()
		m.Doc.AppendNotice("Rewound conversation to selected turn.", true)
	}
	m.followBottom()
}
