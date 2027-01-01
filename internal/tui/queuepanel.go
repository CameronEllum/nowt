package tui

import (
	"fmt"
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
)

// Queued panel: a list of pending queued prompts shown above the composer rule.
// Each row is " 1. <truncated text>  [Enter to send now]"; clicking a row opens a modal
// with the full message and options to send it immediately or remove it.

// renderQueuePanel returns the panel rows shown above the composer rule, or nil when
// empty. Each queued prompt is wrapped to the full available width so the whole message
// is visible in the panel (continuation rows are indented and click the same item).
func (m *Model) renderQueuePanel() []string {
	if len(m.QueuedPrompts) == 0 {
		return nil
	}
	p := m.Palette
	width := m.Width
	if width < 20 {
		width = 20
	}
	out := make([]string, 0, len(m.QueuedPrompts)+1)
	rowItem := make([]int, 0, len(m.QueuedPrompts)+1)
	header := fmt.Sprintf(" Queued (%d)", len(m.QueuedPrompts))
	out = append(out, StyleFGBold(p.Code).Render(header))
	rowItem = append(rowItem, -1)
	for i, qp := range m.QueuedPrompts {
		prefix := fmt.Sprintf(" %d. ", i+1)
		cont := strings.Repeat(" ", len(prefix))
		avail := width - len(prefix) - 1
		if avail < 10 {
			avail = 10
		}
		text := strings.TrimRight(strings.ReplaceAll(qp.Text, "\r\n", "\n"), "\n")
		for li, ln := range WrapText(text, avail) {
			if li == 0 {
				out = append(out, StyleFG(p.Text).Render(prefix+ln))
			} else {
				out = append(out, StyleFG(p.Text).Render(cont+ln))
			}
			rowItem = append(rowItem, i)
		}
	}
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
