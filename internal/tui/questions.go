package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	fhruntime "nowt/internal/runtime"
)

// The TUI host for request_user_input. A model question is shown as the existing
// modal chain: for each question a select modal (options) or an ask modal (free text),
// paged one question at a time; answers then go back to the agent (wait=true gets them
// as the tool result, wait=false gets them as a "Reply to <id>:" user message).

// openQuestionsModal starts (or continues) the question flow for the oldest pending group.
func (m *Model) openQuestionsModal() tea.Cmd {
	if m.Agent == nil || m.Agent.UserInput == nil {
		return nil
	}
	pending := m.Agent.UserInput.Snapshot()
	if len(pending) == 0 {
		m.questionReqID = ""
		return nil
	}
	req := pending[0]
	if m.questionReqID != req.ID {
		m.questionReqID = req.ID
		m.questionIndex = 0
		m.questionAnswers = nil
	}
	m.showQuestionAt(req, m.questionIndex)
	return nil
}

// showQuestionAt renders question i of req as a select or ask modal.
func (m *Model) showQuestionAt(req fhruntime.QuestionRequest, i int) {
	if i >= len(req.Questions) {
		m.submitQuestionAnswers(req)
		return
	}
	q := req.Questions[i]
	title := q.Title
	subtitle := fmt.Sprintf("Question %d of %d", i+1, len(req.Questions))
	if len(q.Options) > 0 {
		opts := make([]SelectOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, SelectOption{ID: o, Label: o})
		}
		m.Modal = NewSelectModal("question", title, subtitle, opts, false, func(act ModalAction) {
			if !act.Confirmed {
				// Esc cancels the whole group (the model sees a skipped result).
				m.questionReqID = ""
				m.questionAnswers = nil
				_ = m.Agent.UserInput.Answer(req.ID, nil)
				return
			}
			ans := ""
			if act.Option != nil {
				ans = act.Option.ID
			} else {
				ans = strings.TrimSpace(act.Text)
			}
			m.questionAnswers = append(m.questionAnswers, ans)
			m.questionIndex++
			m.showQuestionAt(req, m.questionIndex)
		})
		m.Modal.AllowCustom = true
		m.Modal.ExtraKeys = map[string]string{"esc": "cancel"}
		return
	}
	m.Modal = NewAskModal("question", title, subtitle, "", false, func(act ModalAction) {
		if !act.Confirmed {
			m.questionReqID = ""
			m.questionAnswers = nil
			_ = m.Agent.UserInput.Answer(req.ID, nil)
			return
		}
		m.questionAnswers = append(m.questionAnswers, strings.TrimSpace(act.Text))
		m.questionIndex++
		m.showQuestionAt(req, m.questionIndex)
	})
}

// submitQuestionAnswers hands the collected answers to the runtime store. Any answer
// arriving later (wait=false) reaches the model as a user message via the Send hook.
func (m *Model) submitQuestionAnswers(req fhruntime.QuestionRequest) {
	answers := append([]string(nil), m.questionAnswers...)
	m.questionReqID = ""
	m.questionAnswers = nil
	m.questionIndex = 0
	if m.Agent != nil && m.Agent.UserInput != nil {
		_ = m.Agent.UserInput.Answer(req.ID, answers)
	}
}

// attachUserInput installs the TUI's question host on the agent: the tool is offered on
// the wire, new pending groups open the modal, and async answers become user messages.
func (m *Model) attachUserInput() {
	if m.Agent == nil {
		return
	}
	q := fhruntime.NewQuestions()
	q.OnChanged = func() {
		if m.program != nil {
			m.program.Send(questionsChangedMsg{})
		}
	}
	q.Send = func(text string) {
		// FreeHand: a late answer is a literal user message, never a command.
		if m.program != nil {
			m.program.Send(submitInitialMsg{Text: text})
		} else {
			// No event loop attached (tests): keep the answer for the next model call.
			m.Agent.QueueMessage(text, nil)
		}
	}
	m.Agent.UserInput = q
}

// questionsChangedMsg wakes the modal when pending questions change.
type questionsChangedMsg struct{}

// maybeOpenQuestions opens the question modal when pending questions exist and no modal is up.
func (m *Model) maybeOpenQuestions() {
	if m.Agent == nil || m.Agent.UserInput == nil {
		return
	}
	if m.Modal != nil {
		return
	}
	if !m.Agent.UserInput.Pending() {
		m.questionReqID = ""
		m.questionAnswers = nil
		m.questionIndex = 0
		return
	}
	_ = m.openQuestionsModal()
}
