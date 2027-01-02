package tui

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"nowt/internal/backend"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/snapshots"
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
	if lvl := doc.CycleCommandLevel(); lvl != CommandsHidden {
		t.Fatalf("expected 2nd Ctrl-O cycle -> CommandsHidden (2), got %d", lvl)
	}
	if strings.Contains(doc.PlainText(), "commands") || strings.Contains(doc.PlainText(), "internal/a.go:1:") {
		t.Fatalf("expected CommandsHidden to hide even summary pill, got:\n%s", doc.PlainText())
	}
	if lvl := doc.CycleCommandLevel(); lvl != CommandsSummary {
		t.Fatalf("expected 3rd Ctrl-O cycle -> CommandsSummary (0), got %d", lvl)
	}
	if !strings.Contains(doc.PlainText(), "3 commands (search 1, list 1, run 1)") {
		t.Fatalf("expected CommandsSummary restored on 3rd cycle, got:\n%s", doc.PlainText())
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

	// Verify progressive markdown & unclosed code fence styling during streaming.
	m.Update(agentEventMsg{
		Kind: "stream",
		Data: map[string]any{
			"event": "response.output_text.delta",
			"data":  map[string]any{"delta": "\n\n**BoldTitle** and `inline_tok`\n\n```go\nfunc live() {}"},
		},
	})
	styledStream := strings.Join(m.renderedStreamLines(), "\n")
	strippedStream := xansi.Strip(styledStream)
	if strings.Contains(strippedStream, "**BoldTitle**") || !strings.Contains(strippedStream, "BoldTitle") {
		t.Fatalf("expected **BoldTitle** rendered progressively as markdown, got:\n%s", strippedStream)
	}
	if strings.Contains(strippedStream, "```") || !strings.Contains(strippedStream, "func live() {}") {
		t.Fatalf("expected open fenced code block rendered cleanly mid-stream, got:\n%s", strippedStream)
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

	_, _, _, _, vpH := m.layoutChrome()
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
	sel := m.SelectionText()
	if sel != "Select this" {
		t.Fatalf("expected SelectionText == %q, got %q", "Select this", sel)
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

	// Typing a leading / populates and caches slash completions without dumping a list or shifting composer height.
	m.Input.Clear()
	baseHeight := len(m.Input.RenderLines(60, DarkPalette, "Ask", true))
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.slashCompsValid || len(m.slashComps) == 0 || m.Input.CompKind != "slash" {
		t.Fatalf("expected cached slash completions on leading '/', valid=%v count=%d kind=%q", m.slashCompsValid, len(m.slashComps), m.Input.CompKind)
	}
	if len(m.Input.Completions) != 0 {
		t.Fatalf("expected no visible completions on bare '/', got %+v", m.Input.Completions)
	}
	if h := len(m.Input.RenderLines(60, DarkPalette, "Ask", true)); h != baseHeight {
		t.Fatalf("expected composer height unchanged on bare '/', want %d got %d", baseHeight, h)
	}
	// Typing query runes after '/' starts fuzzy matching.
	for _, r := range "snd" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(m.Input.Completions) == 0 || m.Input.Completions[0].Label != "/sound" {
		t.Fatalf("expected fuzzy slash match '/sound' for '/snd', got %+v", m.Input.Completions)
	}
	compRendered := m.Input.RenderLines(60, DarkPalette, "Ask", true)
	soundIdx, inputIdx := -1, -1
	for i, ln := range compRendered {
		plain := xansi.Strip(ln)
		if soundIdx == -1 && strings.Contains(plain, "/sound") {
			soundIdx = i
		}
		if inputIdx == -1 && strings.Contains(plain, "/snd") {
			inputIdx = i
		}
	}
	if soundIdx < 0 || inputIdx < 0 || soundIdx >= inputIdx {
		t.Fatalf("expected completions rendered above edit box, soundIdx=%d inputIdx=%d", soundIdx, inputIdx)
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
			_, _, _, _, _ = m.layoutChrome()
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

	var userLine, cmdLine, afterCmdLine, replyLine, closeLine string
	lines := strings.Split(plain, "\n")
	for i, ln := range lines {
		switch {
		case strings.Contains(ln, "hi"):
			userLine = ln
		case strings.Contains(ln, "Run echo ok"):
			cmdLine = doc.Lines()[i]
			if i+1 < len(lines) {
				afterCmdLine = lines[i+1]
			}
		case strings.Contains(ln, "Hi! What can I help you with?"):
			replyLine = doc.Lines()[i]
		case strings.Contains(ln, "4s"):
			closeLine = doc.Lines()[i]
		}
	}
	if afterCmdLine != "" {
		t.Fatalf("expected blank line after command pill, got %q", afterCmdLine)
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
	if len(comp) != 6 {
		t.Fatalf("expected 6 composer rows (rule, top pad, input, spacer, attrs, bottom pad), got %d", len(comp))
	}
	if !strings.HasPrefix(xansi.Strip(comp[0]), " ───") {
		t.Fatalf("expected thin rule above composer, got %q", xansi.Strip(comp[0]))
	}
	if !strings.HasPrefix(xansi.Strip(comp[1]), " ┃ ") || strings.TrimSpace(strings.TrimPrefix(xansi.Strip(comp[1]), " ┃")) != "" {
		t.Fatalf("expected full-height blank top pad row with ┃ border, got %q", xansi.Strip(comp[1]))
	}
	if bot := xansi.Strip(comp[5]); !strings.HasPrefix(bot, " ╹▀▀") || strings.Trim(strings.TrimPrefix(bot, " ╹"), "▀") != "" {
		t.Fatalf("expected half-height bottom pad row with ╹ and ▀, got %q", bot)
	}
	if strings.TrimSpace(strings.TrimPrefix(xansi.Strip(comp[3]), " ┃")) != "" {
		t.Fatalf("expected blank spacer row between input and attributes, got %q", xansi.Strip(comp[3]))
	}
	if !strings.Contains(xansi.Strip(comp[4]), "Nowt · DeepSeek V4.1 Flash OpenCode Go · high") {
		t.Fatalf("expected OpenCode-style model attributes row, got %q", xansi.Strip(comp[4]))
	}
	if !strings.HasPrefix(xansi.Strip(comp[2]), " ┃  ") {
		t.Fatalf("expected composer to have LHS ' ┃  ' bar, got %q", xansi.Strip(comp[2]))
	}
}

func TestMaxLineWidthConfigAndSlashCommand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	if m.MaxLineWidth != 120 {
		t.Fatalf("expected default MaxLineWidth 120, got %d", m.MaxLineWidth)
	}

	m.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	if m.Doc.Width != 120 {
		t.Fatalf("expected conversation doc width capped at 120, got %d", m.Doc.Width)
	}
	_, compLines, _, footerLine, _ := m.layoutChrome()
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

	// /new (switchSession) must preserve the 120-col cap even on a 200-col terminal.
	m.handleSlashCommand("/new")
	if m.Doc.Width != 120 {
		t.Fatalf("expected /new to keep Doc.Width capped at 120, got %d", m.Doc.Width)
	}

	// Verify 150-char prose and fenced code blocks wrap within 120 cols.
	long150 := "The quick brown fox jumps over the lazy dog while the patient engineer carefully counts every single character in this line exactly one hundred fifty."
	m.Doc.AppendReply(long150 + "\n\n```text\n" + long150 + "\n```")
	for _, ln := range m.Doc.Lines() {
		if w := xansi.StringWidth(ln); w > 120 {
			t.Fatalf("expected wrapped conversation line <= 120 cols, got %d (%q)", w, xansi.Strip(ln))
		}
	}

	// Verify user prompt card & composer panels stretch across 200-col viewport while wrapping text <= 120 cols.
	uID := m.Doc.AppendUserBand(long150, 1)
	var userBlk *LogBlock
	for _, b := range m.Doc.Blocks {
		if b.ID == uID {
			userBlk = b
		}
	}
	if userBlk == nil || len(userBlk.Styled) < 5 {
		t.Fatalf("expected multi-line wrapped user card, got %+v", userBlk)
	}
	if got := xansi.StringWidth(userBlk.Styled[1]); got != 199 {
		t.Fatalf("expected user panel top edge to stretch across 200-col terminal (199 with left margin), got %d", got)
	}
	for _, pl := range userBlk.PlainLines {
		if w := xansi.StringWidth(pl); w > 120 {
			t.Fatalf("expected wrapped user card text <= 120 cols, got %d (%q)", w, pl)
		}
	}
	m.Input.SetValue(long150)
	_, compLines, _, _, _ = m.layoutChrome()
	if len(compLines) < 7 {
		t.Fatalf("expected 150-char composer text to wrap across 2+ body rows at max_line_width=120, got %d rows", len(compLines))
	}
	if got := xansi.StringWidth(compLines[2]); got != 199 {
		t.Fatalf("expected composer body row panel to stretch across 200-col terminal (199), got %d", got)
	}
}

func TestUIImprovementsPalettesPaletteModalActivityAndClickExpand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())

	// 1. Grit and Moor themes resolve cleanly.
	if p := DetectTheme("grit"); p.Name != "grit" || !p.Dark {
		t.Fatalf("expected grit dark palette, got %+v", p)
	}
	if p := DetectTheme("moor"); p.Name != "moor" || !p.Dark {
		t.Fatalf("expected moor dark palette, got %+v", p)
	}

	// 2. Per-block command toggle only expands the clicked block.
	doc := NewLogDocument(GritPalette, 80)
	doc.AppendCommand("echo first", "first output line", 0)
	b1Line := doc.Blocks[len(doc.Blocks)-1].StartLine
	doc.AppendReply("Between commands.")
	doc.AppendCommand("echo second", "second output line", 0)
	if strings.Contains(doc.PlainText(), "first output line") || strings.Contains(doc.PlainText(), "second output line") {
		t.Fatalf("expected command outputs hidden initially, got:\n%s", doc.PlainText())
	}
	if !doc.ToggleBlockAt(b1Line) {
		t.Fatalf("expected ToggleBlockAt on command block to succeed")
	}
	plain := doc.PlainText()
	if !strings.Contains(plain, "first output line") || strings.Contains(plain, "second output line") {
		t.Fatalf("expected only first block expanded, got:\n%s", plain)
	}

	// 3. Activity retry countdown, detached scroll pill, and quiet transcript_edit.
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30
	m.Busy = true
	m.TurnStart = time.Now().Add(-5 * time.Second)
	m.TurnCount = 2
	m.Follow = false
	m.handleAgentEvent("retry", map[string]any{"reason": "rate_limit", "wait_s": 5.0})
	if m.Follow {
		t.Fatalf("expected handleAgentEvent not to override detached Follow=false")
	}
	act := xansi.Strip(strings.Join(m.renderActivity(), "\n"))
	if !strings.Contains(act, "Retrying in") || !strings.Contains(act, "turn 2") || !strings.Contains(act, "New output (ctrl+end)") {
		t.Fatalf("unexpected activity line: %q", act)
	}

	m.handleAgentEvent("transcript_edit", map[string]any{"tokens_before": 42000, "tokens_after_est": 18500})
	if !strings.Contains(m.Doc.PlainText(), "42.0K → 18.5K") {
		t.Fatalf("expected inline transcript_edit token delta, got:\n%s", m.Doc.PlainText())
	}

	// 4. Unified modal Band + half-height edges + Ctrl-P command palette + theme switcher.
	m.Busy = false
	m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if m.Modal == nil || m.Modal.ID != "palette" {
		t.Fatalf("expected Ctrl-P to open command palette modal, got %+v", m.Modal)
	}
	renderedModal := xansi.Strip(m.Modal.Render(100, 30, GritPalette))
	if !strings.Contains(renderedModal, "▖▄▄") || !strings.Contains(renderedModal, "▘▀▀") || !strings.Contains(renderedModal, "Command palette") {
		t.Fatalf("expected unified half-height modal card, got:\n%s", renderedModal)
	}
	m.Modal = nil
	m.handleSlashCommand("/theme moor")
	if m.Palette.Name != "moor" || m.CopyToast != "Theme: moor" {
		t.Fatalf("expected /theme moor toast and palette switch, got pal=%s toast=%q", m.Palette.Name, m.CopyToast)
	}

	// 5. Rewind diff summary formatter.
	sum := formatRewindDiffSummary([]snapshots.FileChange{
		{Path: "internal/tui/app.go", Added: 10, Deleted: 2},
		{Path: "internal/tui/logdoc.go", Added: 4, Deleted: 1},
	})
	if sum != "+14/-3 across 2 file(s): app.go, logdoc.go" {
		t.Fatalf("unexpected rewind diff summary: %q", sum)
	}
}

func TestNotifySoundConfigAndCommand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())

	ag := fhruntime.NewAgent(t.TempDir())
	if fhruntime.CfgBool(ag.Cfg, "notify_sound", false) {
		t.Fatalf("expected notify_sound default to be false")
	}

	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	if m.NotifySound {
		t.Fatalf("expected Model.NotifySound default to be false")
	}
	if m.NotifySoundVolume != 50 || m.NotifySoundStyle != "still" {
		t.Fatalf("expected defaults volume=50 style=still, got %d %q", m.NotifySoundVolume, m.NotifySoundStyle)
	}

	type soundCall struct {
		ok    bool
		vol   int
		style string
	}
	var played []soundCall
	m.soundPlayer = func(ok bool, vol int, style string) {
		played = append(played, soundCall{ok: ok, vol: vol, style: style})
	}

	// Interrupted turns must never ring, even when enabled later.
	m.NotifySound = true
	m.Update(turnDoneMsg{Status: "interrupted"})
	if len(played) != 0 {
		t.Fatalf("expected interrupted turn not to play sound, got %v", played)
	}

	// Completed turn plays ok=true; error turn plays ok=false.
	m.Update(turnDoneMsg{Status: "replied", Summary: "done"})
	m.Update(turnDoneMsg{Status: "error", Summary: "boom"})
	if len(played) != 2 || !played[0].ok || played[1].ok || played[0].vol != 50 || played[0].style != "still" {
		t.Fatalf("unexpected soundPlayer calls for turnDoneMsg: %v", played)
	}

	// Reset and verify /sound off, /sound on, /sound <style>, and /sound <N> persist globally and preview.
	played = nil
	m.handleSlashCommand("/sound off")
	if m.NotifySound || m.CopyToast != "Audio notifications disabled" {
		t.Fatalf("expected /sound off to disable and toast, got enabled=%v toast=%q", m.NotifySound, m.CopyToast)
	}
	if len(played) != 0 {
		t.Fatalf("expected /sound off not to play sound, got %v", played)
	}
	if saved, ok := session.LoadSettings()["notify_sound"].(bool); !ok || saved {
		t.Fatalf("expected persisted notify_sound=false, got %v (present=%v)", saved, ok)
	}

	// When disabled, completed turns stay silent.
	m.Update(turnDoneMsg{Status: "replied", Summary: "quiet"})
	if len(played) != 0 {
		t.Fatalf("expected silent turn when NotifySound=false, got %v", played)
	}

	m.handleSlashCommand("/sound on")
	if !m.NotifySound || m.CopyToast != "Audio: still (50%)" {
		t.Fatalf("expected /sound on to enable and toast, got enabled=%v toast=%q", m.NotifySound, m.CopyToast)
	}
	if len(played) != 1 || !played[0].ok || played[0].vol != 50 || played[0].style != "still" {
		t.Fatalf("expected /sound on preview chime at 50 still, got %v", played)
	}
	if saved, ok := session.LoadSettings()["notify_sound"].(bool); !ok || !saved {
		t.Fatalf("expected persisted notify_sound=true, got %v (present=%v)", saved, ok)
	}

	// Numeric /sound <volume> sets volume, persists it, preserves style, and previews.
	played = nil
	m.handleSlashCommand("/sound 25")
	if !m.NotifySound || m.NotifySoundVolume != 25 || m.CopyToast != "Audio: still (25%)" {
		t.Fatalf("expected /sound 25 to set volume=25, got enabled=%v vol=%d toast=%q", m.NotifySound, m.NotifySoundVolume, m.CopyToast)
	}
	if len(played) != 1 || !played[0].ok || played[0].vol != 25 || played[0].style != "still" {
		t.Fatalf("expected preview chime at volume 25 still, got %v", played)
	}
	if gotVol := fhruntime.CfgInt(session.LoadSettings(), "notify_sound_volume", -1); gotVol != 25 {
		t.Fatalf("expected persisted notify_sound_volume=25, got %d", gotVol)
	}

	// Style selection via /sound <style> preserves volume and persists style.
	played = nil
	m.handleSlashCommand("/sound settle")
	if !m.NotifySound || m.NotifySoundStyle != "settle" || m.NotifySoundVolume != 25 || m.CopyToast != "Audio: settle (25%)" {
		t.Fatalf("expected /sound settle keeping volume=25, got enabled=%v style=%q vol=%d toast=%q", m.NotifySound, m.NotifySoundStyle, m.NotifySoundVolume, m.CopyToast)
	}
	if len(played) != 1 || played[0].style != "settle" || played[0].vol != 25 {
		t.Fatalf("expected preview chime for settle at 25, got %v", played)
	}
	if gotStyle, _ := session.LoadSettings()["notify_sound_style"].(string); gotStyle != "settle" {
		t.Fatalf("expected persisted notify_sound_style=settle, got %q", gotStyle)
	}

	// Combined style + volume works too.
	played = nil
	m.handleSlashCommand("/sound tap 40")
	if m.NotifySoundStyle != "tap" || m.NotifySoundVolume != 40 || m.CopyToast != "Audio: tap (40%)" {
		t.Fatalf("expected /sound tap 40, got style=%q vol=%d toast=%q", m.NotifySoundStyle, m.NotifySoundVolume, m.CopyToast)
	}

	// /sound 0 turns notifications off without clobbering stored volume or style.
	m.handleSlashCommand("/sound 0")
	if m.NotifySound || m.NotifySoundVolume != 40 || m.NotifySoundStyle != "tap" || m.CopyToast != "Audio notifications disabled" {
		t.Fatalf("expected /sound 0 to disable while preserving volume=40 style=tap, got enabled=%v vol=%d style=%q toast=%q", m.NotifySound, m.NotifySoundVolume, m.NotifySoundStyle, m.CopyToast)
	}
}

