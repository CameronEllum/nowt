package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

type ModalKind string

const (
	ModalNone    ModalKind = ""
	ModalSelect  ModalKind = "select"
	ModalConfirm ModalKind = "confirm"
	ModalAsk     ModalKind = "ask"
	ModalSecret  ModalKind = "secret"
	ModalWait    ModalKind = "wait"
	ModalHelp    ModalKind = "help"
)

type SelectOption struct {
	ID           string
	Label        string
	Detail       string
	Right        string
	FooterDetail string
	Tag          string
	Searchable   string
	Header       bool
	Value        any
}

type ModalAction struct {
	Kind    ModalKind
	ID      string
	Confirmed bool
	Text    string
	Option  *SelectOption
	Extra   string // e.g. "p", "a", "d" on /resume
}

type ModalState struct {
	Kind       ModalKind
	ID         string
	Title      string
	Subtitle   string
	Body       string
	Options    []SelectOption
	Filtered   []SelectOption
	Cursor     int
	Filter     string
	Filterable bool
	AllowCustom bool
	CustomMode      bool
	ExtraKeys       map[string]string // key -> description, e.g. "p": "pin", "a": "archive", "d": "delete"
	ExtraOrder      []string
	ShowDetailStrip bool
	YesLabel        string
	NoLabel    string
	YesFocused bool
	Input      string
	Masked     bool
	WaitTail   []string
	WaitExpand bool
	WaitFrame  int
	WaitStarted time.Time
	Compact    bool
	OnDone     func(act ModalAction)
}

func NewSelectModal(id, title, subtitle string, opts []SelectOption, filterable bool, onDone func(ModalAction)) *ModalState {
	m := &ModalState{
		Kind:       ModalSelect,
		ID:         id,
		Title:      title,
		Subtitle:   subtitle,
		Options:    append([]SelectOption(nil), opts...),
		Filterable: filterable,
		Compact:    len(opts) <= 6,
		OnDone:     onDone,
	}
	m.ApplyFilter()
	return m
}

func NewConfirmModal(id, title, body, yesLabel, noLabel string, onDone func(ModalAction)) *ModalState {
	if yesLabel == "" {
		yesLabel = "Yes"
	}
	if noLabel == "" {
		noLabel = "No"
	}
	return &ModalState{
		Kind:       ModalConfirm,
		ID:         id,
		Title:      title,
		Body:       body,
		YesLabel:   yesLabel,
		NoLabel:    noLabel,
		YesFocused: true,
		OnDone:     onDone,
	}
}

func NewAskModal(id, title, subtitle, initial string, masked bool, onDone func(ModalAction)) *ModalState {
	kind := ModalAsk
	if masked {
		kind = ModalSecret
	}
	return &ModalState{
		Kind:     kind,
		ID:       id,
		Title:    title,
		Subtitle: subtitle,
		Input:    initial,
		Masked:   masked,
		OnDone:   onDone,
	}
}

func NewWaitModal(id, title, subtitle string) *ModalState {
	return &ModalState{
		Kind:        ModalWait,
		ID:          id,
		Title:       title,
		Subtitle:    subtitle,
		WaitStarted: time.Now(),
	}
}

func NewHelpModal() *ModalState {
	return &ModalState{
		Kind:  ModalHelp,
		ID:    "help",
		Title: "Keyboard shortcuts & commands",
	}
}

func (m *ModalState) ApplyFilter() {
	q := strings.ToLower(strings.TrimSpace(m.Filter))
	if q == "" {
		m.Filtered = append([]SelectOption(nil), m.Options...)
	} else {
		var hits []SelectOption
		var pendingHeader *SelectOption
		for i := range m.Options {
			o := m.Options[i]
			if o.Header {
				h := o
				pendingHeader = &h
				continue
			}
			hay := strings.ToLower(o.Label + " " + o.Detail + " " + o.Tag + " " + o.Searchable + " " + o.ID)
			if strings.Contains(hay, q) {
				if pendingHeader != nil {
					hits = append(hits, *pendingHeader)
					pendingHeader = nil
				}
				hits = append(hits, o)
			}
		}
		m.Filtered = hits
	}
	if len(m.Filtered) == 0 {
		m.Cursor = 0
		return
	}
	if m.Cursor >= len(m.Filtered) {
		m.Cursor = len(m.Filtered) - 1
	}
	if m.Cursor < 0 {
		m.Cursor = 0
	}
	if m.Filtered[m.Cursor].Header {
		m.MoveCursor(1)
	}
}

