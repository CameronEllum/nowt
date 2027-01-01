package tui

import (
	"fmt"
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
)

// Queued panel: a list of pending queued prompts shown above the composer rule.
// Each row is " 1. <truncated text>  [Enter to send now]"; clicking a row opens a modal
// with the full message and options to send it immediately or remove it.

// renderQueuePanel returns the panel rows shown above the composer rule, or nil when empty.
func (m *Model) renderQueuePanel() []string {
	if len(m.QueuedPrompts) == 0 {
		return nil
	}
	p := m.Palette
	out := make([]string, 0, len(m.QueuedPrompts)+1)
	header := " Queued (" + fmt.Sprintf("%d", len(m.QueuedPrompts)) + ")"
	out = append(out, StyleFGBold(p.Code).Render(header))
	for i, qp := range m.QueuedPrompts {
		label := truncateLabel(strings.ReplaceAll(qp.Text, "\n", " "), 60)
		row := fmt.Sprintf(" %d. %s", i+1, label)
		out = append(out, StyleFG(p.Text).Render(row))
	}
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
// panel's top) or 0.
func (m *Model) queuePanelHit(panelRow int) (int, bool) {
	if panelRow <= 0 || panelRow > len(m.QueuedPrompts) {
		return 0, false
	}
	return panelRow - 1, true
}

// queuePlainRows returns the stripped text for each queued-panel row for selection.
func queuePlainRows(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = xansi.Strip(r)
	}
	return out
}