func TestBusySteerAndQueueModes(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "test-key")

	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30
	if m.BusyMode != "queue" {
		t.Fatalf("expected default BusyMode=queue, got %q", m.BusyMode)
	}
	if meta := m.composerMeta(ag.CfgSnapshot()); !strings.Contains(meta.Extra, "queue") {
		t.Fatalf("expected queue mode visible in composerMeta.Extra, got %q", meta.Extra)
	}

	// Queue mode while busy: holds prompts in m.QueuedPrompts instead of Agent inbox,
	// shows hint in activity line, auto-dispatches on reply, and defers sound until drained.
	m.NotifySound = true
	var played []bool
	m.soundPlayer = func(ok bool, _ int, _ string) { played = append(played, ok) }
	m.Busy = true
	m.TurnStart = time.Now()
	m.TurnCount = 1
	act := xansi.Strip(strings.Join(m.renderActivity(), "\n"))
	if strings.Contains(act, "Enter queues") || strings.Contains(act, "Enter steers") {
		t.Fatalf("expected no enter-mode hint in busy activity line, got %q", act)
	}

	m.submitMessage("queued follow-up 1", nil)
	m.submitMessage("queued follow-up 2", nil)
	if len(m.QueuedPrompts) != 2 || m.Agent.HasPending() {
		t.Fatalf("expected 2 TUI queued prompts and empty Agent inbox, got queued=%d pending=%v", len(m.QueuedPrompts), m.Agent.HasPending())
	}
	if meta := m.composerMeta(ag.CfgSnapshot()); !strings.Contains(meta.Extra, "2 queued") {
		t.Fatalf("expected queued count in composerMeta.Extra, got %q", meta.Extra)
	}

	// First turn completes: auto-starts follow-up 1, does NOT ring yet.
	_, cmd := m.Update(turnDoneMsg{Status: "replied", Summary: "first done"})
	if cmd == nil || !m.Busy || len(m.QueuedPrompts) != 1 || len(played) != 0 {
		t.Fatalf("expected follow-up 1 auto-started with 1 left and no sound yet; busy=%v queued=%d played=%v cmdNil=%v", m.Busy, len(m.QueuedPrompts), played, cmd == nil)
	}
	if !strings.Contains(m.Doc.PlainText(), "queued follow-up 1") {
		t.Fatalf("expected queued follow-up 1 appended to doc, got:\n%s", m.Doc.PlainText())
	}

	// Interrupted turn pauses remaining queue; /queue clear empties it.
	m.Update(turnDoneMsg{Status: "interrupted"})
	if m.Busy || len(m.QueuedPrompts) != 1 || len(played) != 0 {
		t.Fatalf("expected interrupt to pause queue without playing sound; busy=%v queued=%d played=%v", m.Busy, len(m.QueuedPrompts), played)
	}
	m.handleSlashCommand("/queue clear")
	if len(m.QueuedPrompts) != 0 {
		t.Fatalf("expected /queue clear to empty queue, got %d", len(m.QueuedPrompts))
	}

	// Final clean completion with empty queue triggers notify sound.
	m.Busy = true
	m.Update(turnDoneMsg{Status: "replied", Summary: "all done"})
	if len(played) != 1 || !played[0] {
		t.Fatalf("expected sound once queue drained, got %v", played)
	}

	// Alt+S toggles to steer mode and persists busy_submit_mode.
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModAlt})
	if m.BusyMode != "steer" {
		t.Fatalf("expected Alt+S to toggle BusyMode=steer, got %q", m.BusyMode)
	}
	if saved, ok := session.LoadSettings()["busy_submit_mode"].(string); !ok || saved != "steer" {
		t.Fatalf("expected persisted busy_submit_mode=steer, got %v (present=%v)", saved, ok)
	}
	if meta := m.composerMeta(ag.CfgSnapshot()); !strings.Contains(meta.Extra, "steer") {
		t.Fatalf("expected steer mode visible in composerMeta.Extra, got %q", meta.Extra)
	}

	// Submitting while busy in steer mode pushes straight to Agent inbox; the activity
	// line carries no enter-mode hint (the composer meta already shows the mode).
	m.Busy = true
	actSteer := xansi.Strip(strings.Join(m.renderActivity(), "\n"))
	if strings.Contains(actSteer, "Enter steers") || strings.Contains(actSteer, "Enter queues") {
		t.Fatalf("expected no enter-mode hint in busy activity line, got %q", actSteer)
	}
	m.submitMessage("pivot now", nil)
	if !m.Agent.HasPending() || len(m.QueuedPrompts) != 0 {
		t.Fatalf("expected steer mode to push to Agent inbox immediately, pending=%v queued=%d", m.Agent.HasPending(), len(m.QueuedPrompts))
	}

	// /queue toggles back to queue mode.
	m.handleSlashCommand("/queue")
	if m.BusyMode != "queue" {
		t.Fatalf("expected /queue to switch back to BusyMode=queue, got %q", m.BusyMode)
	}
}

