package tui

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

type BlockKind string

const (
	BlockHeader        BlockKind = "header"
	BlockBanner        BlockKind = "banner"
	BlockUserBand      BlockKind = "user_band"
	BlockReplyMarkdown BlockKind = "reply_markdown"
	BlockCommandGroup  BlockKind = "command_group"
	BlockToolResult    BlockKind = "tool_result"
	BlockDiff          BlockKind = "diff"
	BlockContextEdit   BlockKind = "context_edit"
	BlockNotice        BlockKind = "notice"
	BlockTurnClose     BlockKind = "turn_close"
)

type CommandVerb string

const (
	VerbSearch CommandVerb = "Search"
	VerbRead   CommandVerb = "Read"
	VerbList   CommandVerb = "List"
	VerbRun    CommandVerb = "Run"
)

type CommandItem struct {
	Command string
	Output  string
	Exit    int
	Verb    CommandVerb
	Label   string
}

type LogBlock struct {
	ID         int
	Kind       BlockKind
	TurnIndex  int
	Text       string
	Secondary  string
	OK         bool
	Duration   time.Duration
	Commands   []CommandItem
	Expanded   bool
	OldLines   []string
	NewLines   []string
	StartLine  int
	LineCount  int
	PlainLines []string
	Styled     []string
}

const (
	CommandsSummary  = 0
	CommandsExpanded = 1
	CommandsHidden   = 2
)

// LogDocument stores structured conversation blocks, caches rendered ANSI lines at the
// active width, supports 3-level command folding (Ctrl-O), retry DropFrom, Alt+Up/Down user jumps,
// Ctrl-F search highlights, and 5,000-line plain scrollback export.
type LogDocument struct {
	Blocks          []*LogBlock
	Width           int
	PanelWidth      int
	Palette         Palette
	ExpandAll       bool
	CommandLevel    int
	SearchQuery     string
	MathMode        string
	MathRendererCmd string
	NextID          int
	lines           []string
	plainLines      []string
	matchLines      []int
	activeMatch     int
}

func NewLogDocument(p Palette, width int) *LogDocument {
	if width <= 0 {
		width = 80
	}
	return &LogDocument{
		Palette:    p,
		Width:      width,
		PanelWidth: width,
		MathMode:   "auto",
		NextID:     1,
	}
}

func (d *LogDocument) AppendHeader(title, subtitle string) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockHeader,
		Text:      title,
		Secondary: subtitle,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendBanner(version string, infoLines []string, drawn bool) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:       id,
		Kind:     BlockBanner,
		Text:     version,
		OldLines: append([]string(nil), infoLines...),
		OK:       drawn,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendUserBand(text string, turnIdx int) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockUserBand,
		Text:      text,
		TurnIndex: turnIdx,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendReply(md string) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:   id,
		Kind: BlockReplyMarkdown,
		Text: md,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

