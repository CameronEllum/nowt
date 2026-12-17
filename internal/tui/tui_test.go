package tui

import (
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

func TestThemeAndBrandAndMeter(t *testing.T) {
	dark, ok := ParseOSC11Color("\x1b]11;rgb:1111/1212/1414\x07")
	if !ok || !dark {
		t.Fatalf("expected dark OSC11, got dark=%v ok=%v", dark, ok)
	}
	light, ok := ParseOSC11Color("\x1b]11;rgb:f0f0/f0f0/eeee\x07")
	if !ok || light {
		t.Fatalf("expected light OSC11, got dark=%v ok=%v", light, ok)
	}
	if mode, ok := ParseDEC2031Theme("\x1b[?997;2n"); !ok || mode != "light" {
		t.Fatalf("expected light DEC2031, got %q %v", mode, ok)
	}

	b := Banner(DarkPalette, "0.1.5", []string{"model · openai", "/tmp/work"}, true)
	if len(b) < 6 {
		t.Fatalf("expected >=6 banner rows, got %d", len(b))
	}
	joined := strings.Join(b, "\n")
	if !strings.Contains(joined, BrandName) || !strings.Contains(joined, BrandSlogan) {
		t.Fatalf("banner missing brand/slogan")
	}

	if BarWidth(60, "line") != 0 || BarWidth(120, "wide") != 40 || BarWidth(150, "line") != 32 {
		t.Fatalf("unexpected BarWidth breakpoints")
	}
	for _, kind := range BarKinds {
		cells := BarCells(45, 16, DarkPalette, 0.2, 0.3, 1.0, 0.2, 0.4, 12, kind)
		if len(cells) != 16 {
			t.Fatalf("kind %s expected 16 cells, got %d", kind, len(cells))
		}
	}

	hex := Tint(DarkPalette.Dim, DarkPalette.Accent, 0.5, 0)
	if !strings.HasPrefix(hex, "#") || len(hex) != 7 {
		t.Fatalf("unexpected Tint color: %q", hex)
	}

	slam := NewSlam(0.8, 0.2, "80K -> 20K (-75%)", true)
	slam.T0 = time.Now().Add(-3 * time.Second)
	rows := slam.StageLines(90, DarkPalette, 30, 20, slam.T0.Add(time.Duration(float64(SlamTRAVEL+SlamWAIT+SlamHIT)*float64(time.Second)/SlamFPS)), "block")
	if len(rows) != StageRows {
		t.Fatalf("expected %d slam stage rows, got %d", StageRows, len(rows))
	}
	if !slam.Done(slam.T0.Add(10 * time.Second)) {
		t.Fatalf("expected slam Done() after 10s")
	}
}

func TestLogDocumentBehavior(t *testing.T) {
	doc := NewLogDocument(DarkPalette, 80)
	doc.AppendBanner("0.1.5", []string{"gpt-6.1-sol"}, true)
	u1 := doc.AppendUserBand("First question about the repo", 1)
	if len(doc.UserBandOffsets()) != 1 {
		t.Fatalf("expected 1 user band offset, got %d", len(doc.UserBandOffsets()))
	}

	doc.AppendCommand("rg TODO internal/", "internal/a.go:1: // TODO\n", 0)
	doc.AppendCommand("Get-ChildItem src", "main.go\n", 0)
	doc.AppendCommand("go test ./...", "FAIL: TestFoo\n", 1)
	if doc.Blocks[len(doc.Blocks)-1].Kind != BlockCommandGroup || len(doc.Blocks[len(doc.Blocks)-1].Commands) != 3 {
		t.Fatalf("expected consecutive commands grouped into 1 BlockCommandGroup")
	}
	cmds := doc.Blocks[len(doc.Blocks)-1].Commands
	if cmds[0].Verb != VerbSearch || cmds[1].Verb != VerbList || cmds[2].Verb != VerbRun {
		t.Fatalf("unexpected command classification: %+v", cmds)
	}

	plainFolded := doc.PlainText()
	if !strings.Contains(plainFolded, "3 commands (search 1, list 1, run 1)") || !strings.Contains(plainFolded, "exit 1:") {
		t.Fatalf("expected folded command summary & failed output, got:\n%s", plainFolded)
	}
	if !doc.ToggleExpandAll() {
		t.Fatalf("expected ToggleExpandAll -> true")
	}
	if !strings.Contains(doc.PlainText(), "internal/a.go:1:") {
		t.Fatalf("expected expanded output to show search output")
	}

	doc.AppendReply("Here is **markdown** with `inline_code`.")
	doc.AppendTurnClose(1500*time.Millisecond, true, "")

	hits := doc.SetSearch("inline_code")
	if len(hits) == 0 {
		t.Fatalf("expected search hit for inline_code")
	}
	line, cur, total := doc.NextMatch(1)
	if line < 0 || cur != 1 || total == 0 {
		t.Fatalf("unexpected NextMatch result: line=%d cur=%d total=%d", line, cur, total)
	}

	beforeW := doc.LineCount()
	doc.Reflow(40)
	if doc.LineCount() < beforeW {
		t.Fatalf("expected narrower Reflow to preserve or increase line count")
	}

	sb := doc.ScrollbackPlain(5)
	if strings.Count(sb, "\n") > 4 {
		t.Fatalf("expected ScrollbackPlain(5) <= 5 lines")
	}

	if !doc.DropFrom(u1) {
		t.Fatalf("DropFrom user band failed")
	}
	if doc.LineCount() == 0 || len(doc.UserBandOffsets()) != 0 {
		t.Fatalf("expected banner kept and user turn dropped after DropFrom")
	}
}

func TestInputModelTokensShellAndCompletions(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	inp := NewInputModel(t.TempDir(), false)

	// Large paste collapses into atomic token
	big := strings.Repeat("line\n", 10)
	tok := inp.InsertText(big, true)
	if tok != "[Pasted text #1]" {
		t.Fatalf("expected [Pasted text #1], got %q", tok)
	}
	// Moving left from end of token jumps to token start in one step
	inp.MoveLeft()
	if inp.Pos != 0 {
		t.Fatalf("expected MoveLeft over atomic token to jump to 0, got %d", inp.Pos)
	}
	inp.MoveRight()
	if inp.Pos != len([]rune(tok)) {
		t.Fatalf("expected MoveRight over atomic token to jump to %d, got %d", len([]rune(tok)), inp.Pos)
	}
	inp.Backspace()
	if inp.Value() != "" || len(inp.Tokens) != 0 {
		t.Fatalf("expected single Backspace to delete entire token, got val=%q tokens=%d", inp.Value(), len(inp.Tokens))
	}

	// Image + paste expansion
	inp.InsertText("Check ", false)
	inp.InsertText(big, true)
	inp.AddImage([]byte{0x89, 'P', 'N', 'G'}, "image/png", "shot.png")
	expanded, imgs := inp.Expand()
	if !strings.Contains(expanded, "Check") || !strings.Contains(expanded, "line") || len(imgs) != 1 {
		t.Fatalf("unexpected Expand: text=%q imgs=%d", expanded, len(imgs))
	}

	// Shell mode
	inp.SetValue("!!git status")
	if !inp.IsShellInput() {
		t.Fatalf("expected IsShellInput true for !!git status")
	}

	// 5-tier @ completion
	fi := &FileIndex{Files: []string{"src/deep/app.go", "internal/tui/app.go", "README.md", "cmd/nowt/main.go"}}
	hits := fi.Match("app", 5)
	if len(hits) != 2 || hits[0].Label != "internal/tui/app.go" {
		t.Fatalf("unexpected FileIndex matches: %+v", hits)
	}
	inp.SetValue("inspect @tui")
	inp.RefreshCompletions(fi, AllSlashCompletions("", false))
	if inp.CompKind != "file" || len(inp.Completions) != 1 || inp.Completions[0].Label != "internal/tui/app.go" {
		t.Fatalf("unexpected @ completion: kind=%s hits=%+v", inp.CompKind, inp.Completions)
	}
	if !inp.AcceptCompletion() || !strings.Contains(inp.Value(), "@internal/tui/app.go") {
		t.Fatalf("AcceptCompletion failed: %q", inp.Value())
	}

	// Slash completion + BusyOK + Modal filtering
	inp.SetValue("/mod")
	inp.RefreshCompletions(fi, AllSlashCompletions("", false))
	if inp.CompKind != "slash" || len(inp.Completions) == 0 || inp.Completions[0].Label != "/model" {
		t.Fatalf("unexpected slash completion: %+v", inp.Completions)
	}

	if name, _, ok := ResolveSlashCommand("/exit"); !ok || name != "quit" {
		t.Fatalf("expected /exit -> quit alias, got %q ok=%v", name, ok)
	}
	if !IsSlashBusyOK("status") || IsSlashBusyOK("model") {
		t.Fatalf("unexpected BusyOK flags")
	}

	sel := NewSelectModal("test", "Pick", "Connected providers", []SelectOption{
		{Header: true, Label: "OpenCode Go", Tag: "● connected"},
		{ID: "a", Label: "DeepSeek V4.1 Flash", Right: "$0.14/$0.28", FooterDetail: "deepseek-v4.1-flash · 128K ctx", Searchable: "opencode-go deepseek-v4.1-flash"},
		{Header: true, Label: "OpenAI"},
		{ID: "b", Label: "GPT-6.1 Sol", Right: "$2/$10", FooterDetail: "gpt-6.1-sol", Searchable: "openai gpt-6.1-sol"},
	}, true, nil)
	sel.Compact = false
	sel.ShowDetailStrip = true
	sel.ExtraKeys = map[string]string{"ctrl+a": "all", "ctrl+s": "star", "ctrl+r": "refresh"}
	sel.ExtraOrder = []string{"ctrl+a", "ctrl+s", "ctrl+r"}

	if sel.Cursor != 1 {
		t.Fatalf("expected initial cursor to skip header to index 1, got %d", sel.Cursor)
	}
	r1 := sel.Render(90, 30, DarkPalette)
	for i := 0; i < 10; i++ {
		if r2 := sel.Render(90, 30, DarkPalette); r1 != r2 {
			t.Fatalf("expected 100%% deterministic render (no ctrl hint flicker)")
		}
	}
	if !strings.Contains(r1, "$0.14/$0.28") || !strings.Contains(r1, "deepseek-v4.1-flash · 128K ctx") {
		t.Fatalf("expected price column and focused detail strip in render:\n%s", r1)
	}
	if strings.Contains(r1, "↑/↓ move") || strings.Contains(r1, "Esc cancel") {
		t.Fatalf("expected redundant navigation hints removed from modal footer:\n%s", r1)
	}
	linesBefore := len(strings.Split(r1, "\n"))

	sel.MoveCursor(1)
	if sel.Cursor != 3 {
		t.Fatalf("expected MoveCursor(1) to skip OpenAI header to index 3, got %d", sel.Cursor)
	}
	sel.Filter = "deep"
	sel.ApplyFilter()
	if len(sel.Filtered) != 2 || !sel.Filtered[0].Header || sel.Filtered[1].ID != "a" || sel.Cursor != 1 {
		t.Fatalf("expected matching group header + DeepSeek child, got filtered=%+v cursor=%d", sel.Filtered, sel.Cursor)
	}
	linesAfter := len(strings.Split(sel.Render(90, 30, DarkPalette), "\n"))
	if linesBefore != linesAfter {
		t.Fatalf("expected fixed modal height across filter: before=%d after=%d", linesBefore, linesAfter)
	}
}

func TestStreamReplyAndViewportClipping(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width = 60
	m.Height = 20
	m.Doc.Reflow(m.Width)

	m.Update(agentEventMsg{
		Kind: "stream",
		Data: map[string]any{
			"event": "response.output_text.delta",
			"data":  map[string]any{"delta": "Streamed reply paragraph 1.\n\nParagraph 2."},
		},
	})
	liveView := m.View().Content
	if !strings.Contains(xansi.Strip(liveView), "Streamed reply paragraph 1.") {
		t.Fatalf("expected live streaming reply in View(), got:\n%s", xansi.Strip(liveView))
	}
	for _, ln := range strings.Split(liveView, "\n") {
		if w := xansi.StringWidth(ln); w > m.Width {
			t.Fatalf("expected every rendered line <= %d cols, got %d (%q)", m.Width, w, ln)
		}
	}

	m.Update(turnDoneMsg{
		Status:  "replied",
		Summary: "Streamed reply paragraph 1.\n\nParagraph 2.",
		Dur:     2 * time.Second,
	})
	if m.lastSnap != nil {
		<-m.lastSnap
	}
	plain := m.Doc.PlainText()
	if !strings.Contains(plain, "Streamed reply paragraph 1.") {
		t.Fatalf("expected finalized reply block in Doc:\n%s", plain)
	}
	for _, ln := range strings.Split(plain, "\n") {
		if strings.Contains(ln, "Worked for") && strings.Contains(ln, "Streamed reply") {
			t.Fatalf("expected Worked for close line NOT to repeat reply text, got %q", ln)
		}
	}

	wrapped := WrapText("hello wonderful world wrapping test", 16)
	if len(wrapped) < 2 || wrapped[0] != "hello wonderful" {
		t.Fatalf("expected word-boundary WrapText, got %#v", wrapped)
	}
	doc := NewLogDocument(DarkPalette, 40)
	doc.AppendTurnClose(time.Second, false, "HTTP 400 error because something long failed mid-sentence here")
	for _, ln := range doc.Lines() {
		if w := xansi.StringWidth(ln); w > 40 {
			t.Fatalf("expected wrapped TurnClose line <= 40 cols, got %d (%q)", w, xansi.Strip(ln))
		}
	}
}

func TestMouseDragSelectionHighlightAndRelease(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width = 80
	m.Height = 20
	m.Doc = NewLogDocument(DarkPalette, 80)
	m.Doc.AppendNotice("Select this exact phrase for copying", true)

	_, _, _, vpH := m.layoutChrome()
	scroll := m.effectiveScroll(vpH, m.Doc.LineCount())
	targetY := 0 - scroll

	m.Update(tea.MouseClickMsg{X: 4, Y: targetY, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: 14, Y: targetY, Button: tea.MouseLeft})
	if !m.HasSelection {
		t.Fatalf("expected HasSelection true during drag")
	}
	hl := m.View().Content
	if !strings.Contains(xansi.Strip(hl), "Select this") {
		t.Fatalf("expected highlighted line visible in View")
	}
	// Simulate Windows Terminal / SGR mouse release sending MouseNone
	_, cmd := m.Update(tea.MouseReleaseMsg{X: 14, Y: targetY, Button: tea.MouseNone})
	if m.DragActive {
		t.Fatalf("expected DragActive false after release")
	}
	if cmd == nil {
		t.Fatalf("expected async copy command on non-empty drag release")
	}
	sel := m.Doc.ExtractRange(m.DragStartY, m.DragStartX, m.DragEndY, m.DragEndX)
	if sel != "Select this" {
		t.Fatalf("expected ExtractRange == %q, got %q", "Select this", sel)
	}
}

func TestParseExitFromOutputAndToolEnd(t *testing.T) {
	if got := parseExitFromOutput("FAIL: boom\n[exit 1, 0.2s]"); got != 1 {
		t.Fatalf("expected exit 1 from bracket footer, got %d", got)
	}
	if got := parseExitFromOutput("exit 2 · 0.1s"); got != 2 {
		t.Fatalf("expected exit 2 from status string, got %d", got)
	}

	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Update(agentEventMsg{
		Kind: "tool_end",
		Data: map[string]any{
			"name":   "shell",
			"args":   map[string]any{"command": "false"},
			"result": "boom\n[exit 1, 0.2s]",
		},
	})
	if len(m.Doc.Blocks) == 0 || m.Doc.Blocks[len(m.Doc.Blocks)-1].Kind != BlockCommandGroup {
		t.Fatalf("expected BlockCommandGroup after tool_end")
	}
	last := m.Doc.Blocks[len(m.Doc.Blocks)-1]
	if len(last.Commands) != 1 || last.Commands[0].Exit != 1 {
		t.Fatalf("expected command exit=1 recorded, got %+v", last.Commands)
	}
}

func TestPasteBurstEnterDoesNotSubmit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("paste burst detection is Windows-only; elsewhere bracketed paste sets KeyMsg.Paste")
	}
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width, m.Height = 60, 20
	m.Doc.Reflow(m.Width)

	// A pasted block arrives as a burst of key events: letters, Enter, letters.
	paste := "line one\nline two"
	blocksBefore := len(m.Doc.Blocks)
	for _, r := range paste {
		m.lastKeyAt = time.Now().Add(-2 * time.Millisecond)
		if r == '\n' {
			m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		} else {
			m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
	if got := m.Input.Value(); got != paste {
		t.Fatalf("pasted block should stay in the composer, got %q", got)
	}
	if m.Busy || len(m.Doc.Blocks) > blocksBefore {
		t.Fatalf("pasted newline submitted the prompt: busy=%v blocks %d -> %d", m.Busy, blocksBefore, len(m.Doc.Blocks))
	}

	// A deliberate Enter, well after the burst, submits: the composer is consumed.
	m.lastKeyAt = time.Now().Add(-time.Second)
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.Input.Value() != "" {
		t.Fatalf("deliberate Enter should have submitted and cleared the composer, got %q", m.Input.Value())
	}
}

func TestWhitespacePrefixedSlashCommand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width, m.Height = 60, 20
	m.Doc.Reflow(m.Width)

	// A leading space or newline must not turn a slash command into a model prompt.
	m.Input.SetValue(" /quit")
	m.quitting = false
	m.handleSubmit()
	if !m.quitting {
		t.Fatalf("whitespace-prefixed /quit was not dispatched as a slash command")
	}
	if got := m.Input.Value(); got != "" {
		t.Fatalf("composer should be cleared after the command, got %q", got)
	}
}