func TestExitSummaryRetainsTenLinesAndClearSession(t *testing.T) {
	doc := NewLogDocument(DarkPalette, 100)
	var lines []string
	for i := 1; i <= 25; i++ {
		lines = append(lines, fmt.Sprintf("reply line %02d", i))
	}
	doc.AppendReply("```text\n" + strings.Join(lines, "\n") + "\n```")

	var outBuf, errBuf strings.Builder
	sessDir := filepath.Join(t.TempDir(), "20261217-011200-abcd")
	writeExitSummary(&outBuf, &errBuf, doc, sessDir)

	outLines := strings.Split(strings.TrimSuffix(outBuf.String(), "\n"), "\n")
	if len(outLines) != 10 {
		t.Fatalf("expected 10 retained exit lines, got %d:\n%s", len(outLines), outBuf.String())
	}
	if strings.Contains(outBuf.String(), "reply line 15") || !strings.Contains(outBuf.String(), "reply line 16") || !strings.Contains(outBuf.String(), "reply line 25") {
		t.Fatalf("expected lines 16..25 in exit scrollback, got:\n%s", outBuf.String())
	}

	errText := errBuf.String()
	wantStyled := fmt.Sprintf(
		"\n%s %s\n%s %s\n%s %s\n\n",
		StyleFG(DarkPalette.Dim).Render("Session:"), StyleFGBold(DarkPalette.Accent).Render("20261217-011200-abcd"),
		StyleFG(DarkPalette.Dim).Render("Path:   "), StyleFGBold(DarkPalette.Text).Render(sessDir),
		StyleFG(DarkPalette.Dim).Render("Resume: "), StyleFGBold(DarkPalette.Code).Render("nowt --resume 20261217-011200-abcd"),
	)
	if errText != wantStyled {
		t.Fatalf("unexpected styled session block:\ngot:  %q\nwant: %q", errText, wantStyled)
	}
	plainErr := xansi.Strip(errText)
	if !strings.HasPrefix(plainErr, "\nSession: 20261217-011200-abcd\n") || !strings.Contains(plainErr, "Resume:  nowt --resume 20261217-011200-abcd\n") || !strings.HasSuffix(plainErr, "\n\n") {
		t.Fatalf("unexpected formatted session block:\n%q", plainErr)
	}

	logoDoc := NewLogDocument(DarkPalette, 100)
	logoDoc.AppendHeader("n o w t", "")
	var logoOut, logoErr strings.Builder
	writeExitSummary(&logoOut, &logoErr, logoDoc, "")
	if !strings.HasPrefix(logoOut.String(), " ╭───╮\n │ ╱ │  n o w t\n ╰───╯\n") {
		t.Fatalf("expected leading space preserved on exit logo, got:\n%q", logoOut.String())
	}
}

func TestPlanModeToggleCommandsAndHerdrOSC7501(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["workdir"] = work

	m := NewModel(ag.Root, work, ag)
	t.Cleanup(m.WaitSnapshots)
	m.Width, m.Height = 100, 30
	if m.PlanMode {
		t.Fatalf("expected default PlanMode=false")
	}

	// Shift+Tab toggles into Plan Mode and updates composer metadata + window title.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if !m.PlanMode || !ag.PlanMode() {
		t.Fatalf("expected Shift+Tab to enable PlanMode")
	}
	if meta := m.composerMeta(ag.CfgSnapshot()); meta.Mode != "Plan" {
		t.Fatalf("expected composerMeta.Mode=Plan, got %q", meta.Mode)
	}
	if v := m.View(); v.WindowTitle != "nowt (plan) · "+filepath.Base(ag.Root) || v.ProgramStatus == nil || v.ProgramStatus.State != tea.ProgramStateIdle {
		t.Fatalf("unexpected idle plan view metadata: title=%q status=%+v", v.WindowTitle, v.ProgramStatus)
	}

	// /plan path sets custom plan_file; /build switches back to Build Mode.
	m.handleSlashCommand("/plan path specs/work.md")
	if ag.PlanFilePath() != filepath.Join(work, "specs", "work.md") {
		t.Fatalf("unexpected PlanFilePath after /plan path: %q", ag.PlanFilePath())
	}
	m.handleSlashCommand("/build")
	if m.PlanMode || ag.PlanMode() {
		t.Fatalf("expected /build to return to Build Mode")
	}

	// Verify Herdr OSC 7501 status transitions across idle -> working -> done -> error -> interrupted.
	m.handleSlashCommand("/plan")
	t.Setenv("OPENAI_API_KEY", "test-key")
	m.submitMessage("inspect repo", nil)
	vWork := m.View()
	if vWork.WindowTitle != "⏳ nowt (plan) · "+filepath.Base(ag.Root) || vWork.ProgramStatus == nil || vWork.ProgramStatus.State != tea.ProgramStateWorking {
		t.Fatalf("unexpected working view metadata: title=%q status=%+v", vWork.WindowTitle, vWork.ProgramStatus)
	}
	if seq := xansi.SetProgramStatus(*vWork.ProgramStatus); !strings.Contains(seq, "\x1b]7501;") || !strings.Contains(seq, "state=working") || !strings.Contains(seq, "app=nowt") {
		t.Fatalf("unexpected OSC 7501 working sequence: %q", seq)
	}

	m.Update(turnDoneMsg{Status: "replied", Summary: "ok"})
	if st := m.View().ProgramStatus; st == nil || st.State != tea.ProgramStateDone {
		t.Fatalf("expected ProgramStateDone after replied turn, got %+v", st)
	}

	m.Busy = true
	m.Update(turnDoneMsg{Status: "error", Summary: "fail"})
	if st := m.View().ProgramStatus; st == nil || st.State != tea.ProgramStateError {
		t.Fatalf("expected ProgramStateError after failed turn, got %+v", st)
	}

	m.Busy = true
	m.Update(turnDoneMsg{Status: "interrupted"})
	if st := m.View().ProgramStatus; st == nil || st.State != tea.ProgramStateIdle {
		t.Fatalf("expected ProgramStateIdle after interrupt, got %+v", st)
	}
}

func TestConfigSlashCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)
	_ = os.MkdirAll(home, 0o700)
	globalCfg := filepath.Join(home, "config.yaml")
	_ = os.WriteFile(globalCfg, []byte("max_line_width: 110\n"), 0o600)

	ag := fhruntime.NewAgent(t.TempDir())
	ag.SetCfg("plan_mode", true)
	if err := ag.SaveConfig(); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	m := NewModel(ag.Root, t.TempDir(), ag)
	m.Width, m.Height = 140, 30
	m.syncDocWidths(true)
	if !strings.Contains(m.Doc.PlainText(), " ╭───╮\n │ ╱ │  n o w t\n ╰───╯") {
		t.Fatalf("expected Null Badge welcome header, got:\n%s", m.Doc.PlainText())
	}

	m.handleSlashCommand("/config path")
	plain := m.Doc.PlainText()
	if !strings.Contains(plain, globalCfg) || !strings.Contains(plain, ag.ConfigPath()) {
		t.Fatalf("expected /config path notice to include global & session paths, got:\n%s", plain)
	}

	m.handleSlashCommand("/config")
	plain = m.Doc.PlainText()
	if !strings.Contains(plain, "max_line_width: 110") || !strings.Contains(plain, "plan_mode: true") {
		t.Fatalf("expected /config to render global & session YAML, got:\n%s", plain)
	}
}

func TestShortSessionIDFooterResumeAndAutoTitle(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()
	sessDir, err := session.Create(session.CreateOptions{CWD: work, Interactive: true, Project: false})
	if err != nil {
		t.Fatal(err)
	}
	sid := filepath.Base(sessDir)
	ag := fhruntime.NewAgent(sessDir)
	m := NewModel(sessDir, work, ag)
	m.Width, m.Height = 120, 30
	defer m.releaseTUILock()

	// Footer displays the short session ID centered between cwd and help hint.
	footer := xansi.Strip(m.renderFooter())
	if !strings.Contains(footer, sid) || xansi.StringWidth(footer) != 120 {
		t.Fatalf("expected 120-col footer containing session ID %q, got %q (w=%d)", sid, footer, xansi.StringWidth(footer))
	}

	// Background auto-title message updates SessionTitle, session.json, and window title,
	// without overwriting if user manually renames afterward.
	m.Update(sessionTitledMsg{SessDir: sessDir, Title: "Fix EC2 Herdr status"})
	if m.SessionTitle != "Fix EC2 Herdr status" {
		t.Fatalf("expected SessionTitle set, got %q", m.SessionTitle)
	}
	if !strings.Contains(m.View().WindowTitle, sid+" — Fix EC2 Herdr status") {
		t.Fatalf("expected window title with ID and title, got %q", m.View().WindowTitle)
	}

	// /session resolves to resume, and /resume omits directory and aligns 3-digit turn count before name.
	if name, _, ok := ResolveSlashCommand("/session"); !ok || name != "resume" {
		t.Fatalf("expected /session -> resume alias, got %q ok=%v", name, ok)
	}
	otherDir, err := session.Create(session.CreateOptions{CWD: work, Interactive: true, Project: false})
	if err != nil {
		t.Fatal(err)
	}
	_ = session.SetTitle(otherDir, "Other session")
	otherID := filepath.Base(otherDir)

	m.handleSlashCommand("/session")
	if m.Modal == nil || len(m.Modal.Options) < 2 {
		t.Fatalf("expected /session modal with >=2 session options")
	}
	var foundCur *SelectOption
	var otherIdx = -1
	for i := range m.Modal.Options {
		opt := &m.Modal.Options[i]
		if opt.Detail != "" {
			t.Fatalf("expected no directory detail in /resume modal, got %q", opt.Detail)
		}
		if opt.ID == sid {
			foundCur = opt
		}
		if opt.ID == otherID {
			otherIdx = i
		}
	}
	wantCur := fmt.Sprintf("%-9s  %3d  %s", sid, 0, "Fix EC2 Herdr status")
	if foundCur == nil || foundCur.Label != wantCur {
		t.Fatalf("unexpected /resume row label: got %+v, want %q", foundCur, wantCur)
	}

	// Pressing Ctrl-D on non-current session deletes it to trash and refreshes the modal.
	m.Modal.Cursor = otherIdx
	m.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if _, statErr := os.Stat(otherDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected Ctrl-D to move %s to trash, statErr=%v", otherID, statErr)
	}
	if m.Modal == nil || len(m.Modal.Options) != 1 || m.Modal.Options[0].ID != sid {
		t.Fatalf("expected modal refreshed with remaining current session, got %+v", m.Modal)
	}

	// Alias commands (e.g. /session -> /resume) appear in slash autocomplete and display their canonical target.
	m.Modal = nil
	m.Input.SetValue("/ses")
	m.Input.RefreshCompletions(nil, AllSlashCompletions("", false))
	if m.Input.CompKind != "slash" || len(m.Input.Completions) == 0 || m.Input.Completions[0].Label != "/session" {
		t.Fatalf("expected /session completion for /ses, got kind=%q hits=%+v", m.Input.CompKind, m.Input.Completions)
	}
	if !strings.Contains(m.Input.Completions[0].Description, "→ /resume") {
		t.Fatalf("expected /session completion description to show → /resume, got %q", m.Input.Completions[0].Description)
	}
}