// AppendCommand appends a shell/bash command execution to the tail BlockCommandGroup
// if the immediately preceding block is also a CommandGroup, enabling clean grouping/folding.
func (d *LogDocument) AppendCommand(cmd, output string, exit int) int {
	item := ClassifyCommand(cmd, output, exit)
	if len(d.Blocks) > 0 && d.Blocks[len(d.Blocks)-1].Kind == BlockCommandGroup {
		last := d.Blocks[len(d.Blocks)-1]
		last.Commands = append(last.Commands, item)
		d.renderBlock(last)
		d.rebuildOffsets()
		return last.ID
	}
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:       id,
		Kind:     BlockCommandGroup,
		Commands: []CommandItem{item},
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendToolResult(label, body string, ok bool) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockToolResult,
		Text:      label,
		Secondary: body,
		OK:        ok,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendDiff(title, diffText string) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockDiff,
		Text:      title,
		Secondary: diffText,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendContextEdit(label, note string) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockContextEdit,
		Text:      label,
		Secondary: note,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendNotice(msg string, ok bool) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:   id,
		Kind: BlockNotice,
		Text: msg,
		OK:   ok,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

func (d *LogDocument) AppendTurnClose(dur time.Duration, ok bool, note string) int {
	id := d.NextID
	d.NextID++
	b := &LogBlock{
		ID:        id,
		Kind:      BlockTurnClose,
		Duration:  dur,
		OK:        ok,
		Secondary: note,
	}
	d.Blocks = append(d.Blocks, b)
	d.renderBlock(b)
	d.rebuildOffsets()
	return id
}

// DropFrom removes block with id and all subsequent blocks (for clean retry/rewind).
func (d *LogDocument) DropFrom(id int) bool {
	for i, b := range d.Blocks {
		if b.ID == id {
			d.Blocks = d.Blocks[:i]
			d.rebuildOffsets()
			return true
		}
	}
	return false
}

func (d *LogDocument) LastBlockID() int {
	if len(d.Blocks) == 0 {
		return 0
	}
	return d.Blocks[len(d.Blocks)-1].ID
}

// CycleCommandLevel cycles Ctrl-O command visibility: summary (0) -> expanded (1) -> hidden (2) -> summary (0).
func (d *LogDocument) CycleCommandLevel() int {
	d.CommandLevel = (d.CommandLevel + 1) % 3
	d.ExpandAll = d.CommandLevel == CommandsExpanded
	for _, b := range d.Blocks {
		if b.Kind == BlockCommandGroup || b.Kind == BlockToolResult {
			d.renderBlock(b)
		}
	}
	d.rebuildOffsets()
	return d.CommandLevel
}

func (d *LogDocument) ToggleExpandAll() bool {
	d.CycleCommandLevel()
	return d.ExpandAll
}

// ToggleBlockAt toggles expansion on the collapsible command or tool block containing lineIdx.
func (d *LogDocument) ToggleBlockAt(lineIdx int) bool {
	for _, b := range d.Blocks {
		if lineIdx >= b.StartLine && lineIdx < b.StartLine+b.LineCount {
			if b.Kind != BlockCommandGroup && b.Kind != BlockToolResult {
				return false
			}
			b.Expanded = !b.Expanded
			d.renderBlock(b)
			d.rebuildOffsets()
			return true
		}
	}
	return false
}

func (d *LogDocument) SetPalette(p Palette) {
	if d.Palette.Name == p.Name {
		return
	}
	d.Palette = p
	d.Reflow(d.Width)
}

func (d *LogDocument) SetMathMode(mode string) {
	d.MathMode = mode
	d.Reflow(d.Width)
}

func (d *LogDocument) Reflow(width int) {
	if width < 20 {
		width = 20
	}
	d.Width = width
	if d.PanelWidth < width {
		d.PanelWidth = width
	}
	for _, b := range d.Blocks {
		d.renderBlock(b)
	}
	d.rebuildOffsets()
}

func (d *LogDocument) ReflowWithPanel(textWidth, panelWidth int) {
	if panelWidth < 20 {
		panelWidth = 20
	}
	d.PanelWidth = panelWidth
	d.Reflow(textWidth)
}

func (d *LogDocument) Lines() []string {
	return d.lines
}

func (d *LogDocument) LineCount() int {
	return len(d.lines)
}

func (d *LogDocument) PlainText() string {
	return strings.Join(d.plainLines, "\n")
}

func (d *LogDocument) PlainLine(idx int) string {
	if idx < 0 || idx >= len(d.plainLines) {
		return ""
	}
	return d.plainLines[idx]
}

// ScrollbackPlain returns up to maxLines trailing non-blank plain lines for stdout after alt-screen exit.
func (d *LogDocument) ScrollbackPlain(maxLines int) string {
	end := len(d.plainLines)
	for end > 0 && strings.TrimSpace(d.plainLines[end-1]) == "" {
		end--
	}
	if end == 0 {
		return ""
	}
	start := 0
	if maxLines > 0 && end > maxLines {
		start = end - maxLines
	}
	for start < end && strings.TrimSpace(d.plainLines[start]) == "" {
		start++
	}
	return strings.Join(d.plainLines[start:end], "\n")
}

// UserBandOffsets returns start line indices for each user turn band (for Alt+Up / Alt+Down).
func (d *LogDocument) UserBandOffsets() []int {
	var out []int
	for _, b := range d.Blocks {
		if b.Kind == BlockUserBand {
			out = append(out, b.StartLine)
		}
	}
	return out
}

// SetSearch finds matching lines for Ctrl-F search and returns match line indices.
func (d *LogDocument) SetSearch(query string) []int {
	d.SearchQuery = strings.TrimSpace(query)
	d.matchLines = nil
	d.activeMatch = 0
	if d.SearchQuery == "" {
		return nil
	}
	qLower := strings.ToLower(d.SearchQuery)
	for i, pl := range d.plainLines {
		if strings.Contains(strings.ToLower(pl), qLower) {
			d.matchLines = append(d.matchLines, i)
		}
	}
	return d.matchLines
}

func (d *LogDocument) NextMatch(delta int) (int, int, int) {
	if len(d.matchLines) == 0 {
		return -1, 0, 0
	}
	d.activeMatch = (d.activeMatch + delta) % len(d.matchLines)
	if d.activeMatch < 0 {
		d.activeMatch += len(d.matchLines)
	}
	return d.matchLines[d.activeMatch], d.activeMatch + 1, len(d.matchLines)
}

func (d *LogDocument) MatchSet() map[int]bool {
	m := make(map[int]bool, len(d.matchLines))
	for _, idx := range d.matchLines {
		m[idx] = true
	}
	return m
}

// ExtractRange copies plain text between screen-clamped start and end lines.
func (d *LogDocument) ExtractRange(startLine, startCol, endLine, endCol int) string {
	if len(d.plainLines) == 0 {
		return ""
	}
	if startLine > endLine || (startLine == endLine && startCol > endCol) {
		startLine, endLine = endLine, startLine
		startCol, endCol = endCol, startCol
	}
	if startLine < 0 {
		startLine = 0
	}
	if endLine >= len(d.plainLines) {
		endLine = len(d.plainLines) - 1
	}
	var out []string
	for ln := startLine; ln <= endLine; ln++ {
		runes := []rune(d.plainLines[ln])
		a := 0
		b := len(runes)
		if ln == startLine && startCol > 0 {
			a = startCol
			if a > len(runes) {
				a = len(runes)
			}
		}
		if ln == endLine && endCol >= 0 && endCol+1 < len(runes) {
			b = endCol + 1
		}
		if b < a {
			b = a
		}
		out = append(out, string(runes[a:b]))
	}
	return strings.Join(out, "\n")
}

func (d *LogDocument) rebuildOffsets() {
	d.lines = d.lines[:0]
	d.plainLines = d.plainLines[:0]
	cur := 0
	for _, b := range d.Blocks {
		b.StartLine = cur
		b.LineCount = len(b.Styled)
		d.lines = append(d.lines, b.Styled...)
		if len(b.PlainLines) == len(b.Styled) {
			d.plainLines = append(d.plainLines, b.PlainLines...)
		} else {
			for _, sl := range b.Styled {
				d.plainLines = append(d.plainLines, xansi.Strip(sl))
			}
		}
		cur += b.LineCount
	}
	if d.SearchQuery != "" {
		d.SetSearch(d.SearchQuery)
	}
}

func (d *LogDocument) renderBlock(b *LogBlock) {
	p := d.Palette
	w := d.Width
	if w < 24 {
		w = 24
	}
	panelW := d.PanelWidth
	if panelW < w {
		panelW = w
	}
	replyPad := "  "
	contentW := w - 4
	if contentW < 16 {
		contentW = 16
	}

	switch b.Kind {
	case BlockHeader:
		textMax := maxInt(12, contentW-7)
		badgeTop := StyleFG(p.Code).Render("╭───╮")
		badgeMid := StyleFG(p.Code).Render("│ ") + StyleFGBold(p.Accent).Render("╱") + StyleFG(p.Code).Render(" │")
		badgeBot := StyleFG(p.Code).Render("╰───╯")
		label := b.Text
		if label == "" {
			label = "n o w t"
		}
		row1 := " " + badgeTop
		row2 := " " + badgeMid + "  " + StyleFGBold(p.Text).Render(truncateLabel(label, textMax))
		if b.Secondary != "" {
			row2 += "  " + StyleFG(p.Dim).Render(truncateLabel(b.Secondary, textMax))
		}
		row3 := " " + badgeBot
		b.Styled = []string{"", row1, row2, row3, ""}

	case BlockBanner:
		rows := Banner(p, b.Text, b.OldLines, b.OK)
		b.Styled = append([]string{""}, rows...)
		b.Styled = append(b.Styled, "")

	case BlockUserBand:
		bandBG := lipgloss.Color(p.Band)
		barFG := lipgloss.Color(p.Code)
		bandStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
		topBar := lipgloss.NewStyle().Foreground(barFG).Render("▖")
		midBar := lipgloss.NewStyle().Background(bandBG).Foreground(barFG).Render("▌")
		botBar := lipgloss.NewStyle().Foreground(barFG).Render("▘")

		cardW := panelW - 2 // 1-col breathing margin left & right across full viewport
		leftMargin := " "
		if cardW < 12 {
			cardW = panelW
			leftMargin = ""
		}
		innerMax := w - 5 // wrap text at max_line_width while panel stretches to panelW
		if innerMax > cardW-3 {
			innerMax = cardW - 3
		}
		if innerMax < 8 {
			innerMax = 8
		}
		wrapped := WrapText(b.Text, innerMax)
		topRow := leftMargin + topBar + lipgloss.NewStyle().Foreground(bandBG).Render(strings.Repeat("▄", cardW-1))
		botRow := leftMargin + botBar + lipgloss.NewStyle().Foreground(bandBG).Render(strings.Repeat("▀", cardW-1))

		out := make([]string, 0, len(wrapped)+4)
		pl := make([]string, 0, len(wrapped)+4)
		out = append(out, "", topRow)
		pl = append(pl, "", "")
		for _, line := range wrapped {
			fill := cardW - 3 - xansi.StringWidth(line)
			if fill < 0 {
				fill = 0
			}
			row := leftMargin + midBar + bandStyle.Render("  "+line+strings.Repeat(" ", fill))
			out = append(out, row)
			pl = append(pl, leftMargin+"   "+line)
		}
		out = append(out, botRow, "")
		pl = append(pl, "", "")
		b.Styled = out
		b.PlainLines = pl

	case BlockReplyMarkdown:
		rendered, plainR := RenderMarkdownWithMath(b.Text, p, contentW, d.MathMode, d.MathRendererCmd)
		out := make([]string, 0, len(rendered)+1)
		pl := make([]string, 0, len(rendered)+1)
		for i, ln := range rendered {
			if IsGraphicsLine(ln) {
				out = append(out, ln)
				pl = append(pl, "")
				continue
			}
			out = append(out, replyPad+ln)
			pStr := xansi.Strip(ln)
			if i < len(plainR) {
				pStr = plainR[i]
			}
			pl = append(pl, replyPad+pStr)
		}
		out = append(out, "")
		pl = append(pl, "")
		b.Styled = out
		b.PlainLines = pl

	case BlockCommandGroup:
		if d.CommandLevel == CommandsHidden && !b.Expanded {
			b.Styled = nil
			return
		}
		b.Styled = d.renderCommandGroup(b, replyPad+"  ", maxInt(12, contentW-2))

	case BlockToolResult:
		if d.CommandLevel == CommandsHidden && !b.Expanded {
			b.Styled = nil
			return
		}
		dot := StyleFG(p.OK).Render("●")
		if !b.OK {
			dot = StyleFG(p.Err).Render("●")
		}
		var out []string
		out = append(out, replyPad+dot+" "+StyleFGBold(p.Text).Render(b.Text))
		if strings.TrimSpace(b.Secondary) != "" {
			raw := strings.Split(strings.TrimRight(strings.ReplaceAll(b.Secondary, "\r\n", "\n"), "\n"), "\n")
			maxShow := 8
			if d.ExpandAll || b.Expanded {
				maxShow = 500
			}
			shown := raw
			omitted := 0
			if len(raw) > maxShow {
				shown = raw[len(raw)-maxShow:]
				omitted = len(raw) - maxShow
			}
			if omitted > 0 {
				out = append(out, replyPad+"  "+StyleFG(p.Dim).Render(fmt.Sprintf("… %d earlier lines (ctrl+o to expand)", omitted)))
			}
			for _, l := range shown {
				for _, wl := range WrapText(l, contentW-2) {
					out = append(out, replyPad+"  "+StyleFG(p.Dim).Render(wl))
				}
			}
		}
		b.Styled = out

	case BlockDiff:
		var out []string
		out = append(out, replyPad+StyleFGBold(p.Text).Render(b.Text))
		diffLines := renderUnifiedDiff(b.Secondary, p, contentW-2)
		for _, dl := range diffLines {
			out = append(out, replyPad+"  "+dl)
		}
		b.Styled = out

	case BlockContextEdit:
		line := replyPad + StyleFG(p.Accent).Render("◆") + " " + StyleFG(p.Dim).Render(b.Text)
		if b.Secondary != "" {
			line += StyleFG(p.Dim).Render(" · " + b.Secondary)
		}
		b.Styled = []string{line}

	case BlockNotice:
		col := p.Dim
		if b.OK {
			col = p.OK
		}
		wrapped := WrapText(b.Text, contentW)
		out := make([]string, 0, len(wrapped))
		for i, wl := range wrapped {
			if i == 0 {
				out = append(out, replyPad+StyleFG(col).Render("· "+wl))
			} else {
				out = append(out, replyPad+"  "+StyleFG(col).Render(wl))
			}
		}
		b.Styled = out

	case BlockTurnClose:
		icon := StyleFG(p.OK).Render("✓")
		if !b.OK {
			icon = StyleFG(p.Warn).Render("!")
		}
		label := FormatDuration(b.Duration)
		if !b.OK && b.Secondary != "" {
			label = b.Secondary
		} else if b.Secondary != "" {
			label += " · " + b.Secondary
		}
		wrapped := WrapText(label, contentW-2)
		out := make([]string, 0, len(wrapped)+1)
		for i, wl := range wrapped {
			if i == 0 {
				out = append(out, replyPad+icon+" "+StyleFG(p.Dim).Render(wl))
			} else {
				out = append(out, replyPad+"  "+StyleFG(p.Dim).Render(wl))
			}
		}
		out = append(out, "")
		b.Styled = out
	}
}

func (d *LogDocument) renderCommandGroup(b *LogBlock, pad string, contentW int) []string {
	p := d.Palette
	cmds := b.Commands
	if len(cmds) == 0 {
		return nil
	}
	expanded := d.ExpandAll || d.CommandLevel == CommandsExpanded || b.Expanded

	counts := map[CommandVerb]int{}
	var failed []CommandItem
	for _, c := range cmds {
		counts[c.Verb]++
		if c.Exit != 0 {
			failed = append(failed, c)
		}
	}

	var out []string
	if len(cmds) == 1 && !expanded {
		c := cmds[0]
		dot := StyleFG(p.OK).Render("●")
		if c.Exit != 0 {
			dot = StyleFG(p.Err).Render("●")
		}
		hint := ""
		hintW := 0
		if c.Exit == 0 && strings.TrimSpace(c.Output) != "" {
			hint = StyleFG(p.Dim).Render("  (ctrl+o)")
			hintW = 10
		}
		head := pad + dot + " " + StyleFGBold(p.Text).Render(string(c.Verb)) + " " + StyleFG(p.Dim).Render(truncateLabel(c.Label, maxInt(8, contentW-10-hintW))) + hint
		out = append(out, head)
		if c.Exit != 0 && strings.TrimSpace(c.Output) != "" {
			out = append(out, renderTailLines(c.Output, 8, pad+"  ", p, contentW-2)...)
		}
		return append(out, "")
	}

	if !expanded {
		var parts []string
		for _, v := range []CommandVerb{VerbSearch, VerbRead, VerbList, VerbRun} {
			if n := counts[v]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", strings.ToLower(string(v)), n))
			}
		}
		summary := fmt.Sprintf("%d commands (%s)", len(cmds), strings.Join(parts, ", "))
		if len(failed) > 0 {
			summary += fmt.Sprintf(" · %d failed", len(failed))
		}
		dot := StyleFG(p.OK).Render("●")
		if len(failed) > 0 {
			dot = StyleFG(p.Err).Render("●")
		}
		out = append(out, pad+dot+" "+StyleFGBold(p.Text).Render(summary)+StyleFG(p.Dim).Render("  (ctrl+o)"))
		showFailed := failed
		if len(showFailed) > 3 {
			showFailed = showFailed[len(showFailed)-3:]
		}
		for _, fc := range showFailed {
			out = append(out, pad+"  "+StyleFG(p.Err).Render(fmt.Sprintf("exit %d: %s", fc.Exit, truncateLabel(fc.Command, contentW-12))))
			out = append(out, renderTailLines(fc.Output, 8, pad+"    ", p, contentW-4)...)
		}
		return append(out, "")
	}

	// Expanded view: show all commands up to 500 output lines each.
	for _, c := range cmds {
		dot := StyleFG(p.OK).Render("●")
		if c.Exit != 0 {
			dot = StyleFG(p.Err).Render("●")
		}
		out = append(out, pad+dot+" "+StyleFGBold(p.Text).Render(string(c.Verb))+" "+StyleFG(p.Dim).Render(truncateLabel(c.Command, contentW-10)))
		out = append(out, renderTailLines(c.Output, 500, pad+"  ", p, contentW-2)...)
	}
	return append(out, "")
}