func TestBracketedPasteAndSlashCompletionCaching(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width, m.Height = 60, 20
	m.Doc.Reflow(m.Width)

	// Normal typing does not load slash completions.
	for _, r := range "hello world" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.slashCompsValid {
		t.Fatalf("expected slashCompsValid false while typing non-slash text")
	}
	if m.Input.Value() != "hello world" {
		t.Fatalf("unexpected composer value: %q", m.Input.Value())
	}

	// Typing a leading / populates and caches slash completions.
	m.Input.Clear()
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.slashCompsValid || len(m.slashComps) == 0 || m.Input.CompKind != "slash" {
		t.Fatalf("expected cached slash completions on leading '/', valid=%v count=%d kind=%q", m.slashCompsValid, len(m.slashComps), m.Input.CompKind)
	}

	// Bracketed paste collapses large content into an atomic token and preserves newlines on Expand.
	m.Input.Clear()
	big := strings.Repeat("alpha beta gamma\n", 8)
	m.Update(tea.PasteMsg{Content: big})
	if got := m.Input.Value(); got != "[Pasted text #1]" {
		t.Fatalf("expected [Pasted text #1], got %q", got)
	}
	expanded, _ := m.Input.Expand()
	if expanded != strings.TrimSpace(big) {
		t.Fatalf("expected Expand to restore full paste, got %q", expanded)
	}

	// RenderLines with batched styling preserves plain text and width bounds with tokens and wrapping.
	m.Input.InsertText(" check 日本語", false)
	rendered := m.Input.RenderLines(40, DarkPalette, "placeholder", true)
	joined := xansi.Strip(strings.Join(rendered, "\n"))
	if !strings.Contains(joined, "[Pasted text #1] check 日本語") {
		t.Fatalf("expected rendered composer to contain token and text, got:\n%s", joined)
	}
	for _, ln := range rendered {
		if w := xansi.StringWidth(ln); w > 40 {
			t.Fatalf("expected rendered composer line <= 40 cols, got %d (%q)", w, xansi.Strip(ln))
		}
	}

	// Paste into secret modal strips trailing/embedded newlines.
	m.Modal = NewAskModal("key", "API Key", "Enter key", "", true, nil)
	m.Update(tea.PasteMsg{Content: "sk-test-123\r\n"})
	if m.Modal.Input != "sk-test-123" {
		t.Fatalf("expected secret modal paste stripped of newlines, got %q", m.Modal.Input)
	}
}