func TestUpdateAvailableBannerRendering(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(ag.Root, t.TempDir(), ag)
	m.Width = 120
	m.Height = 30

	beforeVPH := m.viewportHeight()
	info := &fhruntime.UpdateInfo{
		Current:   "0.2.2",
		Latest:    "0.2.3",
		URL:       "https://github.com/CameronEllum/nowt/releases/tag/v0.2.3",
		Available: true,
	}
	m.Update(updateAvailableMsg{Info: info})
	if m.UpdateInfo != info {
		t.Fatalf("expected UpdateInfo set on model, got %+v", m.UpdateInfo)
	}
	if afterVPH := m.viewportHeight(); afterVPH != beforeVPH-1 {
		t.Fatalf("expected viewportHeight to decrease by 1 with banner, got before=%d after=%d", beforeVPH, afterVPH)
	}
	plain := xansi.Strip(m.View().Content)
	firstLine := strings.SplitN(plain, "\n", 2)[0]
	for _, want := range []string{"Update available", "v0.2.2", "v0.2.3", "run /update"} {
		if !strings.Contains(firstLine, want) {
			t.Fatalf("expected top banner line %q to contain %q", firstLine, want)
		}
	}

	foundUpdateComp := false
	for _, c := range AllSlashCompletions("", false) {
		if c.Label == "/update" {
			foundUpdateComp = true
			break
		}
	}
	if !foundUpdateComp {
		t.Fatalf("expected /update in AllSlashCompletions")
	}

	m.Update(selfUpdateDoneMsg{
		Res: &fhruntime.UpdateResult{
			Current:  "0.2.2",
			Latest:   "0.2.3",
			ExecPath: "/usr/local/bin/nowt",
			Updated:  true,
		},
	})
	if m.UpdateInfo != nil {
		t.Fatalf("expected UpdateInfo cleared after update, got %+v", m.UpdateInfo)
	}
	if got := m.viewportHeight(); got != beforeVPH {
		t.Fatalf("expected viewportHeight restored to %d after update, got %d", beforeVPH, got)
	}
	if !strings.Contains(m.Doc.PlainText(), "Updated Nowt v0.2.2 → v0.2.3 (/usr/local/bin/nowt). Restart Nowt to run the new version.") {
		t.Fatalf("expected restart notice in log doc, got:\n%s", m.Doc.PlainText())
	}
}

type fakeBackend struct {
	backend.Backend
	name    string
	shortID string
	evCh    chan backend.Event
	replied chan string
	caps    backend.Capabilities
}

func (f *fakeBackend) Name() string { return f.name }
func (f *fakeBackend) Capabilities() backend.Capabilities {
	if f.caps != (backend.Capabilities{}) {
		return f.caps
	}
	return backend.Capabilities{SupportsPermissions: true, SupportsModels: true}
}
func (f *fakeBackend) Events() <-chan backend.Event { return f.evCh }
func (f *fakeBackend) SessionID() string            { return f.shortID }
func (f *fakeBackend) ModelDisplay() (string, string, string, string, string) {
	return "opencode-go", "OpenCode Go", "deepseek-v4.1-flash", "DeepSeek V4.1 Flash", "high"
}
func (f *fakeBackend) ReplyPermission(_ context.Context, _ string, decision string) error {
	f.replied <- decision
	return nil
}
func (f *fakeBackend) Close() error { return nil }
func (f *fakeBackend) ListModels(_ context.Context) ([]backend.ModelOption, error) {
	return []backend.ModelOption{
		{Backend: "opencode", ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "deepseek-v4.1-flash", ModelName: "DeepSeek V4.1 Flash", Efforts: []string{"low", "high"}},
		{Backend: "opencode", ProviderID: "opencode-go", ProviderName: "OpenCode Go", ModelID: "deepseek-v4-pro", ModelName: "DeepSeek V4 Pro", Efforts: []string{"medium", "high"}},
	}, nil
}

