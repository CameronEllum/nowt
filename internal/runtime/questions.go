package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// QuestionSpec is FreeHand's request_user_input function spec (questions.py), verbatim.
var QuestionSpec = map[string]any{
	"type":   "function",
	"name":   "request_user_input",
	"strict": false,
	"description": "Ask the user only when missing information, preferences, or genuine ambiguity cannot be resolved " +
		"by exploration and would materially affect the outcome. Prefer reasonable assumptions over routine " +
		"confirmation. Send one to three short, self-contained questions together; each accepts one option " +
		"or free text. Set wait=true to wait for the reply now, or leave wait=false (default) to get a " +
		"request_id and keep working on independent steps while replies arrive as user messages. If you " +
		"later need an answer from a pending request, pass only request_id and wait=true instead of asking " +
		"again. Unanswered requests without a draft expire when you finish the turn. While questions are " +
		"pending, use append=true only for new, independent questions.",
	"parameters": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"wait":       map[string]any{"type": "boolean", "description": "Wait for the answers instead of continuing. Default false."},
			"request_id": map[string]any{"type": "string", "description": "Pending request ID from an earlier wait=false call. Pass with wait=true and omit questions and append."},
			"append":     map[string]any{"type": "boolean", "description": "Ask a separate group without replacing pending questions."},
			"questions": map[string]any{
				"type": "array", "minItems": 1, "maxItems": 3,
				"description": "Present independent questions together in display order. Do not combine separate facts or decisions to ask fewer questions.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title": map[string]any{"type": "string", "description": "One clear, concise question about a single fact or decision. Include the context needed to answer it."},
						"options": map[string]any{
							"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 6,
							"description": "Suggested single-select answers. Each must directly answer the question. Keep choices concise, meaningful, and mutually exclusive. Do not combine independent decisions or add assumptions. Offer common answers when useful; omit options when free text alone is more appropriate. Do not include Other or a free-text placeholder. The UI provides free-text input automatically.",
						},
					},
					"required":             []string{"title"},
					"additionalProperties": false,
				},
			},
		},
		"additionalProperties": false,
	},
}

// Question is one asked question (title plus optional suggested options).
type Question struct {
	Title   string   `json:"title"`
	Options []string `json:"options,omitempty"`
}

// QuestionRequest is a pending group of 1-3 questions.
type QuestionRequest struct {
	ID        string     `json:"id"`
	Wait      bool       `json:"wait"`
	Questions []Question `json:"questions"`
	reply     chan string
}

// Questions is the host-facing store behind request_user_input. It mirrors FreeHand's Questions class:
// pending groups keyed by id, wait=true blocks the tool call until answered, wait=false returns a
// request id and answers arrive later as user messages ("Reply to <id>:").
type Questions struct {
	mu      sync.Mutex
	pending map[string]*QuestionRequest
	// OnChanged is called when pending questions change (a new group, or one answered/expired).
	OnChanged func()
	// Send delivers an asynchronous answer as a user message.
	Send func(text string)
}

func NewQuestions() *Questions {
	return &Questions{pending: map[string]*QuestionRequest{}}
}

// validateQuestionsArgs mirrors questions.validate.
func validateQuestionsArgs(args map[string]any) error {
	if _, hasID := args["request_id"]; hasID {
		key, _ := args["request_id"].(string)
		wait, _ := args["wait"].(bool)
		if len(args) != 2 || !wait || strings.TrimSpace(key) == "" || !isPrintable(key) {
			return fmt.Errorf("to wait for an existing request, provide only request_id and wait=true")
		}
		return nil
	}
	for k := range args {
		if k != "questions" && k != "wait" && k != "append" {
			return fmt.Errorf("expected questions and an optional boolean wait")
		}
	}
	if v, ok := args["wait"]; ok {
		if _, isBool := v.(bool); !isBool {
			return fmt.Errorf("expected questions and an optional boolean wait")
		}
	}
	if v, ok := args["append"]; ok {
		if _, isBool := v.(bool); !isBool {
			return fmt.Errorf("append must be a boolean")
		}
	}
	list, ok := args["questions"].([]any)
	if !ok || len(list) < 1 || len(list) > 3 {
		return fmt.Errorf("provide one to three questions")
	}
	for _, raw := range list {
		q, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("each question needs a title and optional options")
		}
		for k := range q {
			if k != "title" && k != "options" {
				return fmt.Errorf("each question needs a title and optional options")
			}
		}
		title, _ := q["title"].(string)
		if strings.TrimSpace(title) == "" || len([]rune(title)) > 500 || !isPrintable(title) {
			return fmt.Errorf("use non-empty, single-line questions and options up to 500 characters each")
		}
		if opts, ok := q["options"]; ok && opts != nil {
			optList, ok := opts.([]any)
			if !ok || len(optList) > 6 {
				return fmt.Errorf("provide at most six options per question")
			}
			for _, o := range optList {
				s, _ := o.(string)
				if strings.TrimSpace(s) == "" || len([]rune(s)) > 500 || !isPrintable(s) {
					return fmt.Errorf("use non-empty, single-line questions and options up to 500 characters each")
				}
			}
		}
	}
	return nil
}

// isPrintable mirrors Python str.isprintable: no control characters allowed.
func isPrintable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func parseQuestionList(raw any) []Question {
	list, _ := raw.([]any)
	out := make([]Question, 0, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		title, _ := m["title"].(string)
		q := Question{Title: title}
		if opts, ok := m["options"].([]any); ok {
			for _, o := range opts {
				if s, ok := o.(string); ok {
					q.Options = append(q.Options, s)
				}
			}
		}
		out = append(out, q)
	}
	return out
}