func (m *ModalState) MoveCursor(delta int) {
	n := len(m.Filtered)
	if n == 0 {
		m.Cursor = 0
		return
	}
	hasItem := false
	for _, o := range m.Filtered {
		if !o.Header {
			hasItem = true
			break
		}
	}
	if !hasItem {
		m.Cursor = 0
		return
	}
	idx := m.Cursor
	for step := 0; step < n; step++ {
		idx = (idx + delta) % n
		if idx < 0 {
			idx += n
		}
		if !m.Filtered[idx].Header {
			m.Cursor = idx
			return
		}
	}
}

func (m *ModalState) AppendWaitOutput(text string) {
	if text == "" {
		return
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, l := range lines {
		if l != "" || (len(m.WaitTail) > 0 && m.WaitTail[len(m.WaitTail)-1] != "") {
			m.WaitTail = append(m.WaitTail, l)
		}
	}
	if len(m.WaitTail) > 500 {
		m.WaitTail = m.WaitTail[len(m.WaitTail)-500:]
	}
}

func (m *ModalState) Render(width, height int, p Palette) string {
	cardRows, _ := m.renderCard(width, height, p)
	box := strings.Join(cardRows, "\n")
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

// RenderOver composites the modal centered over bgLines while dimming the surrounding background.
func (m *ModalState) RenderOver(bgLines []string, width, height int, p Palette) string {
	if width <= 0 || height <= 0 {
		return m.Render(width, height, p)
	}
	cardRows, boxW := m.renderCard(width, height, p)
	boxH := len(cardRows)
	startY := (height - boxH) / 2
	if startY < 0 {
		startY = 0
	}
	startX := (width - boxW) / 2
	if startX < 0 {
		startX = 0
	}
	endX := startX + boxW
	if endX > width {
		endX = width
	}

	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Dim)).Faint(true)
	padPlain := func(s string, w int) string {
		sw := xansi.StringWidth(s)
		if sw > w {
			return xansi.Truncate(s, w, "")
		}
		if sw < w {
			return s + strings.Repeat(" ", w-sw)
		}
		return s
	}

	out := make([]string, height)
	for y := 0; y < height; y++ {
		plain := ""
		if y < len(bgLines) && !IsGraphicsLine(bgLines[y]) {
			plain = xansi.Strip(bgLines[y])
		}
		plain = padPlain(plain, width)
		if y < startY || y >= startY+boxH {
			out[y] = dimStyle.Render(plain)
			continue
		}
		cardRow := cardRows[y-startY]
		left := padPlain(xansi.Cut(plain, 0, startX), startX)
		right := padPlain(xansi.Cut(plain, endX, width), width-endX)
		out[y] = dimStyle.Render(left) + cardRow + dimStyle.Render(right)
	}
	return strings.Join(out, "\n")
}