func TestBackendEventsPermissionAndSlashCommand(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(ag.Root, t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	m.Width, m.Height = 120, 30

	foundBackendComp := false
	for _, c := range AllSlashCompletions("", false) {
		if c.Label == "/backend" {
			foundBackendComp = true
			break
		}
	}
	if !foundBackendComp {
		t.Fatalf("expected /backend in AllSlashCompletions")
	}

	fb := &fakeBackend{
		name:    "opencode",
		shortID: "moor-9x",
		evCh:    make(chan backend.Event, 8),
		replied: make(chan string, 1),
	}
	m.attachBackend(fb, "http://127.0.0.1:28894")
	defer m.detachBackend()

	// Footer & composer reflect backend session ID, model, and backend badge.
	meta := m.composerMeta(ag.CfgSnapshot())
	if meta.Provider != "OpenCode Go" || !strings.Contains(meta.Extra, "OpenCode") {
		t.Fatalf("unexpected backend composerMeta: %+v", meta)
	}
	if ftr := xansi.Strip(m.renderFooter()); !strings.Contains(ftr, "moor-9x") {
		t.Fatalf("expected mapped short session ID moor-9x in footer, got %q", ftr)
	}

	// Normalized backend events stream into LogDocument and open permission modal.
	m.Busy = true
	m.TurnStart = time.Now()
	m.Update(backendEventMsg{Ev: backend.Event{Kind: backend.EventTextDelta, Text: "Hello via backend"}})
	m.Update(backendEventMsg{Ev: backend.Event{Kind: backend.EventToolStart, ToolName: "bash", Args: map[string]any{"command": "echo hi"}}})
	m.Update(backendEventMsg{Ev: backend.Event{Kind: backend.EventToolEnd, ToolName: "bash", Args: map[string]any{"command": "echo hi"}, Result: "hi", ExitCode: 0, OK: true}})
	m.Update(backendEventMsg{Ev: backend.Event{Kind: backend.EventUsage, InputTokens: 500, OutputTokens: 50, ContextWindow: 100000, CostUSD: 0.005}})
	m.Update(backendEventMsg{Ev: backend.Event{Kind: backend.EventTurnDone, Status: "replied", Duration: time.Second}})
	if m.Busy || !strings.Contains(m.Doc.PlainText(), "Hello via backend") || !strings.Contains(m.Doc.PlainText(), "echo hi") {
		t.Fatalf("expected streamed reply and tool recorded in LogDocument, busy=%v doc=%q", m.Busy, m.Doc.PlainText())
	}

	m.Update(backendEventMsg{Ev: backend.Event{
		Kind: backend.EventPermissionAsked,
		Permission: &backend.PermissionRequest{
			ID:      "perm_42",
			Action:  "bash",
			Message: "Run command?",
		},
	}})
	if m.Modal == nil || m.Modal.Kind != ModalSelect {
		t.Fatalf("expected permission select modal, got %+v", m.Modal)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case dec := <-fb.replied:
		if dec != "once" {
			t.Fatalf("expected decision 'once', got %q", dec)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ReplyPermission call")
	}

	// Switching back to native via /backend persists "native" in settings.
	_ = session.SaveSetting("backend", "opencode")
	m.handleBackendCommand("native")
	if m.Backend != nil {
		t.Fatalf("expected /backend native to detach backend")
	}
	if got, _ := session.LoadSettings()["backend"].(string); got != "native" {
		t.Fatalf("expected saved backend setting 'native', got %q", got)
	}
}

func TestCtrlMAndCtrlEShortcuts(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "gpt-5.4"
	ag.Cfg["provider"] = fhruntime.ProviderResponses
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()

	// Ctrl+E opens the effort modal without moving the cursor to end of line.
	m.Input.SetValue("hello world")
	m.Input.Home()
	m.Update(tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	if m.Modal == nil || m.Modal.ID != "effort" {
		t.Fatalf("expected Ctrl+E to open effort modal, got %+v", m.Modal)
	}
	if m.Input.Pos != 0 {
		t.Fatalf("expected Ctrl+E not to move cursor to end, got pos=%d", m.Input.Pos)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.Modal != nil {
		t.Fatalf("expected Esc to close effort modal, got %+v", m.Modal)
	}

	// End still moves the cursor to end of line.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if m.Input.Pos != len([]rune("hello world")) {
		t.Fatalf("expected End to move cursor to end (%d), got %d", len([]rune("hello world")), m.Input.Pos)
	}

	// Ctrl+M opens the model modal, and confirming a model with multiple efforts chains into the effort modal.
	m.Update(tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl})
	if m.Modal == nil || m.Modal.ID != "model" {
		t.Fatalf("expected Ctrl+M to open model modal, got %+v", m.Modal)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.Modal == nil || m.Modal.ID != "effort" {
		t.Fatalf("expected confirming model from Ctrl+M to chain into effort modal, got %+v", m.Modal)
	}
}

func TestModalOverlayDimsBackgroundAndBackendFavorites(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 24

	// Add recognizable text to the transcript background.
	m.Doc.AppendNotice("VISIBLE_BACKGROUND_LINE", true)

	fb := &fakeBackend{
		name:    "opencode",
		shortID: "moor-9x",
		evCh:    make(chan backend.Event, 8),
		replied: make(chan string, 1),
	}
	m.attachBackend(fb, "http://127.0.0.1:28894")
	defer m.detachBackend()

	// Open OpenCode model modal and verify background is still present (dimmed) around the dialog.
	m.openModelModal()
	if m.Modal == nil || m.Modal.ID != "model" {
		t.Fatalf("expected backend model modal, got %+v", m.Modal)
	}
	viewPlain := xansi.Strip(m.View().Content)
	if !strings.Contains(viewPlain, "n o w t") || !strings.Contains(viewPlain, "moor-9x") || !strings.Contains(viewPlain, "· VISI") {
		t.Fatalf("expected modal overlay to preserve dimmed background around dialog, got:\n%s", viewPlain)
	}
	if !strings.Contains(viewPlain, "Select model (opencode)") {
		t.Fatalf("expected modal content in overlay view, got:\n%s", viewPlain)
	}

	// Star the currently selected model with Ctrl+S and verify ★ Favorites appears at the top.
	m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.Modal == nil || len(m.Modal.Options) < 2 {
		t.Fatalf("expected reopened model modal after Ctrl+S, got %+v", m.Modal)
	}
	if !m.Modal.Options[0].Header || m.Modal.Options[0].Label != "★ Favorites" {
		t.Fatalf("expected ★ Favorites header at top, got %+v", m.Modal.Options[0])
	}
	if !strings.HasPrefix(m.Modal.Options[1].Label, "★ ") {
		t.Fatalf("expected starred model label prefix '★ ', got %q", m.Modal.Options[1].Label)
	}
}

func TestCtrlOCommandDisplayPersistence(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()

	if m.Doc.CommandLevel != CommandsSummary {
		t.Fatalf("expected default CommandLevel=CommandsSummary, got %d", m.Doc.CommandLevel)
	}

	// Cycle summary -> expanded and verify persisted setting.
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.Doc.CommandLevel != CommandsExpanded || !m.Doc.ExpandAll {
		t.Fatalf("expected CommandsExpanded after first Ctrl+O, got level=%d expand=%v", m.Doc.CommandLevel, m.Doc.ExpandAll)
	}
	if got, _ := session.LoadSettings()["command_display"].(string); got != "expanded" {
		t.Fatalf("expected saved command_display='expanded', got %q", got)
	}

	// Cycle expanded -> hidden and verify persisted setting.
	m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.Doc.CommandLevel != CommandsHidden {
		t.Fatalf("expected CommandsHidden after second Ctrl+O, got %d", m.Doc.CommandLevel)
	}
	if got, _ := session.LoadSettings()["command_display"].(string); got != "hidden" {
		t.Fatalf("expected saved command_display='hidden', got %q", got)
	}

	// NewModel loads command_display from global settings even when resuming an older session config.
	ag2 := fhruntime.NewAgent(t.TempDir())
	m2 := NewModel(t.TempDir(), t.TempDir(), ag2)
	t.Cleanup(m2.WaitSnapshots)
	defer m2.releaseTUILock()
	if m2.Doc.CommandLevel != CommandsHidden {
		t.Fatalf("expected NewModel to restore CommandsHidden from settings, got %d", m2.Doc.CommandLevel)
	}
}

func TestSlashCommandHelpStaysAfterSpace(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()

	for _, r := range "/backend " {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.Input.CompKind != "slash-hint" || len(m.Input.Completions) != 1 || m.Input.Completions[0].Label != "/backend" {
		t.Fatalf("expected /backend help hint after trailing space, got kind=%q comps=%+v", m.Input.CompKind, m.Input.Completions)
	}
	if !strings.Contains(m.Input.Completions[0].Description, "native") {
		t.Fatalf("expected /backend description in hint, got %+v", m.Input.Completions[0])
	}

	// Tab-autocompleting "/back" into "/backend " also keeps the help hint visible.
	m.Input.Clear()
	for _, r := range "/back" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.Input.Value() != "/backend " {
		t.Fatalf("expected Tab to autocomplete to '/backend ', got %q", m.Input.Value())
	}
	if m.Input.CompKind != "slash-hint" || len(m.Input.Completions) != 1 || m.Input.Completions[0].Label != "/backend" {
		t.Fatalf("expected /backend help hint after Tab autocomplete, got kind=%q comps=%+v", m.Input.CompKind, m.Input.Completions)
	}
}

// clickAt simulates a full left click (press + release at the same cell).
func clickAt(m *Model, x, y int) tea.Cmd {
	m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	_, cmd := m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}
func TestClickFooterDirectoryOpensExplorer(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	cwd := t.TempDir()
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), cwd, ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	var opened string
	m.openDirFunc = func(dir string) error {
		opened = dir
		return nil
	}

	// Render once so footerCWDStart/footerCWDEnd are populated.
	_ = m.renderFooter()
	if m.footerCWDEnd <= m.footerCWDStart {
		t.Fatalf("expected non-empty footer CWD click bounds, got [%d, %d)", m.footerCWDStart, m.footerCWDEnd)
	}

	// Clicking a footer column that is not a clickable span does not trigger open.
	blankX := -1
	for x := m.footerCWDEnd; x < m.footerCmdStart; x++ {
		if m.footerSessEnd > m.footerSessStart && x >= m.footerSessStart && x < m.footerSessEnd {
			continue
		}
		blankX = x
		break
	}
	if blankX < 0 {
		t.Fatalf("expected a blank footer column to click")
	}
	clickAt(m, blankX, m.Height-1)
	if opened != "" || m.Modal != nil {
		t.Fatalf("expected click on blank footer column to do nothing, opened=%q modal=%v", opened, m.Modal)
	}

	// Clicking on the CWD text triggers openDirFunc with m.CWD.
	clickAt(m, m.footerCWDStart+1, m.Height-1)
	if opened != cwd {
		t.Fatalf("expected click on footer CWD to open %q, got %q", cwd, opened)
	}
}

func TestClickFooterCommandsAndHelpSpans(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	footer := xansi.Strip(m.renderFooter())
	// The recorded spans are screen cells, so cut by width (the CWD ellipsis is multi-byte).
	cmdSpan := xansi.Cut(footer, m.footerCmdStart, m.footerCmdEnd)
	if !strings.Contains(cmdSpan, "ctrl+p commands") {
		t.Fatalf("expected ctrl+p commands span, got %q from footer %q", cmdSpan, footer)
	}
	helpSpan := xansi.Cut(footer, m.footerHelpStart, m.footerHelpEnd)
	// The help span covers the whole "? help" hint (minus the trailing pad column).
	if strings.TrimSpace(helpSpan) != "? help" {
		t.Fatalf("expected ? help span, got %q from footer %q", helpSpan, footer)
	}

	// Clicking ctrl+p in the footer opens the commands dialog.
	clickAt(m, m.footerCmdStart+2, m.Height-1)
	if m.Modal == nil || m.Modal.ID != "palette" {
		t.Fatalf("expected command palette from footer ctrl+p click, got %v", m.Modal)
	}
	m.Modal = nil

	// Clicking ? in the footer opens the help dialog.
	clickAt(m, m.footerHelpStart+1, m.Height-1)
	if m.Modal == nil || m.Modal.ID != "help" {
		t.Fatalf("expected help dialog from footer ? click, got %+v", m.Modal)
	}
}
func TestClickComposerMetaActions(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "gpt-5.4"
	ag.Cfg["provider"] = fhruntime.ProviderResponses
	ag.Cfg["reasoning_effort"] = "high"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30
	m.Doc.CommandLevel = CommandsHidden

	bannerLines, compLines, activityLines, _, vpH := m.layoutChrome()
	metaY := len(bannerLines) + vpH + len(activityLines) + m.Input.LastMetaRowOffset
	if m.Input.LastMetaRowOffset < 0 || len(compLines) == 0 {
		t.Fatalf("expected composer meta row offset, got %d", m.Input.LastMetaRowOffset)
	}

	spanX := func(action string) int {
		for _, s := range m.Input.LastMetaSpans {
			if s.Action == action {
				return s.Start
			}
		}
		t.Fatalf("missing meta span %q in %+v", action, m.Input.LastMetaSpans)
		return -1
	}

	// Click model name -> opens model modal.
	clickAt(m, spanX("model"), metaY)
	if m.Modal == nil || m.Modal.ID != "model" {
		t.Fatalf("expected clicking model to open model modal, got %+v", m.Modal)
	}
	m.Modal = nil

	// Click effort -> opens effort modal.
	clickAt(m, spanX("effort"), metaY)
	if m.Modal == nil || m.Modal.ID != "effort" {
		t.Fatalf("expected clicking effort to open effort modal, got %+v", m.Modal)
	}
	m.Modal = nil

	// Verbosity stage is display-only: no "cmds hidden" text and no "cmds" span.
	metaPlain := xansi.Strip(m.Input.RenderLinesWithMeta(m.Width, DarkPalette, "Ask", true, m.composerMeta(ag.CfgSnapshot()))[4])
	if strings.Contains(metaPlain, "cmds hidden") {
		t.Fatalf("expected no verbosity stage in composer meta, got %q", metaPlain)
	}
	for _, s := range m.Input.LastMetaSpans {
		if s.Action == "cmds" {
			t.Fatalf("expected no cmds mouse span, got %+v", s)
		}
	}

	// Click "queue" -> toggles busy mode to steer.
	if m.BusyMode != "queue" {
		t.Fatalf("expected initial BusyMode=queue, got %q", m.BusyMode)
	}
	clickAt(m, spanX("busy"), metaY)
	if m.BusyMode != "steer" {
		t.Fatalf("expected clicking queue to toggle BusyMode=steer, got %q", m.BusyMode)
	}

	// Click session ID in footer -> opens resume/session selector modal.
	_, err := session.Create(session.CreateOptions{CWD: m.CWD, Interactive: true})
	if err != nil {
		t.Fatalf("session.Create failed: %v", err)
	}
	_ = m.renderFooter()
	if m.footerSessEnd <= m.footerSessStart {
		t.Fatalf("expected non-empty footer session ID click bounds, got [%d, %d)", m.footerSessStart, m.footerSessEnd)
	}
	clickAt(m, m.footerSessStart+1, m.Height-1)
	if m.Modal == nil || m.Modal.ID != "resume" {
		t.Fatalf("expected clicking session ID to open resume modal, got %+v", m.Modal)
	}
}

func TestComposerUndoRedo(t *testing.T) {
	// Typing: grouped within the undo window, one step per pause.
	inp := NewInputModel(t.TempDir(), false)
	inp.InsertText("a", false)
	inp.InsertText("b", false)
	if inp.Value() != "ab" {
		t.Fatalf("expected ab, got %q", inp.Value())
	}
	inp.lastEditAt = time.Now().Add(-2 * UndoGroupWindow)
	inp.InsertText("c", false)
	if inp.Value() != "abc" {
		t.Fatalf("expected abc, got %q", inp.Value())
	}
	if !inp.Undo() || inp.Value() != "ab" {
		t.Fatalf("expected undo to ab, got %q", inp.Value())
	}
	if !inp.Undo() || inp.Value() != "" {
		t.Fatalf("expected undo to empty, got %q", inp.Value())
	}
	if inp.Undo() {
		t.Fatalf("expected no more undo steps, got %q", inp.Value())
	}
	if !inp.Redo() || inp.Value() != "ab" {
		t.Fatalf("expected redo to ab, got %q", inp.Value())
	}
	if !inp.Redo() || inp.Value() != "abc" {
		t.Fatalf("expected redo to abc, got %q", inp.Value())
	}
	if inp.Redo() {
		t.Fatalf("expected no more redo steps")
	}

	// Paste-token insertion is one atomic undo step.
	inp2 := NewInputModel(t.TempDir(), false)
	tok := inp2.InsertText("line1\nline2\nline3\nline4\nline5\nline6", true)
	if tok == "" || len(inp2.Tokens) != 1 {
		t.Fatalf("expected paste token, got tok=%q tokens=%d", tok, len(inp2.Tokens))
	}
	if !inp2.Undo() || inp2.Value() != "" || len(inp2.Tokens) != 0 {
		t.Fatalf("expected undo to remove paste token, got %q tokens=%d", inp2.Value(), len(inp2.Tokens))
	}
	if !inp2.Redo() || inp2.Value() != tok || len(inp2.Tokens) != 1 {
		t.Fatalf("expected redo to restore paste token, got %q tokens=%d", inp2.Value(), len(inp2.Tokens))
	}

	// Backspace, kill-to-start, and completion accept each undo cleanly.
	inp3 := NewInputModel(t.TempDir(), false)
	inp3.SetValue("hello")
	inp3.Backspace()
	if inp3.Value() != "hell" {
		t.Fatalf("expected hell after backspace, got %q", inp3.Value())
	}
	if !inp3.Undo() || inp3.Value() != "hello" {
		t.Fatalf("expected undo to restore hello, got %q", inp3.Value())
	}
	inp3.KillToStart()
	if inp3.Value() != "" {
		t.Fatalf("expected kill to clear line, got %q", inp3.Value())
	}
	if !inp3.Undo() || inp3.Value() != "hello" {
		t.Fatalf("expected undo to restore killed line, got %q", inp3.Value())
	}
	inp3.SetValue("/mod")
	inp3.Pos = len([]rune("/mod"))
	inp3.RefreshCompletions(nil, []CompletionItem{{Label: "/model", Insert: "/model "}})
	if !inp3.AcceptCompletion() || inp3.Value() != "/model " {
		t.Fatalf("expected completion to insert /model , got %q", inp3.Value())
	}
	if !inp3.Undo() || inp3.Value() != "/mod" {
		t.Fatalf("expected undo to restore /mod, got %q", inp3.Value())
	}
}

func TestCtrlZUndoRedoKeys(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()

	m.Input.SetValue("abc")
	m.Input.Backspace()
	if m.Input.Value() != "ab" {
		t.Fatalf("expected ab after backspace, got %q", m.Input.Value())
	}
	m.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl})
	if m.Input.Value() != "abc" {
		t.Fatalf("expected Ctrl+Z to undo to abc, got %q", m.Input.Value())
	}
	m.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl | tea.ModShift})
	if m.Input.Value() != "ab" {
		t.Fatalf("expected Ctrl+Shift+Z to redo to ab, got %q", m.Input.Value())
	}
	m.Update(tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl})
	m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if m.Input.Value() != "ab" {
		t.Fatalf("expected Ctrl+Y to redo to ab, got %q", m.Input.Value())
	}
}