// Snapshot returns the pending question groups, waited ones first (like FreeHand's sorted snapshot).
func (q *Questions) Snapshot() []QuestionRequest {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]QuestionRequest, 0, len(q.pending))
	for _, r := range q.pending {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Wait != out[j].Wait {
			return out[i].Wait
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Pending reports whether any question group is unanswered.
func (q *Questions) Pending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending) > 0
}

// Call handles one request_user_input tool call. When wait=true it blocks until Answer or
// cancellation; wait=false returns a request id and the answer arrives later as a user message.
func (q *Questions) Call(ctx context.Context, args map[string]any, rawResult bool) (string, error) {
	if err := validateQuestionsArgs(args); err != nil {
		return "", err
	}
	wait, _ := args["wait"].(bool)
	appendMode, _ := args["append"].(bool)

	q.mu.Lock()
	if id, hasID := args["request_id"].(string); hasID {
		req, ok := q.pending[id]
		if !ok {
			q.mu.Unlock()
			return mustJSON(map[string]any{
				"status": "not_pending", "request_id": id,
				"message": "Check for a reply with this ID. Do not infer an answer.",
			}), nil
		}
		req.Wait = true
		q.mu.Unlock()
		return q.waitFor(ctx, req), nil
	}
	if why := q.alreadyPendingLocked(args, appendMode); why != "" {
		q.mu.Unlock()
		return why, nil
	}
	id := newQuestionID()
	req := &QuestionRequest{ID: id, Wait: wait, Questions: parseQuestionList(args["questions"])}
	if wait {
		req.reply = make(chan string, 1)
	}
	q.pending[id] = req
	changed := q.OnChanged
	q.mu.Unlock()
	if changed != nil {
		changed()
	}
	if !wait {
		return mustJSON(map[string]any{"status": "pending", "request_id": id}), nil
	}
	return q.waitFor(ctx, req), nil
}

// alreadyPendingLocked refuses to replace pending questions unless append=true with new titles.
func (q *Questions) alreadyPendingLocked(args map[string]any, appendMode bool) string {
	if len(q.pending) == 0 {
		return ""
	}
	if appendMode {
		titles := map[string]bool{}
		for _, r := range q.pending {
			for _, qq := range r.Questions {
				titles[qq.Title] = true
			}
		}
		allNew := true
		for _, qq := range parseQuestionList(args["questions"]) {
			if titles[qq.Title] {
				allNew = false
				break
			}
		}
		if allNew {
			return ""
		}
	}
	type pendingInfo struct {
		RequestID string   `json:"request_id"`
		Questions []string `json:"questions"`
	}
	var pending []pendingInfo
	for _, r := range q.pending {
		titles := make([]string, 0, len(r.Questions))
		for _, qq := range r.Questions {
			titles = append(titles, qq.Title)
		}
		pending = append(pending, pendingInfo{RequestID: r.ID, Questions: titles})
	}
	return mustJSON(map[string]any{
		"status":  "already_pending",
		"pending": pending,
		"message": "Nothing added. Wait with request_id and wait=true, or use append=true with only new questions and distinct titles.",
	})
}

func (q *Questions) waitFor(ctx context.Context, req *QuestionRequest) string {
	if req.reply == nil {
		req.reply = make(chan string, 1)
	}
	select {
	case out := <-req.reply:
		return out
	case <-ctx.Done():
		q.mu.Lock()
		delete(q.pending, req.ID)
		q.mu.Unlock()
		return mustJSON(map[string]any{"status": "not_pending", "request_id": req.ID, "message": "The question was cancelled."})
	}
}

// Answer resolves a pending question group. answers==nil means the user skipped it.
func (q *Questions) Answer(id string, answers []string) error {
	q.mu.Lock()
	req, ok := q.pending[id]
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("This question is no longer pending.")
	}
	if answers != nil && len(answers) != len(req.Questions) {
		q.mu.Unlock()
		return fmt.Errorf("Answer each question before submitting.")
	}
	result := map[string]any{"status": "answered", "request_id": id}
	if answers == nil {
		result["status"] = "skipped"
	} else {
		var pairs []map[string]any
		for i, a := range answers {
			pairs = append(pairs, map[string]any{"question": req.Questions[i].Title, "answer": strings.TrimSpace(a)})
		}
		result["answers"] = pairs
	}
	delete(q.pending, id)
	waiting := req.Wait
	send := q.Send
	changed := q.OnChanged
	q.mu.Unlock()
	if waiting && req.reply != nil {
		req.reply <- mustJSON(result)
	} else if send != nil {
		lines := []string{"Reply to " + id + ":"}
		if answers == nil {
			lines = append(lines, "Skipped.")
		} else {
			for i, a := range answers {
				lines = append(lines, req.Questions[i].Title, strings.TrimSpace(a))
			}
		}
		send(strings.Join(lines, "\n"))
	}
	if changed != nil {
		changed()
	}
	return nil
}

// FinishTurn drops pending question groups at the end of a turn (FreeHand's finish_turn).
func (q *Questions) FinishTurn() {
	q.mu.Lock()
	had := len(q.pending) > 0
	q.pending = map[string]*QuestionRequest{}
	q.mu.Unlock()
	if had && q.OnChanged != nil {
		q.OnChanged()
	}
}

// Clear drops everything pending (session switch / reset).
func (q *Questions) Clear() { q.FinishTurn() }

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"status":"error"}`
	}
	return string(b)
}

var questionIDSeq int

func newQuestionID() string {
	questionIDSeq++
	return fmt.Sprintf("q%06d", questionIDSeq)
}
