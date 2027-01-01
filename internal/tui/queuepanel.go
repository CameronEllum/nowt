package tui

import (
	"fmt"
	"strings"

	lipgloss "github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

// Queued panel: a list of pending queued prompts shown above the composer rule.
// Each row is " 1. <truncated text>  [Enter to send now]"; clicking a row opens a modal
// with the full message and options to send it immediately or remove it.

// renderQueuePanel returns the panel rows shown above the composer rule, or nil when
// empty. It is a Band card with the same chrome as the composer (a full-height bar,
// padding, a top pad row and a half-height bottom edge) so it reads as a card of its
// own. Each queued prompt is wrapped to the full card width so the whole message is
// visible (continuation rows are indented and click the same item).
func (m *Model) renderQueuePanel() []string {
	m.queuePanelItems = nil
	if len(m.QueuedPrompts) == 0 {
		return nil
	}
	p := m.Palette
	width := m.Width
	if width < 20 {
		width = 20
	}
	bandBG := lipgloss.Color(p.Band)
	bandStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
	bandBold := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Code)).Bold(true)
	bandText := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
	barCol := lipgloss.Color(p.Warn)
	lhsBar := lipgloss.NewStyle().Foreground(barCol).Render("\u2503")
	botBar := lipgloss.NewStyle().Foreground(barCol).Render("\u2579")
	botFill := lipgloss.NewStyle().Foreground(bandBG).Render

	cardW := width - 2
	if cardW < 16 {
		cardW = width
	}
	leftMargin := ""
	if width-cardW >= 2 {
		leftMargin = " "
	}
	innerTotal := cardW - 1
	contentW := innerTotal - 4
	if contentW < 10 {
		contentW = 10
	}
	padRow := func() string {
		return leftMargin + lhsBar + bandStyle.Render(strings.Repeat(" ", innerTotal))
	}
	cardRow := func(contentStyled string, contentWidth int) string {
		used := 2 + contentWidth
		fill := innerTotal - used
		if fill < 0 {
			fill = 0
		}
		return leftMargin + lhsBar + bandStyle.Render("  ") + contentStyled + bandStyle.Render(strings.Repeat(" ", fill))
	}

	out := make([]string, 0, len(m.QueuedPrompts)+5)
	rowItem := make([]int, 0, len(m.QueuedPrompts)+5)
	addRow := func(row string, item int) {
		out = append(out, row)
		rowItem = append(rowItem, item)
	}
	addRow(padRow(), -1)
	header := fmt.Sprintf("Queued (%d)", len(m.QueuedPrompts))
	addRow(cardRow(bandBold.Render(header), xansi.StringWidth(header)), -1)
	for i, qp := range m.QueuedPrompts {
		prefix := fmt.Sprintf(" %d. ", i+1)
		cont := strings.Repeat(" ", len(prefix))
		avail := contentW - len(prefix)
		if avail < 10 {
			avail = 10
		}
		text := strings.TrimRight(strings.ReplaceAll(qp.Text, "\r\n", "\n"), "\n")
		for li, ln := range WrapText(text, avail) {
			var row string
			if li == 0 {
				row = prefix + ln
			} else {
				row = cont + ln
			}
			addRow(cardRow(bandText.Render(row), xansi.StringWidth(row)), i)
		}
	}
	addRow(leftMargin+botBar+botFill(strings.Repeat("\u2580", innerTotal)), -1)
	m.queuePanelItems = rowItem
	return out
}

// queuePanelHeight is the number of rows the panel occupies (0 when empty).
func (m *Model) queuePanelHeight() int {
	if len(m.QueuedPrompts) == 0 {
		return 0
	}
	return len(m.QueuedPrompts) + 1
}

// openQueueItemModal opens the full message of queued prompt idx with actions.
func (m *Model) openQueueItemModal(idx int) []string {
	if idx < 0 || idx >= len(m.QueuedPrompts) {
		return nil
	}
	qp := m.QueuedPrompts[idx]
	opts := []SelectOption{
		{ID: "send", Label: "Send now", Detail: "Submit this queued prompt immediately", Tag: "enter"},
		{ID: "remove", Label: "Remove", Detail: "Drop this queued prompt", Tag: "d"},
		{ID: "close", Label: "Close", Detail: "Back to the composer", Tag: "esc"},
	}
	mod := NewSelectModal("queue_item", "Queued prompt", qp.Text, opts, false, func(act ModalAction) {
		if act.Confirmed && act.Option != nil {
			switch act.Option.ID {
			case "send":
				m.sendQueuedNow(idx)
			case "remove":
				m.removeQueued(idx)
			}
		}
	})
	m.Modal = mod
	return nil
}

// sendQueuedNow removes queued prompt idx and dispatches it right away: a steer while
// the model is busy, otherwise a normal turn.
func (m *Model) sendQueuedNow(idx int) {
	if idx < 0 || idx >= len(m.QueuedPrompts) {
		return
	}
	qp := m.QueuedPrompts[idx]
	m.QueuedPrompts = append(m.QueuedPrompts[:idx], m.QueuedPrompts[idx+1:]...)
	if m.Busy {
		m.steerMessage(qp.Text, qp.Images)
		return
	}
	m.startTurn(qp.Text, qp.Images)
}

// removeQueued drops queued prompt idx.
func (m *Model) removeQueued(idx int) {
	if idx < 0 || idx >= len(m.QueuedPrompts) {
		return
	}
	m.QueuedPrompts = append(m.QueuedPrompts[:idx], m.QueuedPrompts[idx+1:]...)
}

// queuePanelHit returns the queued-prompt index for a screen row (relative to the
// panel's top), using the row->item map built by renderQueuePanel.
func (m *Model) queuePanelHit(panelRow int) (int, bool) {
	if panelRow < 0 || panelRow >= len(m.queuePanelItems) {
		return 0, false
	}
	idx := m.queuePanelItems[panelRow]
	if idx < 0 || idx >= len(m.QueuedPrompts) {
		return 0, false
	}
	return idx, true
}

// queuePlainRows returns the stripped text for each queued-panel row for selection.
func queuePlainRows(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = xansi.Strip(r)
	}
	return out
}