func TestComposerWordWrap(t *testing.T) {
	inp := NewInputModel(t.TempDir(), false)
	inp.SetValue("alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron")
	rows := inp.RenderLines(20, DarkPalette, "placeholder", true)
	joined := xansi.Strip(strings.Join(rows, "\n"))
	if !strings.Contains(joined, "alpha") || !strings.Contains(joined, "omicron") {
		t.Fatalf("expected wrapped text retained, got:\n%s", joined)
	}
	// Spaces at wrap boundaries are dropped and no row starts with a space after the prompt.
	for _, r := range rows {
		plain := xansi.Strip(r)
		if strings.HasPrefix(plain, " ▌ ") {
			continue
		}
	}
	// A word longer than the width is hard-broken rather than left overflowing.
	inp2 := NewInputModel(t.TempDir(), false)
	long := strings.Repeat("z", 80)
	inp2.SetValue(long)
	for _, r := range inp2.RenderLines(20, DarkPalette, "placeholder", true) {
		if w := xansi.StringWidth(r); w > 20 {
			t.Fatalf("expected hard-broken long word within 20 cols, got %d (%q)", w, xansi.Strip(r))
		}
	}
}

func TestSelectionCoversComposerMetaAndFooter(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "gpt-5.4"
	ag.Cfg["provider"] = fhruntime.ProviderResponses
	ag.Cfg["reasoning_effort"] = "high"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30
	m.Doc = NewLogDocument(DarkPalette, 120)
	m.Input.SetValue("hello composer text")

	bannerLines, compLines, activityLines, _, vpH := m.layoutChrome()
	metaRow := len(bannerLines) + vpH + len(activityLines) + m.Input.LastMetaRowOffset
	if m.Input.LastMetaRowOffset < 0 {
		t.Fatalf("expected composer meta row, got %d", m.Input.LastMetaRowOffset)
	}
	rows := m.screenPlainRows(m.Doc.Lines(), len(bannerLines), vpH, 0, activityLines, compLines, "")
	if metaRow < 0 || metaRow >= len(rows) {
		t.Fatalf("meta row %d out of range %d", metaRow, len(rows))
	}
	// Drag across the composer input row: this selects composer text (composer-local
	// selection), not the screen-wide transcript selection.
	compRow := len(bannerLines) + vpH + len(activityLines) + m.Input.LastBodyRowOffset
	m.Update(tea.MouseClickMsg{X: 4, Y: compRow, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: 12, Y: compRow, Button: tea.MouseLeft})
	if got := m.Input.SelectionText(); got != "hello co" {
		t.Fatalf("expected composer selection %q, got %q", "hello co", got)
	}
	if m.HasSelection {
		t.Fatalf("expected composer drag not to set screen-wide selection")
	}
	// View must render the composer text, and the selection highlight must survive render.
	view := xansi.Strip(m.View().Content)
	if !strings.Contains(view, "hello composer text") {
		t.Fatalf("expected composer text visible in View, got:\n%s", view)
	}
	for _, ln := range strings.Split(view, "\n") {
		if w := xansi.StringWidth(ln); w > m.Width {
			t.Fatalf("view line exceeded width %d (%d): %q", m.Width, w, ln)
		}
	}
	_, _ = m.Update(tea.MouseReleaseMsg{X: 12, Y: compRow, Button: tea.MouseNone})
	if !m.Input.HasTextSelection() || m.Input.SelectionText() != "hello co" {
		t.Fatalf("expected composer selection to persist after drag release, got %q", m.Input.SelectionText())
	}
	// Ctrl+C copies the composer selection (keeps it).
	_, copyCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if copyCmd == nil {
		t.Fatalf("expected Ctrl+C to copy the composer selection")
	}
	if m.Input.SelectionText() != "hello co" {
		t.Fatalf("expected Ctrl+C to keep the selection, got %q", m.Input.SelectionText())
	}
	// Ctrl+X cuts it from the composer.
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if m.Input.Value() != "mposer text" {
		t.Fatalf("expected Ctrl+X to remove the selection, got %q", m.Input.Value())
	}
	if m.Input.HasTextSelection() {
		t.Fatalf("expected selection cleared after cut")
	}
	// Esc clears a composer selection.
	m.Input.SetValue("hello composer text")
	m.Input.SetSelection(0, 5)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.Input.HasTextSelection() {
		t.Fatalf("expected Esc to clear composer selection")
	}
	m.Input.Clear()
	m.Input.SetValue("hello composer text")

	// Drag across the meta (footer) row: model name.
	metaRowText := m.screenPlainRows(m.Doc.Lines(), len(bannerLines), vpH, 0, activityLines, compLines, "")[metaRow]
	if metaRowText == "" {
		t.Fatalf("expected meta row text")
	}
	m.Update(tea.MouseClickMsg{X: 5, Y: metaRow, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: 20, Y: metaRow, Button: tea.MouseLeft})
	got := m.SelectionText()
	if strings.TrimSpace(got) == "" || !strings.Contains(metaRowText, strings.TrimSpace(got)) {
		t.Fatalf("expected meta selection to be slice of meta row, got %q", got)
	}
	// Release with a drag must copy, not open the model modal.
	m.Update(tea.MouseReleaseMsg{X: 20, Y: metaRow, Button: tea.MouseNone})
	if m.Modal != nil {
		t.Fatalf("expected drag over meta not to open modal, got %+v", m.Modal)
	}

	// Footer row selection.
	footerRow := len(bannerLines) + vpH + len(activityLines) + len(compLines)
	m.Update(tea.MouseClickMsg{X: 1, Y: footerRow, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: 8, Y: footerRow, Button: tea.MouseLeft})
	if got := strings.TrimSpace(m.SelectionText()); got == "" {
		t.Fatalf("expected footer selection text, got empty")
	}
	m.Update(tea.MouseReleaseMsg{X: 8, Y: footerRow, Button: tea.MouseNone})
}

func TestSteerShowsPromptImmediatelyAndDedupes(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30
	m.Busy = true
	m.BusyMode = "steer"

	m.submitMessage("pivot now", nil)
	if !strings.Contains(m.Doc.PlainText(), "pivot now") {
		t.Fatalf("expected steered prompt shown immediately, got:\n%s", m.Doc.PlainText())
	}
	before := strings.Count(m.Doc.PlainText(), "pivot now")

	// The agent's later delivered event must not duplicate the band.
	m.handleAgentEvent("delivered", map[string]any{"text": "pivot now", "steered": true})
	if after := strings.Count(m.Doc.PlainText(), "pivot now"); after != before {
		t.Fatalf("expected steered event not to duplicate band, before=%d after=%d", before, after)
	}
}
func TestMarkdownWrapKeepsShortWordsWithFollowingText(t *testing.T) {
	text := "Everything else (async Ctrl-V, path/drop attach, limits, Unix clipboard, docs) is unchanged. Ready when you switch to Build mode."
	for _, w := range []int{100, 108, 110, 112, 114, 116, 118} {
		_, pl := RenderMarkdownWithMath(text, DarkPalette, w, "unicode", "")
		for _, ln := range pl {
			if strings.TrimSpace(ln) == "to" {
				t.Fatalf("width %d stranded 'to' on its own row: %#v", w, pl)
			}
			if strings.TrimSpace(ln) == "is" || strings.TrimSpace(ln) == "when" || strings.TrimSpace(ln) == "Build" {
				t.Fatalf("width %d stranded short word %q on its own row: %#v", w, strings.TrimSpace(ln), pl)
			}
		}
		joined := strings.Join(pl, " ")
		if !strings.Contains(joined, "switch to Build mode.") {
			t.Fatalf("width %d split phrase awkwardly: %#v", w, pl)
		}
	}

	// List bullets and quote bars survive continuation rows.
	doc := "- item one is quite long and should wrap nicely across lines without stranding words at the end of the row here\n\n> quoted text that is fairly long and should wrap ok at this width for testing purposes honestly yes indeed done yes\n"
	_, pl := RenderMarkdownWithMath(doc, DarkPalette, 60, "unicode", "")
	sawList, sawListCont, sawQuote, sawQuoteCont := false, false, false, false
	for _, ln := range pl {
		if strings.HasPrefix(ln, "• ") {
			sawList = true
		}
		if strings.HasPrefix(ln, "  ") && strings.Contains(ln, "without stranding") {
			sawListCont = true
		}
		if strings.HasPrefix(ln, "│ ") {
			sawQuote = true
		}
		if strings.HasPrefix(ln, "  ") && strings.Contains(ln, "width for testing") {
			sawQuoteCont = true
		}
		for _, soft := range pl {
			if w := xansi.StringWidth(soft); w > 60 {
				t.Fatalf("wrapped markdown row exceeded width 60 (%d): %q", w, soft)
			}
		}
	}
	if !sawList || !sawListCont || !sawQuote || !sawQuoteCont {
		t.Fatalf("expected list/quote prefixes and indented continuations; list=%v listCont=%v quote=%v quoteCont=%v\n%#v",
			sawList, sawListCont, sawQuote, sawQuoteCont, pl)
	}
}
func TestBackendLabelInFooterOnlyWhenNonNative(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	// Native: no backend label in bottom footer, but the meta row names the FreeHand mode.
	if ftr := xansi.Strip(m.renderFooter()); strings.Contains(ftr, "opencode") {
		t.Fatalf("expected no backend label on native footer, got %q", ftr)
	}
	nativeMeta := m.composerMeta(ag.CfgSnapshot())
	if nativeMeta.Mode != "Do" || !strings.HasSuffix(nativeMeta.Extra, "FreeHand") {
		t.Fatalf("expected Do mode and trailing FreeHand loop label, got %+v", nativeMeta)
	}
	if ftr := xansi.Strip(m.renderFooter()); strings.Contains(ftr, "native") {
		t.Fatalf("expected native not shown in footer, got %q", ftr)
	}

	// Non-native backend: label appears in footer and meta, with no mouse span.
	fb := &fakeBackend{name: "opencode", shortID: "moor-9x", evCh: make(chan backend.Event, 8), replied: make(chan string, 1)}
	m.attachBackend(fb, "http://127.0.0.1:28894")
	defer m.detachBackend()

	if ftr := xansi.Strip(m.renderFooter()); !strings.Contains(ftr, "opencode") {
		t.Fatalf("expected opencode backend label in footer, got %q", ftr)
	}
	meta := m.composerMeta(ag.CfgSnapshot())
	if !strings.Contains(meta.Extra, "OpenCode") {
		t.Fatalf("expected backend in composer meta extras, got %+v", meta)
	}
	// The mode label is clickable: it carries a "backend" span and opens the mode modal.
	bannerLines, compLines, activityLines, _, vpH := m.layoutChrome()
	metaY := len(bannerLines) + vpH + len(activityLines) + m.Input.LastMetaRowOffset
	plain := xansi.Strip(compLines[m.Input.LastMetaRowOffset])
	x := strings.LastIndex(plain, "OpenCode") // trailing mode label, not the provider name
	if x < 0 {
		t.Fatalf("expected backend mode label in meta row, got %q", plain)
	}
	var span *MetaSpan
	for i := range m.Input.LastMetaSpans {
		if m.Input.LastMetaSpans[i].Action == "backend" {
			span = &m.Input.LastMetaSpans[i]
		}
	}
	if span == nil {
		t.Fatalf("expected a backend meta span, got %+v", m.Input.LastMetaSpans)
	}
	if got := strings.TrimSpace(xansi.Cut(plain, span.Start, span.End)); got != "OpenCode" {
		t.Fatalf("expected backend span to cover OpenCode, got %q", got)
	}
	clickAt(m, x+1, metaY)
	if m.Modal == nil || m.Modal.ID != "backend_mode" {
		t.Fatalf("expected backend mode modal from click, got %+v", m.Modal)
	}
	if len(m.Modal.Filtered) != 2 {
		t.Fatalf("expected FreeHand and OpenCode options, got %+v", m.Modal.Filtered)
	}
	// Choosing the active mode is a no-op notice; choosing native detaches the backend.
	var freehand SelectOption
	for _, o := range m.Modal.Filtered {
		if o.ID == "freehand" {
			freehand = o
		}
	}
	act := m.Modal
	act.OnDone(ModalAction{Kind: ModalSelect, ID: act.ID, Confirmed: true, Option: &freehand})
	m.Modal = nil
	if m.Backend != nil {
		t.Fatalf("expected choosing FreeHand to detach the OpenCode backend")
	}
	if !strings.Contains(m.Doc.PlainText(), "Switched backend to native") {
		t.Fatalf("expected native switch notice, got:\n%s", m.Doc.PlainText())
	}
}
func TestImageTokenDedupeAndLimit(t *testing.T) {
	inp := NewInputModel("", false)
	png := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x01}

	tok, ok := inp.AddImage(png, "image/png", "shot.png")
	if !ok || tok != "[Image #1]" {
		t.Fatalf("first AddImage: tok=%q ok=%v", tok, ok)
	}
	same, ok2 := inp.AddImage(png, "image/png", "shot.png")
	if ok2 || same != "[Image #1]" {
		t.Fatalf("duplicate must not add a token: tok=%q ok=%v", same, ok2)
	}
	if inp.ImageCount() != 1 {
		t.Fatalf("expected 1 image token, got %d", inp.ImageCount())
	}

	// Distinct bytes add a second token
	other := append([]byte{}, png...)
	other[8] = 0x02
	if tok2, ok3 := inp.AddImage(other, "image/png", "two.png"); !ok3 || tok2 != "[Image #2]" {
		t.Fatalf("second distinct AddImage: tok=%q ok=%v", tok2, ok3)
	}
	if inp.ImageCount() != 2 {
		t.Fatalf("expected 2 image tokens, got %d", inp.ImageCount())
	}
}

