package runtime

import (
	"strings"
	"time"
)

const ProgressPrompt = `
## Progress updates
Before your first tool call, state in one sentence what you are about to do. While working, give short updates at
key moments: when you find something, change direction, or hit a blocker. Brief is good; silent is not. One sentence
per update is almost always enough. Use the person's language.
Share useful findings, decisions and next steps, not your internal deliberation. Group related operations into one
update rather than narrating each tool call. Do not invent progress or repeat an update when nothing has changed.
Before a lengthy operation, briefly say what you are doing and why. If work remains, include your update with the
next tool call in the same response: a reply without a tool call ends your turn. Finish with the result, not a promise
to keep working.
`

const ProgressReminderText = "[harness] The user hasn't heard from you in a while. As you continue, keep them updated when there's " +
	"something to tell: a finding, a change of plan, or a blocker. One short sentence is enough; don't " +
	"narrate internal deliberation or invent progress. If work remains, include the update with your next " +
	"tool call in the same response."

const (
	SilentResponses = 5
	SilentSeconds   = 60.0
	MaxReminders    = 3
)

// Reminder tracks one user turn's silence budget for opt-in progress updates.
type Reminder struct {
	Clock  func() time.Time
	Since  time.Time
	Silent int
	Sent   int
}

func NewReminder() *Reminder {
	return &Reminder{
		Clock: time.Now,
		Since: time.Now(),
	}
}

func (r *Reminder) Observe(text string) {
	if strings.TrimSpace(text) != "" {
		r.Since = r.Clock()
		r.Silent = 0
		r.Sent = 0
	} else {
		r.Silent++
	}
}

func (r *Reminder) Note() string {
	if r.Silent == 0 || r.Sent >= MaxReminders {
		return ""
	}
	if r.Silent < SilentResponses && r.Clock().Sub(r.Since).Seconds() < SilentSeconds {
		return ""
	}
	r.Sent++
	r.Silent = 0
	r.Since = r.Clock()
	return ProgressReminderText
}