func TestConcurrentFooterAndMetaAccess(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["context_window"] = 100000
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.Width, m.Height = 100, 30
	m.Doc.Reflow(m.Width)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			ag.SetMeta("turn", i)
			ag.Account(&fhruntime.Response{
				Usage: fhruntime.Usage{InputTokens: 10000, OutputTokens: 5000},
			})
			ag.SetCfg("reasoning_effort", "high")
			ag.SaveMeta()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_ = m.renderFooter()
			_, _, _, _ = m.layoutChrome()
			m.showStatus()
			m.showUsage()
		}
	}()
	wg.Wait()

	footer := xansi.Strip(m.renderFooter())
	if !strings.Contains(footer, "15.0K (15%)") {
		t.Fatalf("expected 15.0K (15%%) in footer after Account(), got %q", footer)
	}
}

func TestDelineatedUserAndReplyBars(t *testing.T) {
	doc := NewLogDocument(DarkPalette, 80)
	doc.AppendUserBand("hi", 1)
	doc.AppendCommand("echo ok", "ok", 0)
	doc.AppendReply("Hi! What can I help you with?")
	doc.AppendTurnClose(3500*time.Millisecond, true, "")

	plain := doc.PlainText()
	if strings.Contains(plain, "├─") || strings.Contains(plain, "╰─") {
		t.Fatalf("expected tree connectors removed, got:\n%s", plain)
	}

	var userLine, cmdLine, replyLine, closeLine string
	for i, ln := range strings.Split(plain, "\n") {
		switch {
		case strings.Contains(ln, "hi"):
			userLine = ln
		case strings.Contains(ln, "Run echo ok"):
			cmdLine = doc.Lines()[i]
		case strings.Contains(ln, "Hi! What can I help you with?"):
			replyLine = doc.Lines()[i]
		case strings.Contains(ln, "4s"):
			closeLine = doc.Lines()[i]
		}
	}
	if !strings.HasPrefix(userLine, "    hi") {
		t.Fatalf("expected plain user line to align cleanly at '    hi', got %q", userLine)
	}
	wantUserBar := " " + lipgloss.NewStyle().Background(lipgloss.Color(DarkPalette.Band)).Foreground(lipgloss.Color(DarkPalette.Code)).Render("▌")
	var styledUserLine, styledTopLine, styledBotLine string
	for i, ln := range strings.Split(plain, "\n") {
		if strings.Contains(ln, "hi") {
			styledTopLine = doc.Lines()[i-1]
			styledUserLine = doc.Lines()[i]
			styledBotLine = doc.Lines()[i+1]
			break
		}
	}
	if !strings.HasPrefix(styledUserLine, wantUserBar) {
		t.Fatalf("expected user card to use blue ▌ LHS bar on Band bg, got %q", styledUserLine)
	}
	if !strings.Contains(xansi.Strip(styledTopLine), "▖▄▄") || !strings.Contains(xansi.Strip(styledBotLine), "▘▀▀") {
		t.Fatalf("expected half-height ▄/▀ edges on user card, got top=%q bot=%q", xansi.Strip(styledTopLine), xansi.Strip(styledBotLine))
	}
	for name, styled := range map[string]string{"command": cmdLine, "reply": replyLine, "turn_close": closeLine} {
		stripped := xansi.Strip(styled)
		wantPref := "  "
		if name == "command" {
			wantPref = "    "
		}
		if strings.Contains(stripped, "┃") || strings.Contains(stripped, "▌") || !strings.HasPrefix(stripped, wantPref) {
			t.Fatalf("expected %s to start with %q without bar, got %q", name, wantPref, stripped)
		}
	}

	// Verify live command description in activity indicator and turnCloseSummary formatting.
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["context_window"] = 100000
	ag.Account(&fhruntime.Response{Usage: fhruntime.Usage{InputTokens: 10000, OutputTokens: 5000}})
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	m.handleAgentEvent("tool_start", map[string]any{
		"name": "shell",
		"args": map[string]any{"description": "Run unit tests", "command": "go test ./..."},
	})
	if m.Activity != "Run unit tests" {
		t.Fatalf("expected live activity from description, got %q", m.Activity)
	}
	if sum := m.turnCloseSummary(); !strings.Contains(sum, "15.0K (15%)") {
		t.Fatalf("expected context summary in turnCloseSummary, got %q", sum)
	}

	inp := NewInputModel(t.TempDir(), false)
	inp.SetValue("hello")
	comp := inp.RenderLinesWithMeta(80, DarkPalette, "Ask", true, ComposerMeta{
		Mode:     "Nowt",
		Model:    "DeepSeek V4.1 Flash",
		Provider: "OpenCode Go",
		Effort:   "high",
	})
	for _, ln := range comp {
		if w := xansi.StringWidth(ln); w > 80 {
			t.Fatalf("composer line exceeded width 80 (%d): %q", w, xansi.Strip(ln))
		}
	}
	if len(comp) != 5 {
		t.Fatalf("expected 5 composer rows (top half, input, spacer, attrs, bottom half), got %d", len(comp))
	}
	if !strings.HasPrefix(xansi.Strip(comp[0]), " ▖▄▄") || !strings.HasPrefix(xansi.Strip(comp[4]), " ▘▀▀") {
		t.Fatalf("expected half-height ▄/▀ edges on composer, got top=%q bot=%q", xansi.Strip(comp[0]), xansi.Strip(comp[4]))
	}
	if strings.TrimSpace(strings.TrimPrefix(xansi.Strip(comp[2]), " ▌")) != "" {
		t.Fatalf("expected blank spacer row between input and attributes, got %q", xansi.Strip(comp[2]))
	}
	if !strings.Contains(xansi.Strip(comp[3]), "Nowt · DeepSeek V4.1 Flash OpenCode Go · high") {
		t.Fatalf("expected OpenCode-style model attributes row, got %q", xansi.Strip(comp[3]))
	}
	if !strings.HasPrefix(xansi.Strip(comp[1]), " ▌  ") {
		t.Fatalf("expected composer to have LHS ' ▌  ' bar, got %q", xansi.Strip(comp[1]))
	}
}

