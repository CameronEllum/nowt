package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	fhruntime "nowt/internal/runtime"
)

func TestQuestionModalChainAsksAndAnswers(t *testing.T) {
	ag := fhruntime.NewAgent(t.TempDir())
	ag.LogToStderr = false
	m := NewModel(t.TempDir(), t.TempDir(), ag)
	t.Cleanup(m.WaitSnapshots)
	defer m.releaseTUILock()
	m.Width, m.Height = 120, 30

	// Install the host store the way NewModel does.
	m.attachUserInput()
	q := m.Agent.UserInput

	// A wait=false question: pending id, then answer arrives as a user message via Send.
	out, err := q.Call(context.Background(), map[string]any{
		"questions": []any{map[string]any{"title": "Which env?", "options": []any{"dev", "prod"}}},
	}, false)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(out, "pending") {
		t.Fatalf("expected pending result, got %s", out)
	}
	// The pending group opens a select modal.
	m.maybeOpenQuestions()
	if m.Modal == nil || m.Modal.Kind != ModalSelect || m.Modal.Title != "Which env?" {
		t.Fatalf("expected question select modal, got %+v", m.Modal)
	}
	if len(m.Modal.Options) != 2 {
		t.Fatalf("expected 2 options, got %+v", m.Modal.Options)
	}
	// Choose the second option (prod) with the down key + enter.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.Modal != nil {
		t.Fatalf("expected modal closed after answer, got %+v", m.Modal)
	}
	if q.Pending() {
		t.Fatalf("expected question answered and no longer pending")
	}

	// Free-text question (no options) uses the ask modal.
	m.Modal = nil
	done := make(chan string, 1)
	go func() {
		out, _ := q.Call(context.Background(), map[string]any{"wait": true, "questions": []any{map[string]any{"title": "Your name?"}}}, false)
		done <- out
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !q.Pending() {
		time.Sleep(5 * time.Millisecond)
	}
	m.maybeOpenQuestions()
	if m.Modal == nil || m.Modal.Kind != ModalAsk {
		t.Fatalf("expected ask modal, got %+v", m.Modal)
	}
	if m.Modal.Title != "Your name?" {
		t.Fatalf("unexpected modal title %q", m.Modal.Title)
	}
	// Type a free-text answer and submit it.
	m.Update(tea.KeyPressMsg{Text: "Cameron"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case out := <-done:
		if !strings.Contains(out, "Cameron") {
			t.Fatalf("unexpected wait result: %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("wait=true call never resolved")
	}
}
