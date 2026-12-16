package tui

import (
	"strings"
	"testing"
	"time"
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
	t.Setenv("FREEHAND_HOME", t.TempDir())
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
	fi := &FileIndex{Files: []string{"src/deep/app.go", "internal/tui/app.go", "README.md", "cmd/freehand/main.go"}}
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
		{ID: "a", Label: "DeepSeek V4.1 Flash", Right: "$0.14/$0.28", FooterDetail: "deepseek-v4.1-flash · OpenCode Go · 128K ctx", Searchable: "opencode-go deepseek-v4.1-flash"},
		{Header: true, Label: "OpenAI"},
		{ID: "b", Label: "GPT-6.1 Sol", Right: "$2/$10", FooterDetail: "gpt-6.1-sol · OpenAI", Searchable: "openai gpt-6.1-sol"},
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
	if !strings.Contains(r1, "$0.14/$0.28") || !strings.Contains(r1, "deepseek-v4.1-flash · OpenCode Go") {
		t.Fatalf("expected price column and focused detail strip in render:\n%s", r1)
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
