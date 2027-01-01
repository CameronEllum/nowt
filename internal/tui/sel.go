package tui

import (
	"strings"
)

// Composer-local text selection. The range is in rune offsets over m.Runes
// (SelAnchor/SelFocus, normalized to [start,end) by selectionRange). It is separate
// from the screen-wide selection (Model.HasSelection) which covers the transcript,
// meta row and footer.
//
// Row/column mapping uses composerRowLayout, which records where wrapped body rows
// land in the rendered composer block so a drag can be converted to rune offsets.

// selectionRange returns the normalized [start, end) rune range of the selection.
func (m *InputModel) selectionRange() (int, int, bool) {
	if m.SelAnchor < 0 || m.SelFocus < 0 {
		return 0, 0, false
	}
	a, b := m.SelAnchor, m.SelFocus
	if a > b {
		a, b = b, a
	}
	if a < 0 {
		a = 0
	}
	if b > len(m.Runes) {
		b = len(m.Runes)
	}
	if a == b {
		return 0, 0, false
	}
	return a, b, true
}

// HasTextSelection reports whether part of the composer text is selected.
func (m *InputModel) HasTextSelection() bool {
	_, _, ok := m.selectionRange()
	return ok
}

// SelectionText returns the selected composer text (empty when nothing is selected).
func (m *InputModel) SelectionText() string {
	a, b, ok := m.selectionRange()
	if !ok {
		return ""
	}
	return string(m.Runes[a:b])
}

// ClearSelection drops the composer selection.
func (m *InputModel) ClearSelection() {
	m.SelAnchor = -1
	m.SelFocus = -1
}

// SetSelection selects the rune range [a, b) (used by tests and double-click).
func (m *InputModel) SetSelection(a, b int) {
	if a > b {
		a, b = b, a
	}
	if a < 0 {
		a = 0
	}
	if b > len(m.Runes) {
		b = len(m.Runes)
	}
	m.SelAnchor = a
	m.SelFocus = b
}

// CutSelection removes and returns the selected composer text (pushing one undo step).
// It returns "" when nothing is selected.
func (m *InputModel) CutSelection() string {
	a, b, ok := m.selectionRange()
	if !ok {
		return ""
	}
	out := string(m.Runes[a:b])
	m.pushUndo(false)
	m.deleteRange(a, b)
	m.ClearSelection()
	return out
}

// deleteRange removes runes [a, b), clears tokens fully inside the range, and puts the
// cursor at a. Caller must have pushed undo.
func (m *InputModel) deleteRange(a, b int) {
	if a < 0 {
		a = 0
	}
	if b > len(m.Runes) {
		b = len(m.Runes)
	}
	if b <= a {
		return
	}
	removed := string(m.Runes[a:b])
	for tok := range m.Tokens {
		if strings.Contains(removed, tok) {
			delete(m.Tokens, tok)
		}
	}
	next := make([]rune, 0, len(m.Runes)-(b-a))
	next = append(next, m.Runes[:a]...)
	next = append(next, m.Runes[b:]...)
	m.Runes = next
	m.Pos = a
}

// composerRuneAt maps a screen coordinate to a rune offset inside the composer text.
// ok is false when the coordinate is not on a composer body row.
func (m *Model) composerRuneAt(screenY, x int) (int, bool) {
	bannerLines, _, activityLines, _, vpH := m.layoutChrome()
	panelH := len(m.queuePanelRows)
	base := len(bannerLines) + vpH + len(activityLines) + panelH + m.Input.LastBodyRowOffset
	i := screenY - base
	if m.Input.LastBodyRowOffset < 0 || i < 0 || i >= len(m.Input.LastBodyRows) {
		return 0, false
	}
	row := m.Input.LastBodyRows[i]
	off := row.start + (x - row.textCol)
	if off < row.start {
		off = row.start
	}
	if off > row.end {
		off = row.end
	}
	if off > len(m.Input.Runes) {
		off = len(m.Input.Runes)
	}
	return off, true
}