func renderTailLines(output string, maxLines int, indent string, p Palette, width int) []string {
	cleaned := strings.TrimRight(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	if cleaned == "" {
		return nil
	}
	raw := strings.Split(cleaned, "\n")
	omitted := 0
	if len(raw) > maxLines {
		omitted = len(raw) - maxLines
		raw = raw[len(raw)-maxLines:]
	}
	var out []string
	if omitted > 0 {
		out = append(out, indent+StyleFG(p.Dim).Render(fmt.Sprintf("… %d lines hidden", omitted)))
	}
	for _, l := range raw {
		for _, wl := range WrapText(xansi.Strip(l), width) {
			out = append(out, indent+StyleFG(p.Dim).Render(wl))
		}
	}
	return out
}

func renderUnifiedDiff(diffText string, p Palette, width int) []string {
	lines := strings.Split(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n")
	var out []string
	addStyle := lipgloss.NewStyle().Background(lipgloss.Color(p.AddBG)).Foreground(lipgloss.Color(p.Add))
	delStyle := lipgloss.NewStyle().Background(lipgloss.Color(p.DelBG)).Foreground(lipgloss.Color(p.Del))
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---"):
			out = append(out, StyleFGBold(p.Text).Render(truncateLabel(l, width)))
		case strings.HasPrefix(l, "@@"):
			out = append(out, StyleFG(p.Code).Render(truncateLabel(l, width)))
		case strings.HasPrefix(l, "+"):
			for _, wl := range WrapText(l, width) {
				out = append(out, addStyle.Render(PadRightANSI(wl, width)))
			}
		case strings.HasPrefix(l, "-"):
			for _, wl := range WrapText(l, width) {
				out = append(out, delStyle.Render(PadRightANSI(wl, width)))
			}
		default:
			for _, wl := range WrapText(l, width) {
				out = append(out, StyleFG(p.Dim).Render(wl))
			}
		}
	}
	return out
}