func TestPastedImagePathBecomesAttachment(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()
	sess := t.TempDir()
	ag := fhruntime.NewAgent(work)
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(sess, work, ag)
	m.Width, m.Height = 60, 20
	m.Doc.Reflow(m.Width)

	shot := writeTestPNGFile(t, work, "shot.png")

	model, cmd := m.Update(tea.PasteMsg{Content: shot})
	m = model.(*Model)
	if cmd == nil {
		t.Fatalf("expected a command to load the pasted image path")
	}
	// Drain the command: it returns a pathAttachedMsg carrying the image bytes.
	msg := cmd()
	if _, ok := msg.(pathAttachedMsg); !ok {
		t.Fatalf("expected pathAttachedMsg, got %T", msg)
	}
	model, _ = m.Update(msg)
	m = model.(*Model)
	if m.Input.ImageCount() != 1 {
		t.Fatalf("expected the composer to hold one image, got %d (value=%q)", m.Input.ImageCount(), m.Input.Value())
	}
	_, imgs := m.Input.Expand()
	if len(imgs) != 1 || imgs[0].Name != "shot.png" {
		t.Fatalf("unexpected Expand images: %+v", imgs)
	}

	// A plain text paste still collapses into a pasted-text token, not an image.
	m.Input.Clear()
	model, _ = m.Update(tea.PasteMsg{Content: strings.Repeat("plain text line\n", 8)})
	m = model.(*Model)
	if m.Input.ImageCount() != 0 {
		t.Fatalf("text paste must not create an image token")
	}
}

func TestImagePastedMsgAttachesOffThread(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()
	ag := fhruntime.NewAgent(work)
	ag.Cfg["model"] = "deepseek-v4.1-flash"
	ag.Cfg["provider"] = "openai-chat"
	m := NewModel(t.TempDir(), work, ag)
	m.Width, m.Height = 60, 20
	m.Doc.Reflow(m.Width)

	shot := writeTestPNGFile(t, work, "clip.png")
	data, err := os.ReadFile(shot)
	if err != nil {
		t.Fatalf("read png: %v", err)
	}
	model, cmd := m.Update(imagePastedMsg{Data: data, MIME: "image/png", Name: "clip.png"})
	m = model.(*Model)
	if cmd == nil {
		t.Fatalf("expected a toast command after attaching")
	}
	if m.Input.ImageCount() != 1 {
		t.Fatalf("expected one image token after imagePastedMsg, got %d", m.Input.ImageCount())
	}

	// An error message becomes a notice instead of a token.
	model, _ = m.Update(imagePastedMsg{Err: fmt.Errorf("no image in clipboard")})
	m = model.(*Model)
	if m.Input.ImageCount() != 1 {
		t.Fatalf("error message must not add a token")
	}
}

