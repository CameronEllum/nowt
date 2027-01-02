package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQuestionsValidateAndAsyncFlow(t *testing.T) {
	q := NewQuestions()
	var sent []string
	q.Send = func(text string) { sent = append(sent, text) }

	// validate rejects bad shapes
	for _, bad := range []map[string]any{
		{},
		{"questions": []any{}},
		{"wait": "yes", "questions": []any{map[string]any{"title": "Q?"}}},
		{"questions": []any{map[string]any{"title": ""}}},
		{"questions": []any{map[string]any{"title": "Q?", "options": []any{"a", "b", "c", "d", "e", "f", "g"}}}},
		{"request_id": "x", "questions": []any{map[string]any{"title": "Q?"}}, "wait": true},
		{"request_id": "x"},
	} {
		if _, err := q.Call(context.Background(), bad, false); err == nil {
			t.Fatalf("expected validation error for %v", bad)
		}
	}

	// auth: wait=false returns a pending id, answer arrives as a user message
	out, err := q.Call(context.Background(), map[string]any{
		"questions": []any{map[string]any{"title": "Which env?", "options": []any{"dev", "prod"}}},
	}, false)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var res map[string]any
	_ = json.Unmarshal([]byte(out), &res)
	if res["status"] != "pending" {
		t.Fatalf("expected pending status, got %s", out)
	}
	id, _ := res["request_id"].(string)
	if id == "" {
		t.Fatalf("missing request_id: %s", out)
	}
	// a second call while pending is refused unless append with new titles
	if out2, _ := q.Call(context.Background(), map[string]any{
		"questions": []any{map[string]any{"title": "Another?"}},
	}, false); !strings.Contains(out2, "already_pending") {
		t.Fatalf("expected already_pending, got %s", out2)
	}
	if out3, err := q.Call(context.Background(), map[string]any{
		"append":    true,
		"questions": []any{map[string]any{"title": "Another?"}},
	}, false); err != nil || strings.Contains(out3, "already_pending") {
		t.Fatalf("expected append with new title allowed, got %v %s", err, out3)
	}

	if err := q.Answer(id, []string{"prod"}); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "Reply to "+id+":") || !strings.Contains(sent[0], "prod") {
		t.Fatalf("unexpected user message: %v", sent)
	}
}

func TestQuestionsWaitBlocksUntilAnswered(t *testing.T) {
	q := NewQuestions()
	done := make(chan string, 1)
	go func() {
		out, _ := q.Call(context.Background(), map[string]any{
			"wait":      true,
			"questions": []any{map[string]any{"title": "Name?", "options": []any{"A", "B"}}},
		}, false)
		done <- out
	}()
	deadline := time.Now().Add(2 * time.Second)
	var id string
	for time.Now().Before(deadline) {
		snap := q.Snapshot()
		if len(snap) == 1 {
			id = snap[0].ID
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if id == "" {
		t.Fatalf("question never became pending")
	}
	if err := q.Answer(id, []string{"A"}); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	select {
	case out := <-done:
		if !strings.Contains(out, `"answered"`) || !strings.Contains(out, "Name?") || !strings.Contains(out, `"A"`) {
			t.Fatalf("unexpected wait result: %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("wait=true call never resolved")
	}
}

func TestRequestUserInputToolWiring(t *testing.T) {
	ag := NewAgent(t.TempDir())
	ag.LogToStderr = false
	// No host store: the tool is not offered and the prompt says the single tool.
	if _, err := ag.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(ag.Tools) != 1 {
		t.Fatalf("expected 1 tool without a host store, got %d", len(ag.Tools))
	}
	if !strings.Contains(ag.Prompt, ag.Shell.PromptLine()) {
		t.Fatalf("expected single-tool prompt line %q, got %.200s", ag.Shell.PromptLine(), ag.Prompt)
	}
	// Installing the host store adds the tool and updates the prompt line.
	ag.UserInput = NewQuestions()
	ag.LoadPrompt()
	if len(ag.Tools) != 2 || ag.Tools[1]["name"] != "request_user_input" {
		t.Fatalf("expected request_user_input tool, got %v", ag.Tools)
	}
	wantTools := strings.Replace(strings.Replace(ag.Shell.PromptLine(), "Tool: ", "Tools: ", 1), ".", ", request_user_input.", 1)
	if !strings.Contains(ag.Prompt, wantTools) {
		t.Fatalf("expected multi-tool prompt line %q, got %.200s", wantTools, ag.Prompt)
	}
	// The config can turn it off.
	ag.Cfg["request_user_input"] = false
	ag.LoadPrompt()
	if len(ag.Tools) != 1 {
		t.Fatalf("expected tool off when request_user_input=false, got %d tools", len(ag.Tools))
	}
}