func (m *ModalState) renderCard(width, height int, p Palette) ([]string, int) {
	boxW := width - 6
	if boxW > 84 {
		boxW = 84
	}
	if boxW < 44 {
		boxW = 44
	}
	// Left bar (1) + 2 left pad + 2 right pad = 5 columns of horizontal chrome.
	innerW := boxW - 5
	if innerW < 24 {
		innerW = 24
	}

	bandBG := lipgloss.Color(p.Band)
	mText := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
	mDim := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Dim))
	mRule := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Rule))
	mAccent := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Accent)).Bold(true)
	mCode := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Code)).Bold(true)
	mOK := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.OK))
	mBoldDim := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Dim)).Bold(true)
	mCursor := lipgloss.NewStyle().Background(lipgloss.Color(p.Text)).Foreground(bandBG)

	var lines []string
	if m.Kind == ModalSelect {
		curItem, totalItems := m.selectionCounts()
		counter := ""
		if totalItems > 0 {
			counter = fmt.Sprintf("%d/%d", curItem, totalItems)
		}
		titlePart := mAccent.Render(xansi.Truncate(m.Title, innerW-len(counter)-2, "…"))
		if counter != "" {
			cntStr := mDim.Render(counter)
			gap := innerW - xansi.StringWidth(titlePart) - xansi.StringWidth(cntStr)
			if gap < 1 {
				gap = 1
			}
			lines = append(lines, titlePart+mText.Render(strings.Repeat(" ", gap))+cntStr)
		} else {
			lines = append(lines, titlePart)
		}
		if m.Subtitle != "" {
			lines = append(lines, mDim.Render(xansi.Truncate(m.Subtitle, innerW, "…")))
		}
	} else {
		lines = append(lines, mAccent.Render(m.Title))
		if m.Subtitle != "" {
			for _, wl := range WrapText(m.Subtitle, innerW) {
				lines = append(lines, mDim.Render(wl))
			}
		}
	}

	switch m.Kind {
	case ModalSelect:
		if m.CustomMode {
			lines = append(lines, "")
			lines = append(lines, mDim.Render("Enter custom value:"))
			lines = append(lines, mText.Render("> "+m.Input)+mCursor.Render(" "))
			lines = append(lines, "")
			lines = append(lines, mDim.Render("Enter confirm · Esc back"))
			break
		}
		if m.Filterable {
			flt := m.Filter
			placeholder := false
			if flt == "" {
				flt = "(type to filter)"
				placeholder = true
			}
			flt = xansi.Truncate(flt, maxInt(8, innerW-8), "…")
			valStyle := mText
			if placeholder {
				valStyle = mDim
			}
			lines = append(lines, mRule.Render("Filter: ")+valStyle.Render(flt))
		}
		lines = append(lines, "")
		maxRows := height - 15
		if maxRows > 12 {
			maxRows = 12
		}
		if maxRows < 5 {
			maxRows = 5
		}
		if m.Compact && maxRows > 8 {
			maxRows = 8
		}
		emittedRows := 0
		if len(m.Filtered) == 0 {
			lines = append(lines, mDim.Render("  No matching options."))
			emittedRows = 1
		} else {
			start := 0
			if m.Cursor >= maxRows {
				start = m.Cursor - maxRows + 1
			}
			end := start + maxRows
			if end > len(m.Filtered) {
				end = len(m.Filtered)
			}
			for i := start; i < end; i++ {
				opt := m.Filtered[i]
				if opt.Header {
					leftHdr := mBoldDim.Render(xansi.Truncate(opt.Label, innerW-len(opt.Tag)-2, "…"))
					if opt.Tag != "" {
						rightHdr := mOK.Render(opt.Tag)
						if strings.Contains(opt.Tag, "not") {
							rightHdr = mDim.Render(opt.Tag)
						}
						gap := innerW - xansi.StringWidth(leftHdr) - xansi.StringWidth(rightHdr)
						if gap < 1 {
							gap = 1
						}
						lines = append(lines, leftHdr+mText.Render(strings.Repeat(" ", gap))+rightHdr)
					} else {
						lines = append(lines, leftHdr)
					}
					emittedRows++
					continue
				}
				sel := i == m.Cursor
				prefix := mText.Render("  ")
				lblStyle := mText
				if sel {
					prefix = mAccent.Render("▸ ")
					lblStyle = mAccent
				}
				rightCol := opt.Right
				if rightCol == "" && opt.Detail != "" && !m.ShowDetailStrip {
					rightCol = opt.Detail
				}
				rightStyled := ""
				rightW := 0
				if rightCol != "" {
					rightCol = xansi.Truncate(rightCol, maxInt(8, innerW/2), "…")
					rightStyled = mDim.Render(rightCol)
					rightW = xansi.StringWidth(rightCol) + 2
				}
				tagStr := ""
				tagW := 0
				if opt.Tag != "" {
					tagStr = mText.Render(" ") + mOK.Render("["+opt.Tag+"]")
					tagW = len(opt.Tag) + 3
				}
				maxLabelW := innerW - 2 - rightW - tagW
				if maxLabelW < 8 {
					maxLabelW = 8
				}
				lblTxt := xansi.Truncate(opt.Label, maxLabelW, "…")
				leftRendered := prefix + lblStyle.Render(lblTxt) + tagStr
				if rightStyled != "" {
					gap := innerW - xansi.StringWidth(leftRendered) - xansi.StringWidth(rightStyled)
					if gap < 1 {
						gap = 1
					}
					lines = append(lines, leftRendered+mText.Render(strings.Repeat(" ", gap))+rightStyled)
				} else {
					lines = append(lines, leftRendered)
				}
				emittedRows++
			}
		}
		for emittedRows < maxRows {
			lines = append(lines, "")
			emittedRows++
		}
		if m.ShowDetailStrip {
			lines = append(lines, mRule.Render(strings.Repeat("─", innerW)))
			var detLine string
			if m.Cursor >= 0 && m.Cursor < len(m.Filtered) && !m.Filtered[m.Cursor].Header {
				det := m.Filtered[m.Cursor].FooterDetail
				if det == "" {
					det = m.Filtered[m.Cursor].Detail
				}
				detLine = mDim.Render(xansi.Truncate(det, innerW, "…"))
			}
			lines = append(lines, detLine)
		} else {
			lines = append(lines, "")
		}
		var hintParts []string
		if m.AllowCustom {
			hintParts = append(hintParts, "Tab custom")
		}
		for _, k := range m.orderedExtraKeys() {
			if desc := m.ExtraKeys[k]; desc != "" {
				hintParts = append(hintParts, fmt.Sprintf("%s %s", k, desc))
			}
		}
		if len(hintParts) > 0 {
			lines = append(lines, mDim.Render(xansi.Truncate(strings.Join(hintParts, " · "), innerW, "…")))
		} else {
			lines = append(lines, "")
		}

	case ModalConfirm:
		if m.Body != "" {
			lines = append(lines, "")
			for _, wl := range WrapText(m.Body, innerW) {
				lines = append(lines, mText.Render(wl))
			}
		}
		lines = append(lines, "")
		yesBtn := "[ " + m.YesLabel + " ]"
		noBtn := "[ " + m.NoLabel + " ]"
		if m.YesFocused {
			yesBtn = lipgloss.NewStyle().Background(lipgloss.Color(p.Accent)).Foreground(bandBG).Bold(true).Render(yesBtn)
			noBtn = mDim.Render(noBtn)
		} else {
			yesBtn = mDim.Render(yesBtn)
			noBtn = lipgloss.NewStyle().Background(lipgloss.Color(p.Err)).Foreground(bandBG).Bold(true).Render(noBtn)
		}
		lines = append(lines, yesBtn+mText.Render("   ")+noBtn)
		lines = append(lines, "")
		lines = append(lines, mDim.Render("←/→ or y/n · Enter confirm · Esc cancel"))

	case ModalAsk, ModalSecret:
		lines = append(lines, "")
		shown := m.Input
		if m.Masked {
			shown = strings.Repeat("•", len([]rune(m.Input)))
		}
		lines = append(lines, mText.Render("> "+shown)+mCursor.Render(" "))
		lines = append(lines, "")
		lines = append(lines, mDim.Render("Enter submit · Esc cancel"))

	case ModalWait:
		spinner := []string{"◇", "◈", "◆", "◈"}
		glyph := spinner[m.WaitFrame%len(spinner)]
		el := FormatDuration(time.Since(m.WaitStarted))
		lines = append(lines, "")
		lines = append(lines, mAccent.Render(glyph+" Running… ")+mDim.Render(el))
		maxTail := 8
		if m.WaitExpand {
			maxTail = 24
		}
		tail := m.WaitTail
		if len(tail) > maxTail {
			tail = tail[len(tail)-maxTail:]
		}
		if len(tail) > 0 {
			lines = append(lines, "")
			for _, l := range tail {
				for _, wl := range WrapText(l, innerW) {
					lines = append(lines, mDim.Render(wl))
				}
			}
		}
		lines = append(lines, "")
		lines = append(lines, mDim.Render("Ctrl-O expand output · Esc cancel"))

	case ModalHelp:
		lines = append(lines, "")
		shortcuts := [][2]string{
			{"Enter", "Send message (queue/steer while busy)"},
			{"Ctrl-J / Alt-Enter", "Insert newline in composer"},
			{"Ctrl-P", "Open command palette"},
			{"Shift+Tab", "Toggle Plan (read-only) / Build mode"},
			{"Alt+S", "Toggle busy mode (queue / steer)"},
			{"!cmd / !!cmd", "Run shell command (! shares output; !! private)"},
			{"@file", "Fuzzy-complete workspace file path"},
			{"/command", "Run slash command or skill (/width, /theme, …)"},
			{"Click command", "Expand / collapse that command block"},
			{"Ctrl-O", "Expand / fold all command & tool outputs"},
			{"Ctrl-End", "Jump back to live bottom output"},
			{"Ctrl-V / Alt-V", "Attach image from clipboard"},
			{"Drop file", "Dropping an image path attaches it"},
			{"Ctrl-G", "Edit draft in $EDITOR"},
			{"Ctrl-F", "Search transcript (Enter next, Esc close)"},
			{"Ctrl-R", "Reverse search input history"},
			{"Alt+↑ / Alt+↓", "Jump between user messages"},
			{"Ctrl-M", "Switch model & effort"},
			{"Ctrl-E", "Switch reasoning effort"},
			{"Alt+P", "Switch model"},
			{"Esc Esc", "Rewind files or conversation to checkpoint"},
			{"Ctrl-C (twice)", "Cancel turn or exit"},
			{"Ctrl-Z / Ctrl-Shift-Z", "Undo / redo edit in composer"},
			{"Drag in composer", "Select text; Ctrl-C copies, Ctrl-X cuts"},
			{"?", "Toggle this shortcut sheet"},
		}
		for _, pair := range shortcuts {
			lines = append(lines, mText.Render("  ")+mCode.Render(fmt.Sprintf("%-18s", pair[0]))+mText.Render("  "+pair[1]))
		}
		lines = append(lines, "")
		lines = append(lines, mDim.Render("Press Esc or ? to close"))
	}

	barFG := lipgloss.Color(p.Accent)
	topRow := lipgloss.NewStyle().Foreground(barFG).Render("▖") + lipgloss.NewStyle().Foreground(bandBG).Render(strings.Repeat("▄", boxW-1))
	midBar := lipgloss.NewStyle().Background(bandBG).Foreground(barFG).Render("▌")
	botRow := lipgloss.NewStyle().Foreground(barFG).Render("▘") + lipgloss.NewStyle().Foreground(bandBG).Render(strings.Repeat("▀", boxW-1))

	cardRows := make([]string, 0, len(lines)+2)
	cardRows = append(cardRows, topRow)
	for _, ln := range lines {
		lnW := xansi.StringWidth(ln)
		if lnW > innerW {
			ln = xansi.Truncate(ln, innerW, "…")
			lnW = xansi.StringWidth(ln)
		}
		fill := innerW + 2 - lnW // 2 right padding cols inside boxW-1
		if fill < 0 {
			fill = 0
		}
		cardRows = append(cardRows, midBar+mText.Render("  ")+ln+mText.Render(strings.Repeat(" ", fill)))
	}
	cardRows = append(cardRows, botRow)
	return cardRows, boxW
}

func (m *ModalState) selectionCounts() (cur, total int) {
	for i, o := range m.Filtered {
		if o.Header {
			continue
		}
		total++
		if i == m.Cursor {
			cur = total
		}
	}
	if total > 0 && cur == 0 {
		cur = 1
	}
	return cur, total
}

func (m *ModalState) orderedExtraKeys() []string {
	if len(m.ExtraKeys) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range m.ExtraOrder {
		if _, ok := m.ExtraKeys[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	var rest []string
	for k := range m.ExtraKeys {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}