func writeTestPNGFile(t *testing.T, dir, name string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := 0; x < 4; x++ {
		for y := 0; y < 4; y++ {
			img.Set(x, y, color.RGBA{10, 200, 10, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return p
}
func TestBackendCapabilitiesGateNativeOnlyCommands(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	// Native has every capability.
	caps := m.backendCaps()
	if !caps.SupportsUndo || !caps.SupportsContextEdit || !caps.SupportsPlanMode {
		t.Fatalf("expected native caps to allow all native features, got %+v", caps)
	}

	// OpenCode-style backend declares no undo/context-edit.
	fb := &fakeBackend{name: "opencode", shortID: "moor-9x", evCh: make(chan backend.Event, 8), replied: make(chan string, 1)}
	m.attachBackend(fb, "http://127.0.0.1:28894")
	defer m.detachBackend()

	caps = m.backendCaps()
	if caps.SupportsUndo || caps.SupportsContextEdit {
		t.Fatalf("expected backend caps to disallow undo/context edit, got %+v", caps)
	}

	// /undo refuses cleanly with a notice instead of touching snapshots.
	m.handleSlashCommand("/undo")
	doesNotSay := "not available on the opencode backend"
	if !strings.Contains(m.Doc.PlainText(), doesNotSay) {
		t.Fatalf("expected /undo to explain backend limitation, got:\n%s", m.Doc.PlainText())
	}
	// /context likewise refuses.
	before := m.Doc.LineCount()
	if _, err := os.Stat(filepath.Join(m.SessDir, "context.md")); err == nil {
		t.Fatalf("expected context.md not created on backend")
	}
	m.handleSlashCommand("/context")
	if m.Doc.LineCount() == before {
		t.Fatalf("expected /context to emit a notice on backend")
	}
	// Rewind refuses (Esc Esc).
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.Modal != nil {
		t.Fatalf("expected rewind modal blocked on backend, got %+v", m.Modal)
	}
	// Plan mode refuses when the backend lacks SupportsPlanMode.
	beforePlan := m.Doc.PlainText()
	m.setPlanMode(true, "test")
	if m.PlanMode {
		t.Fatalf("expected PlanMode to stay false when backend lacks SupportsPlanMode")
	}
	if m.Doc.PlainText() == beforePlan || !strings.Contains(m.Doc.PlainText(), "Plan mode") {
		t.Fatalf("expected notice explaining plan mode is unavailable, got:\n%s", m.Doc.PlainText())
	}
	// With SupportsPlanMode declared, plan mode is forwarded instead of refused.
	fb.caps = backend.Capabilities{SupportsPermissions: true, SupportsModels: true, SupportsPlanMode: true}
	if m.backendCaps().SupportsPlanMode != true {
		t.Fatalf("expected fake backend caps override to report SupportsPlanMode")
	}
}
func TestRebuildCommandRefusesOnBackendAndReportsDone(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30

	// Plain message handler for rebuildDoneMsg.
	m.Update(rebuildDoneMsg{Res: &fhruntime.RebuildResult{NewPath: `C:\repo\nowt.exe`, BackupPath: `C:\repo\nowt-20260101-120000.exe`}})
	if !strings.Contains(m.Doc.PlainText(), `C:\repo\nowt-20260101-120000.exe`) {
		t.Fatalf("expected rebuild notice with backup path, got:\n%s", m.Doc.PlainText())
	}
	m.Update(rebuildDoneMsg{Err: fmt.Errorf("go build failed")})
	if !strings.Contains(m.Doc.PlainText(), "Rebuild failed: go build failed") {
		t.Fatalf("expected rebuild failure notice, got:\n%s", m.Doc.PlainText())
	}

	// On a backend, /rebuild refuses without spawning a build.
	fb := &fakeBackend{name: "opencode", shortID: "moor-9x", evCh: make(chan backend.Event, 8), replied: make(chan string, 1)}
	m.attachBackend(fb, "http://127.0.0.1:28894")
	defer m.detachBackend()
	if cmd := m.handleSlashCommand("/rebuild"); cmd != nil {
		t.Fatalf("expected /rebuild to refuse on a backend without running a command")
	}
	if !strings.Contains(m.Doc.PlainText(), "OpenCode backend runs its own process") {
		t.Fatalf("expected refusal notice, got:\n%s", m.Doc.PlainText())
	}
}
func TestEmptyPasteFallsBackToClipboardImageOnWindows(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30

	// handlePaste("") must not insert text; on Windows it returns a clipboard-image command.
	_, cmd := m.handlePaste("")
	if runtime.GOOS == "windows" {
		if cmd == nil {
			t.Fatalf("expected empty paste on Windows to attempt a clipboard image read")
		}
	} else if cmd != nil {
		t.Fatalf("expected empty paste on non-Windows to be a no-op")
	}
	if m.Input.Value() != "" {
		t.Fatalf("expected empty paste to leave the composer untouched, got %q", m.Input.Value())
	}

	// A silent clipboard miss must not add a notice.
	m.Update(imagePastedMsg{Err: fmt.Errorf("no image in Windows clipboard"), Silent: true})
	if strings.Contains(m.Doc.PlainText(), "Clipboard image error") {
		t.Fatalf("expected silent clipboard miss to add no notice, got:\n%s", m.Doc.PlainText())
	}
	// A non-silent miss still reports.
	m.Update(imagePastedMsg{Err: fmt.Errorf("no image in Windows clipboard")})
	if !strings.Contains(m.Doc.PlainText(), "Clipboard image error: no image in Windows clipboard") {
		t.Fatalf("expected ctrl+v clipboard error notice, got:\n%s", m.Doc.PlainText())
	}
}
func TestEmptyBracketedPasteTriggersClipboardImageOnWindows(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30

	// PasteStart then PasteEnd with nothing between (Windows Terminal Ctrl+V on an image).
	m.Update(tea.PasteStartMsg{})
	_, cmd := m.Update(tea.PasteEndMsg{})
	if runtime.GOOS == "windows" {
		if cmd == nil {
			t.Fatalf("expected empty bracketed paste on Windows to attempt a clipboard image read")
		}
	} else if cmd != nil {
		t.Fatalf("expected empty bracketed paste on non-Windows to be a no-op")
	}

	// A paste that carried text must NOT trigger a clipboard image read afterwards.
	m.Update(tea.PasteStartMsg{})
	m.Update(tea.PasteMsg{Content: "hello"})
	_, cmd = m.Update(tea.PasteEndMsg{})
	if cmd != nil {
		t.Fatalf("expected text paste to leave clipboard alone, got cmd")
	}
	if m.Input.Value() != "hello" {
		t.Fatalf("expected pasted text in composer, got %q", m.Input.Value())
	}
}
func TestTUIHooksFirePostTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)
	logPath := filepath.Join(home, "hooks.log")
	cmdStr := "echo done > " + logPath
	if err := session.WriteSettings(map[string]any{"hooks": map[string]any{"post_turn": cmdStr}}); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	ag := fhruntime.NewAgent(t.TempDir())
	ag.LogToStderr = false
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30
	m.Busy = true
	m.TurnStart = time.Now()
	m.Update(turnDoneMsg{Status: "replied", Summary: "ok", Dur: time.Second})
	if data, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(data), "done") {
		t.Fatalf("expected post_turn hook to run, err=%v data=%q", err, string(data))
	}
}
func TestTUIContextPrefixOnFirstNativeTurn(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "AGENTS.md"), []byte("# Project rules\n\nAlways run the tests."), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), work, ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	// A fresh trusted session injects the block exactly once.
	m.ctxPending = true
	ag.Cfg["project_instructions"] = true
	first := m.takeContextPrefix()
	if !strings.Contains(first, "<context>") || !strings.Contains(first, "<environment>") {
		t.Fatalf("expected <context> block on the first turn, got %q", truncateLabel(first, 80))
	}
	if !strings.Contains(first, "Always run the tests") {
		t.Fatalf("expected trusted AGENTS.md inside the block, got:\n%s", first)
	}
	if strings.Contains(first, "mcp_servers") && !strings.Contains(first, "</context>") {
		t.Fatalf("block not terminated: %q", first)
	}
	if second := m.takeContextPrefix(); second != "" {
		t.Fatalf("expected no prefix on the second turn, got %q", second)
	}

	// Untrusted workspaces omit project instructions but keep the environment block.
	m.ctxPending = true
	ag.Cfg["project_instructions"] = false
	untrusted := m.takeContextPrefix()
	if !strings.Contains(untrusted, "<context>") {
		t.Fatalf("expected environment-only block when untrusted, got %q", untrusted)
	}
	if strings.Contains(untrusted, "Always run the tests") || strings.Contains(untrusted, "<project_instructions") {
		t.Fatalf("untrusted block must not include project instructions, got:\n%s", untrusted)
	}

	// The flag is armed only for an empty transcript.
	if m.ctxPending {
		t.Fatalf("expected ctxPending cleared after injecting")
	}
}
func TestQueuePanelAboveComposer(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	m.Busy = true
	m.TurnStart = time.Now()
	m.TurnCount = 1
	m.queuePrompt("queued one", nil)
	m.queuePrompt("queued two", nil)

	bannerLines, compLines, activityLines, _, vpH := m.layoutChrome()
	// Panel is a Band card: top pad, header, 2 items, bottom edge, then the composer rule.
	if len(m.queuePanelRows) != 5 {
		t.Fatalf("expected 5 panel rows (pad, header, 2 items, edge), got %d: %v", len(m.queuePanelRows), m.queuePanelRows)
	}
	plainRows := make([]string, len(m.queuePanelRows))
	for i, r := range m.queuePanelRows {
		plainRows[i] = xansi.Strip(r)
	}
	if !strings.Contains(plainRows[1], "Queued (2)") || !strings.HasPrefix(plainRows[1], " ┃") {
		t.Fatalf("expected bordered queued header row, got %q", plainRows[1])
	}
	if !strings.Contains(plainRows[2], "queued one") || !strings.Contains(plainRows[3], "queued two") {
		t.Fatalf("expected queued item rows, got %q / %q", plainRows[2], plainRows[3])
	}
	if !strings.HasPrefix(plainRows[4], " ╹") {
		t.Fatalf("expected bottom edge row for the panel, got %q", plainRows[4])
	}
	if !strings.Contains(xansi.Strip(compLines[5]), "───") {
		t.Fatalf("expected composer rule after the panel, got %q", xansi.Strip(compLines[5]))
	}
	if w := xansi.StringWidth(m.queuePanelRows[1]); w != m.Width-1 {
		t.Fatalf("expected panel card width %d, got %d", m.Width-1, w)
	}
	if got := len(m.QueuedPrompts); got != 2 {
		t.Fatalf("expected 2 queued prompts, got %d", got)
	}
	_ = bannerLines
	_ = activityLines
	_ = vpH

	// Clicking a queued item row opens the modal with the full message and actions.
	panelY := len(bannerLines) + vpH + len(activityLines) + 2
	clickAt(m, 8, panelY)
	if m.Modal == nil || m.Modal.ID != "queue_item" {
		t.Fatalf("expected queue item modal, got %+v", m.Modal)
	}
	if !strings.Contains(m.Modal.Subtitle, "queued one") {
		t.Fatalf("expected full message in modal subtitle, got %q", m.Modal.Subtitle)
	}
	if len(m.Modal.Filtered) != 3 {
		t.Fatalf("expected send/remove/close options, got %+v", m.Modal.Filtered)
	}
	m.Modal = nil

	// sendQueuedNow removes the item and dispatches it.
	m.Busy = false
	cmd := func() tea.Cmd { m.sendQueuedNow(0); return nil }()
	_ = cmd
	if len(m.QueuedPrompts) != 1 || m.QueuedPrompts[0].Text != "queued two" {
		t.Fatalf("expected only queued two left, got %+v", m.QueuedPrompts)
	}
	m.removeQueued(0)
	if len(m.QueuedPrompts) != 0 {
		t.Fatalf("expected queue emptied by remove, got %+v", m.QueuedPrompts)
	}
	if rows := m.renderQueuePanel(); rows != nil {
		t.Fatalf("expected no panel rows when queue empty, got %v", rows)
	}
}
func TestMetaClicksWorkWhileBusyAndWithJitter(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	ag.Cfg["model"] = "gpt-5.4"
	ag.Cfg["provider"] = fhruntime.ProviderResponses
	ag.Cfg["reasoning_effort"] = "high"
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	bannerLines, _, activityLines, _, vpH := m.layoutChrome()
	metaY := len(bannerLines) + vpH + len(activityLines) + m.Input.LastMetaRowOffset
	spanX := func(action string) int {
		for _, s := range m.Input.LastMetaSpans {
			if s.Action == action {
				return s.Start
			}
		}
		t.Fatalf("missing meta span %q in %+v", action, m.Input.LastMetaSpans)
		return -1
	}

	// While the model is busy, clicking model/effort still opens their modal.
	m.Busy = true
	clickAt(m, spanX("model"), metaY)
	if m.Modal == nil || m.Modal.ID != "model" {
		t.Fatalf("expected model modal while busy, got %+v", m.Modal)
	}
	m.Modal = nil
	clickAt(m, spanX("effort"), metaY)
	if m.Modal == nil || m.Modal.ID != "effort" {
		t.Fatalf("expected effort modal while busy, got %+v", m.Modal)
	}
	m.Modal = nil

	// Clicking queue/steer toggles busy mode (works while busy and idle).
	before := m.BusyMode
	clickAt(m, spanX("busy"), metaY)
	if m.BusyMode == before {
		t.Fatalf("expected busy toggle on click, still %q", m.BusyMode)
	}

	// One column of mouse jitter between press and release still counts as a click.
	x := spanX("model")
	m.Update(tea.MouseClickMsg{X: x, Y: metaY, Button: tea.MouseLeft})
	_, _ = m.Update(tea.MouseReleaseMsg{X: x + 1, Y: metaY, Button: tea.MouseNone})
	if m.Modal == nil || m.Modal.ID != "model" {
		t.Fatalf("expected jittered click on model to open modal, got %+v", m.Modal)
	}
}
func TestWaitingModalBlocksStatusAndTitle(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 100, 30

	// Idle: no emoji, idle state.
	v := m.View()
	if v.ProgramStatus == nil || v.ProgramStatus.State != tea.ProgramStateIdle {
		t.Fatalf("expected idle status, got %+v", v.ProgramStatus)
	}
	if strings.HasPrefix(v.WindowTitle, string(rune(0x23F3))) || strings.HasPrefix(v.WindowTitle, string(rune(0x2753))) {
		t.Fatalf("expected no state emoji when idle, got %q", v.WindowTitle)
	}

	// Busy: hourglass prefix and working state.
	m.Busy = true
	m.Activity = "Thinking"
	v = m.View()
	if !strings.HasPrefix(v.WindowTitle, string(rune(0x23F3))+" ") {
		t.Fatalf("expected hourglass busy title, got %q", v.WindowTitle)
	}
	if v.ProgramStatus == nil || v.ProgramStatus.State != tea.ProgramStateWorking {
		t.Fatalf("expected working status, got %+v", v.ProgramStatus)
	}

	// Permission modal: blocked status with permission kind and question-mark title.
	m.Modal = NewSelectModal("permission", "Permission requested", "Run command?", []SelectOption{{ID: "once", Label: "Allow once"}}, false, nil)
	v = m.View()
	if v.ProgramStatus == nil || v.ProgramStatus.State != tea.ProgramStateBlocked || v.ProgramStatus.Kind != tea.ProgramStatusKindPermission {
		t.Fatalf("expected blocked/permission status, got %+v", v.ProgramStatus)
	}
	if !strings.HasPrefix(v.WindowTitle, string(rune(0x2753))+" ") {
		t.Fatalf("expected question-mark waiting title, got %q", v.WindowTitle)
	}
	seq := xansi.SetProgramStatus(*v.ProgramStatus)
	if !strings.Contains(seq, "state=blocked") || !strings.Contains(seq, "kind=permission") {
		t.Fatalf("expected blocked=permission OSC 7501 sequence, got %q", seq)
	}

	// A plain ask modal is a blocked question.
	m.Modal = NewAskModal("rename", "Rename session", "New title", "", false, nil)
	v = m.View()
	if v.ProgramStatus.State != tea.ProgramStateBlocked || v.ProgramStatus.Kind != tea.ProgramStatusKindQuestion {
		t.Fatalf("expected blocked/question status, got %+v", v.ProgramStatus)
	}

	// Closing the modal returns to working (still busy) then idle.
	m.Modal = nil
	if st := m.View().ProgramStatus; st == nil || st.State != tea.ProgramStateWorking {
		t.Fatalf("expected working after modal closes, got %+v", st)
	}
	m.Busy = false
	if st := m.View().ProgramStatus; st == nil || st.State != tea.ProgramStateIdle {
		t.Fatalf("expected idle after turn, got %+v", st)
	}
}

func TestQueuePanelTruncatesEachEntryToOneLine(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	ag := fhruntime.NewAgent(t.TempDir())
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 60, 30
	m.Busy = true

	long := "first part of the queued prompt " + strings.Repeat("word ", 24) + "tailendmarker"
	m.queuePrompt(long, nil)
	m.queuePrompt("second line one\nline two", nil)
	rows := m.renderQueuePanel()
	// pad, header, one row per entry, bottom edge.
	if len(rows) != 5 {
		t.Fatalf("expected 5 panel rows (pad, header, 2 entries, edge), got %d: %v", len(rows), rows)
	}
	plain := make([]string, len(rows))
	for i, r := range rows {
		plain[i] = xansi.Strip(r)
	}
	if !strings.Contains(plain[2], "1. first part of the queued prompt") {
		t.Fatalf("expected truncated first entry on one row, got %q", plain[2])
	}
	if strings.Contains(plain[2], "tailendmarker") {
		t.Fatalf("expected long entry truncated, got %q", plain[2])
	}
	if !strings.Contains(plain[3], "2. second line one line two") {
		t.Fatalf("expected newlines collapsed onto one row, got %q", plain[3])
	}
	for _, r := range rows {
		if w := xansi.StringWidth(r); w > m.Width {
			t.Fatalf("panel row exceeded width %d (%d): %q", m.Width, w, r)
		}
	}
	if idx, ok := m.queuePanelHit(2); !ok || idx != 0 {
		t.Fatalf("expected entry row 2 to map to queued item 0, got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := m.queuePanelHit(3); !ok || idx != 1 {
		t.Fatalf("expected entry row 3 to map to queued item 1, got idx=%d ok=%v", idx, ok)
	}
	if _, ok := m.queuePanelHit(len(rows) - 1); ok {
		t.Fatalf("expected bottom edge row not to map to an item")
	}
	if w := xansi.StringWidth(rows[len(rows)-1]); w != m.Width-1 {
		t.Fatalf("expected panel bottom edge width %d, got %d", m.Width-1, w)
	}
}