func truncateLabel(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max <= 3 || len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

var pathArgRe = regexp.MustCompile(`[^\s"'|;&]+`)

// ClassifyCommand classifies a shell/bash command into Search, Read, List, or Run
// supporting both POSIX bash and Windows PowerShell/cmd verbs.
func ClassifyCommand(cmd, output string, exit int) CommandItem {
	trim := strings.TrimSpace(cmd)
	low := strings.ToLower(trim)
	verb := VerbRun
	label := trim

	fields := strings.Fields(trim)
	first := ""
	if len(fields) > 0 {
		first = strings.ToLower(filepath.Base(strings.Trim(fields[0], `"'`)))
	}
	switch first {
	case "rg", "grep", "egrep", "fgrep", "ag", "ack", "select-string", "findstr":
		verb = VerbSearch
	case "cat", "head", "tail", "less", "more", "nl", "sed", "get-content", "type":
		if first != "sed" || !strings.Contains(low, " -i") {
			verb = VerbRead
		}
	case "ls", "dir", "find", "fd", "tree", "get-childitem", "gci":
		verb = VerbList
	default:
		if strings.HasPrefix(low, "git diff") || strings.HasPrefix(low, "git log") || strings.HasPrefix(low, "git show") || strings.HasPrefix(low, "git grep") {
			verb = VerbSearch
		} else if strings.HasPrefix(low, "git status") || strings.HasPrefix(low, "git branch") || strings.HasPrefix(low, "git ls-files") {
			verb = VerbList
		}
	}
	return CommandItem{
		Command: trim,
		Output:  output,
		Exit:    exit,
		Verb:    verb,
		Label:   label,
	}
}