func TestMaxLineWidthConfigAndSlashCommand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	if m.MaxLineWidth != 120 {
		t.Fatalf("expected default MaxLineWidth 120, got %d", m.MaxLineWidth)
	}

	m.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	if m.Doc.Width != 120 {
		t.Fatalf("expected conversation doc width capped at 120, got %d", m.Doc.Width)
	}
	compLines, _, footerLine, _ := m.layoutChrome()
	if got := xansi.StringWidth(compLines[0]); got != 199 {
		t.Fatalf("expected composer card to stay full width (199 with left margin), got %d", got)
	}
	if got := xansi.StringWidth(footerLine); got != 200 {
		t.Fatalf("expected footer to stay full width (200), got %d", got)
	}

	m.handleSlashCommand("/width 80")
	if m.MaxLineWidth != 80 || m.Doc.Width != 80 {
		t.Fatalf("expected /width 80 to update MaxLineWidth and Doc.Width, got max=%d doc=%d", m.MaxLineWidth, m.Doc.Width)
	}
	settings := session.LoadSettings()
	if got := fhruntime.CfgInt(settings, "max_line_width", -1); got != 80 {
		t.Fatalf("expected global max_line_width saved as 80, got %d", got)
	}

	m.handleSlashCommand("/width off")
	if m.MaxLineWidth != 0 || m.Doc.Width != 200 {
		t.Fatalf("expected /width off to uncap width to 200, got max=%d doc=%d", m.MaxLineWidth, m.Doc.Width)
	}

	m.handleSlashCommand("/width default")
	if m.MaxLineWidth != 120 || m.Doc.Width != 120 {
		t.Fatalf("expected /width default to restore 120, got max=%d doc=%d", m.MaxLineWidth, m.Doc.Width)
	}
}
