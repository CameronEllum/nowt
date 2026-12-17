package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nowt/internal/attachments"
	"nowt/internal/export"
	"nowt/internal/gitflow"
	"nowt/internal/hooks"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/snapshots"
	"nowt/internal/suggestions"
)

const (
	OutputMax  = 20_000
	TailEvery  = 200 * time.Millisecond
	WatchEvery = 500 * time.Millisecond
)

type ControlError struct {
	Message string
	Detail  string
}

func (e *ControlError) Error() string { return e.Message }

type NamedImage struct {
	Name string
	Data []byte
}

type queuedEntry struct {
	ID     string           `json:"id"`
	Text   string           `json:"text"`
	Mode   string           `json:"mode"`
	Images []map[string]any `json:"images"`
}

type deferredTurn struct {
	Text   string
	Images []NamedImage
}

// Controller drives a session programmatically for the Web Workbench and API server.
type Controller struct {
	Dir         string
	CWD         string
	Agent       *fhruntime.Agent
	Snaps       *snapshots.Snapshots
	Suggestions *suggestions.Suggestions
	Fresh       bool
	MCPNames    []string
	MCPRefresh  string

	mu               sync.RWMutex
	listeners        map[int]chan map[string]any
	nextListenerID   int
	busy             bool
	stopping         bool
	closed           bool
	elsewhere        bool
	elsewhereSince   *float64
	journalSize      int64
	queued           []string
	waiting          []queuedEntry
	deferred         []deferredTurn
	pending          map[string]any
	retry            map[string]any
	doing            map[string]any
	transportNotice  map[string]any
	interruptedEvent map[string]any
	seq              int
	buffer           []map[string]any
	titling          bool
	askedAt          float64
	said             string
	saidAt           int
	turnTools        int
	suggestionTurn   string
	lastSnap         <-chan struct{}
	tailStop         chan struct{}
	shellPG          *platform.ProcessGroup
	shellCancel      context.CancelFunc
	workerDone       chan struct{}
}

func NewController(sessDir, cwd string) (*Controller, error) {
	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	ag.Steerable = true
	hooks.Attach(ag, sessDir, cwd)
	resumed, err := ag.Start()
	if err != nil {
		return nil, err
	}
	workdir := fhruntime.CfgString(ag.Cfg, "workdir", cwd)
	c := &Controller{
		Dir:       sessDir,
		CWD:       cwd,
		Agent:     ag,
		Snaps:     snapshots.NewSnapshots(sessDir, workdir),
		Fresh:     !resumed || len(ag.Items) == 0,
		listeners: map[int]chan map[string]any{},
		pending:   map[string]any{},
	}
	c.Suggestions = suggestions.New(filepath.Join(sessDir, ".state", "suggestion.json"), c.publishSuggestion)
	c.elsewhere = platform.IsLocked(ag.SessionLockPath())
	c.journalSize = c.currentJournalSize()
	if raw, err := os.ReadFile(filepath.Join(sessDir, ".state", "workbench.json")); err == nil {
		var marker map[string]any
		if json.Unmarshal(raw, &marker) == nil {
			out, _ := marker["outcome"].(string)
			if out == "replied" || out == "done" {
				c.suggestionTurn, _ = marker["turn_id"].(string)
			}
		}
	}
	ag.Observer = c.observe
	go c.watch()
	return c, nil
}

func (c *Controller) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.Suggestions.Cancel()
	c.Interrupt()
	c.mu.RLock()
	done := c.workerDone
	c.mu.RUnlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
	}
}

func (c *Controller) Busy() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.busy
}

func (c *Controller) Elsewhere() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.elsewhere && !c.busy
}

func (c *Controller) AskedAt() float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.askedAt
}

func (c *Controller) ElsewhereSince() *float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.elsewhereSince
}

func (c *Controller) Doing() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.doing
}

func (c *Controller) HasListeners() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.listeners) > 0
}

func (c *Controller) Subscribe(afterSeq *int) (id int, ch chan map[string]any, helloSeq int, missed []map[string]any) {
	ch = make(chan map[string]any, 128)
	c.mu.Lock()
	c.nextListenerID++
	id = c.nextListenerID
	c.listeners[id] = ch
	helloSeq = c.seq
	if afterSeq != nil {
		missed = c.replayAfterLocked(*afterSeq)
	}
	c.mu.Unlock()
	return id, ch, helloSeq, missed
}

func (c *Controller) Unsubscribe(id int) {
	c.mu.Lock()
	if ch, ok := c.listeners[id]; ok {
		delete(c.listeners, id)
		close(ch)
	}
	c.mu.Unlock()
}

func (c *Controller) replayAfterLocked(lastSeq int) []map[string]any {
	if lastSeq < 0 || lastSeq > c.seq {
		return nil
	}
	if lastSeq == c.seq {
		return []map[string]any{}
	}
	if len(c.buffer) == 0 {
		return nil
	}
	firstSeq, _ := c.buffer[0]["seq"].(int)
	if firstSeq > lastSeq+1 {
		return nil
	}
	var out []map[string]any
	for _, ev := range c.buffer {
		if seq, _ := ev["seq"].(int); seq > lastSeq {
			out = append(out, ev)
		}
	}
	return out
}

func (c *Controller) Emit(event map[string]any) {
	if event["type"] == "turn_end" {
		st, _ := event["status"].(string)
		var turnID string
		if st == "replied" || st == "done" {
			turnID = newHex16()
		}
		c.mu.Lock()
		c.suggestionTurn = turnID
		c.mu.Unlock()
		sum, _ := event["summary"].(string)
		if len(sum) > 300 {
			sum = sum[:300]
		}
		_ = session.AtomicWriteJSON(filepath.Join(c.Dir, ".state", "workbench.json"), map[string]any{
			"outcome": st,
			"time":    float64(time.Now().UnixMilli()) / 1000.0,
			"turn_id": turnID,
			"summary": sum,
		})
	}

	c.mu.Lock()
	kind, _ := event["type"].(string)
	switch kind {
	case "retry":
		c.retry = fhruntime.CloneMap(event)
	case "model_call", "text", "reasoning", "tool_start", "retry_end", "turn_end", "transport_fallback":
		c.retry = nil
	}
	c.doing = updateDoing(event, c.doing)
	if kind == "transport_fallback" {
		c.transportNotice = fhruntime.CloneMap(event)
	} else if kind == "model_call" || kind == "turn_end" {
		c.transportNotice = nil
	}
	c.seq++
	evCopy := fhruntime.CloneMap(event)
	evCopy["seq"] = c.seq
	c.buffer = append(c.buffer, evCopy)
	if len(c.buffer) > 500 {
		c.buffer = c.buffer[len(c.buffer)-500:]
	}
	var chans []chan map[string]any
	for _, ch := range c.listeners {
		chans = append(chans, ch)
	}
	c.mu.Unlock()

	for _, ch := range chans {
		select {
		case ch <- evCopy:
		default:
		}
	}
}

func updateDoing(event, was map[string]any) map[string]any {
	kind, _ := event["type"].(string)
	var label string
	if was != nil {
		label, _ = was["label"].(string)
	}
	out := map[string]any{}
	if label != "" {
		out["label"] = label
	}
	switch kind {
	case "model_call", "reasoning", "tool_end", "retry_end":
		if kind == "reasoning" && was != nil && was["kind"] == "thinking" {
			return was
		}
		out["kind"] = "thinking"
		return out
	case "text":
		if was != nil && was["kind"] == "writing" {
			return was
		}
		out["kind"] = "writing"
		return out
	case "tool_start":
		args, _ := event["args"].(map[string]any)
		desc, _ := args["description"].(string)
		desc = strings.Join(strings.Fields(desc), " ")
		if len(desc) > 120 {
			desc = desc[:120]
		}
		if desc != "" {
			out["label"] = desc
		}
		line := desc
		if line == "" {
			cmd, _ := args["command"].(string)
			line = strings.TrimSpace(strings.SplitN(cmd, "\n", 2)[0])
		}
		if len(line) > 160 {
			line = line[:160]
		}
		name, _ := event["name"].(string)
		if name == "bash" || name == "shell" {
			out["kind"] = "command"
			out["text"] = line
		} else {
			out["kind"] = "tool"
			out["text"] = name
		}
		return out
	case "retry":
		out["kind"] = "retrying"
		return out
	case "compaction_start":
		out["kind"] = "compacting"
		return out
	case "turn_end", "idle", "interrupt":
		return nil
	default:
		return was
	}
}

func (c *Controller) State() map[string]any {
	cfg := c.Agent.CfgSnapshot()
	m := c.Agent.MetaSnapshot()
	info := session.Info(c.Dir)
	if info == nil {
		info = map[string]any{}
	}
	c.mu.RLock()
	queued := append([]string(nil), c.queued...)
	waiting := append([]queuedEntry(nil), c.waiting...)
	pending := fhruntime.CloneMap(c.pending)
	busy := c.busy
	stopping := c.stopping
	retry := c.retry
	tn := c.transportNotice
	elsewhere := c.elsewhere && !c.busy
	var since any
	if busy {
		since = c.askedAt
	} else if c.elsewhere && c.elsewhereSince != nil {
		since = *c.elsewhereSince
	}
	sugTurn := c.suggestionTurn
	c.mu.RUnlock()

	model := fhruntime.CfgString(cfg, "model", "")
	if pm, ok := pending["model"].(string); ok && pm != "" {
		model = pm
	}
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	steer := false
	if rp, ok := c.Agent.Provider.(*fhruntime.ResponsesProvider); ok {
		steer = rp.Steerable(c.Agent)
	}

	cw := fhruntime.CfgInt(cfg, "context_window", 0)
	ctxTok := int(jsonFloat(m["last_context_tokens"]))
	var ctxShare any
	if cw > 0 {
		ctxShare = float64(ctxTok) / float64(cw)
	}
	costText := ""
	if known, ok := m["cost_known"].(bool); !ok || known {
		prefix := ""
		if m["auth"] == "chatgpt" {
			prefix = "≈"
		}
		costText = fmt.Sprintf("%s$%.2f", prefix, jsonFloat(m["cost_usd"]))
	}

	return map[string]any{
		"id":                 filepath.Base(c.Dir),
		"title":              info["title"],
		"cwd":                c.CWD,
		"busy":               busy,
		"project":            session.ProjectPath(info),
		"stopping":           stopping,
		"retry":              retry,
		"transport_notice":   tn,
		"elsewhere":          elsewhere,
		"pinned":             info["pinned"] == true,
		"archived":           info["archived"] == true,
		"image_max_bytes":    attachments.Budget(cfg),
		"model":              cfg["model"],
		"reasoning_effort":   cfg["reasoning_effort"],
		"efforts":            session.ModelEfforts(cfg, model),
		"compaction":         cfg["compaction"],
		"progress_updates":   cfg["progress_updates"] == true,
		"next_question":      cfg["next_question"] == true,
		"suggestion_turn":    sugTurn,
		"provider":           prov,
		"models_scope":       prov + "|" + fhruntime.CfgString(cfg, "api_base", ""),
		"connection":         fhruntime.CfgString(cfg, "connection_id", "current"),
		"account":            c.accountText(),
		"service":            ServiceText(cfg, fmt.Sprint(m["auth"])),
		"context_tokens":     ctxTok,
		"context_window":     cfg["context_window"],
		"context_share":      ctxShare,
		"cost":               costText,
		"model_calls":        m["model_calls"],
		"since":              since,
		"steer":              steer,
		"commands":           m["bash_calls"],
		"items":              len(c.Agent.Items),
		"undo_off":           c.Snaps.Disabled,
		"queued":             queued,
		"queued_messages":    waiting,
		"pending":            pending,
	}
}

func ServiceText(cfg map[string]any, authKind string) string {
	prov := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	base := fhruntime.CfgString(cfg, "api_base", fhruntime.DefaultAPIBases[prov])
	if authKind == "chatgpt" || fhruntime.PlanSigns(cfg, nil) {
		return "ChatGPT"
	}
	if svc := session.ServiceOf(prov, base); svc != "" {
		return session.Services[svc].Label
	}
	if prov == fhruntime.ProviderCopilot {
		return "GitHub Copilot"
	}
	return prov
}

func (c *Controller) accountText() string {
	if prob := session.CredentialsProblem(c.Agent.Cfg); prob == "" {
		if authKind, _ := c.Agent.Meta["auth"].(string); authKind != "" && authKind != "none" {
			return "Signed in (" + authKind + ")"
		}
		if base := fhruntime.CfgString(c.Agent.Cfg, "api_base", ""); base != "" {
			return "Using " + base
		}
		return "Ready"
	} else {
		return prob
	}
}

func (c *Controller) currentJournalSize() int64 {
	info, err := os.Stat(c.Agent.JournalPath())
	if err != nil {
		return 0
	}
	return info.Size()
}

func (c *Controller) mine() {
	c.journalSize = c.currentJournalSize()
}

func (c *Controller) watch() {
	t := time.NewTicker(WatchEvery)
	defer t.Stop()
	for range t.C {
		c.mu.RLock()
		closed := c.closed
		busy := c.busy
		was := c.elsewhere
		lastSz := c.journalSize
		c.mu.RUnlock()
		if closed {
			return
		}
		if busy {
			continue
		}
		size := c.currentJournalSize()
		now := platform.IsLocked(c.Agent.SessionLockPath())
		if size == lastSz && !was && !now {
			continue
		}
		if size == lastSz && now == was {
			continue
		}
		shown := History(c.Dir)
		c.invalidateSuggestion(false)
		c.mu.Lock()
		if c.busy || c.closed {
			c.mu.Unlock()
			continue
		}
		c.journalSize = size
		c.elsewhere = now
		if !now {
			c.Agent.Sync()
			c.Fresh = c.Fresh && len(c.Agent.Items) == 0
			c.elsewhereSince = nil
		} else {
			ts := float64(time.Now().UnixMilli()) / 1000.0
			c.elsewhereSince = &ts
		}
		c.mu.Unlock()
		c.Emit(map[string]any{
			"type":    "external",
			"state":   c.State(),
			"history": shown,
			"done":    was && !now,
		})
	}
}

func (c *Controller) observe(kind string, data map[string]any) {
	switch kind {
	case "model_call":
		c.mu.Lock()
		c.said = ""
		c.saidAt = len(c.Agent.Items)
		c.mu.Unlock()
		c.Emit(map[string]any{"type": "model_call", "turn": data["turn"]})
	case "stream":
		c.mu.RLock()
		hasRetry := c.retry != nil
		c.mu.RUnlock()
		if hasRetry {
			c.Emit(map[string]any{"type": "retry_end"})
		}
		ev, _ := data["event"].(string)
		d, _ := data["data"].(map[string]any)
		switch ev {
		case "response.output_text.delta":
			delta, _ := d["delta"].(string)
			c.mu.Lock()
			c.said += delta
			c.mu.Unlock()
			c.Emit(map[string]any{"type": "text", "delta": delta})
		case "response.reasoning_summary_text.delta":
			c.Emit(map[string]any{"type": "reasoning", "delta": d["delta"]})
		case "response.output_item.done", "response.completed", "response.reasoning_summary_part.done":
			c.Emit(map[string]any{"type": "block_end"})
		}
	case "tool_start":
		c.mu.Lock()
		c.turnTools++
		c.mu.Unlock()
		c.Emit(map[string]any{"type": "tool_start", "name": data["name"], "args": data["args"]})
		if data["name"] == "bash" || data["name"] == "shell" {
			c.followOutput()
		}
	case "tool_end":
		c.stopTail()
		resStr := fmt.Sprint(data["result"])
		ok := true
		status := ""
		if data["name"] == "bash" || data["name"] == "shell" {
			resStr, ok, status = BashParts(resStr)
		}
		c.Emit(map[string]any{"type": "tool_end", "name": data["name"], "output": Clip(resStr, OutputMax), "ok": ok, "status": status})
	case "compaction_start":
		c.Emit(map[string]any{"type": "compaction_start"})
	case "compaction", "compaction_failed":
		c.Emit(map[string]any{"type": "compaction", "note": export.CompactionNote(data), "state": c.State()})
	case "transcript_edit":
		ev := editEvent(data, data["when"] == "between turns")
		ev["state"] = c.State()
		c.Emit(ev)
	case "delivered":
		txt, _ := data["text"].(string)
		c.mu.Lock()
		ent := c.forgetWaitingLocked(txt, "steer", false)
		c.mu.Unlock()
		var qid any
		if ent != nil {
			qid = ent.ID
		}
		c.Emit(map[string]any{"type": "user", "text": txt, "queued": true, "queue_id": qid, "images": 0, "pictures": []string{}})
	case "retry":
		c.mu.Lock()
		c.said = ""
		c.mu.Unlock()
		ev := map[string]any{"type": "retry"}
		for k, v := range data {
			ev[k] = v
		}
		c.Emit(ev)
	case "transport_fallback":
		c.mu.Lock()
		c.said = ""
		c.mu.Unlock()
		ev := map[string]any{"type": "transport_fallback"}
		for k, v := range data {
			ev[k] = v
		}
		c.Emit(ev)
	}
}

func (c *Controller) followOutput() {
	c.stopTail()
	outDir := c.Agent.OutDir
	before := map[string]bool{}
	if entries, err := os.ReadDir(outDir); err == nil {
		for _, e := range entries {
			before[e.Name()] = true
		}
	}
	stopCh := make(chan struct{})
	c.mu.Lock()
	c.tailStop = stopCh
	c.mu.Unlock()

	go func() {
		var path string
		var pos int64
		sent := 0
		skipped := false
		t := time.NewTicker(TailEvery)
		defer t.Stop()
		for sent < OutputMax {
			select {
			case <-stopCh:
				return
			case <-t.C:
			}
			if path == "" {
				if entries, err := os.ReadDir(outDir); err == nil {
					for i := len(entries) - 1; i >= 0; i-- {
						if !before[entries[i].Name()] {
							path = filepath.Join(outDir, entries[i].Name())
							break
						}
					}
				}
			}
			if path != "" {
				if f, err := os.Open(path); err == nil {
					_, _ = f.Seek(pos, io.SeekStart)
					buf := make([]byte, OutputMax*4)
					n, _ := f.Read(buf)
					_ = f.Close()
					if n > 0 {
						pos += int64(n)
						txt := string(bytes.ToValidUTF8(buf[:n], []byte("\ufffd")))
						if !skipped {
							if nl := strings.IndexByte(txt, '\n'); nl >= 0 {
								txt = txt[nl+1:]
								skipped = true
							} else {
								txt = ""
							}
						}
						if txt != "" {
							sent += len(txt)
							c.Emit(map[string]any{"type": "tool_output", "delta": txt})
						}
					}
				}
			}
		}
	}()
}

func (c *Controller) stopTail() {
	c.mu.Lock()
	if c.tailStop != nil {
		close(c.tailStop)
		c.tailStop = nil
	}
	c.mu.Unlock()
}

func (c *Controller) Send(text string, images []NamedImage, mode string) (string, error) {
	if mode == "" {
		mode = "steer"
	}
	if mode != "steer" && mode != "queue" {
		return "", &ControlError{Message: "Message mode must be steer or queue."}
	}
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return "", &ControlError{Message: "The message is empty."}
	}
	if text == "" {
		text = "(see the image)"
	}

	c.mu.Lock()
	if c.busy {
		var parts []map[string]any
		var atts []map[string]any
		qDir := filepath.Join(c.Dir, ".state", "queue")
		for _, img := range images {
			picName, _ := export.StoreImage(qDir, img.Data)
			atts = append(atts, map[string]any{"name": img.Name, "picture": picName})
			if ip := imageDataPart(img.Data); ip != nil {
				parts = append(parts, ip)
			}
		}
		c.queued = append(c.queued, text)
		c.waiting = append(c.waiting, queuedEntry{
			ID:     newHex16(),
			Text:   text,
			Mode:   mode,
			Images: atts,
		})
		if mode == "queue" {
			c.deferred = append(c.deferred, deferredTurn{Text: text, Images: images})
		} else {
			c.Agent.QueueMessage(text, parts)
		}
		c.mu.Unlock()
		c.Emit(map[string]any{"type": "queue_changed", "state": c.State()})
		return "queued", nil
	}

	if platform.IsLocked(c.Agent.SessionLockPath()) {
		c.elsewhere = true
		c.mu.Unlock()
		return "", &ControlError{Message: "The model is working on this session in another Nowt window or terminal."}
	}
	if prob := session.CredentialsProblem(c.Agent.Cfg); prob != "" {
		c.mu.Unlock()
		return "", &ControlError{Message: prob}
	}
	c.invalidateSuggestionLocked(true)
	c.Agent.ResetCancel()
	c.stopping = false
	c.busy = true
	c.askedAt = float64(time.Now().UnixMilli()) / 1000.0
	doneCh := make(chan struct{})
	c.workerDone = doneCh
	c.mu.Unlock()

	c.Emit(map[string]any{"type": "user", "text": text, "images": len(images), "n": len(c.Asked())})
	go c.work(text, images, doneCh)
	return "started", nil
}

func (c *Controller) forgetWaitingLocked(text, mode string, latest bool) *queuedEntry {
	start, end, step := 0, len(c.waiting), 1
	if latest {
		start, end, step = len(c.waiting)-1, -1, -1
	}
	for i := start; i != end; i += step {
		if c.waiting[i].Text == text && c.waiting[i].Mode == mode {
			ent := c.waiting[i]
			c.waiting = append(c.waiting[:i], c.waiting[i+1:]...)
			for qi, q := range c.queued {
				if q == text {
					c.queued = append(c.queued[:qi], c.queued[qi+1:]...)
					break
				}
			}
			return &ent
		}
	}
	return nil
}

func (c *Controller) Unqueue(text, queueID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ent *queuedEntry
	if queueID != "" {
		for i := range c.waiting {
			if c.waiting[i].ID == queueID {
				ent = &c.waiting[i]
				break
			}
		}
		if ent == nil {
			return &ControlError{Message: "The model has read it already."}
		}
		text = ent.Text
	}
	if ent == nil || ent.Mode == "queue" {
		for i := len(c.deferred) - 1; i >= 0; i-- {
			if c.deferred[i].Text == text {
				c.deferred = append(c.deferred[:i], c.deferred[i+1:]...)
				removed := c.forgetWaitingLocked(text, "queue", true)
				var qid any
				if removed != nil {
					qid = removed.ID
				}
				c.Emit(map[string]any{"type": "unqueued", "text": text, "queue_id": qid, "state": c.State()})
				return nil
			}
		}
	}
	if !c.Agent.Unqueue(text) {
		return &ControlError{Message: "The model has read it already."}
	}
	removed := c.forgetWaitingLocked(text, "steer", true)
	var qid any
	if removed != nil {
		qid = removed.ID
	}
	c.Emit(map[string]any{"type": "unqueued", "text": text, "queue_id": qid, "state": c.State()})
	return nil
}

func (c *Controller) work(text string, images []NamedImage, doneCh chan struct{}) {
	defer close(doneCh)
	defer func() {
		c.stopTail()
		c.mu.Lock()
		c.mine()
		c.busy = false
		c.stopping = false
		if len(c.deferred) > 0 {
			var texts []string
			for _, d := range c.deferred {
				texts = append(texts, d.Text)
			}
			c.Emit(map[string]any{"type": "returned", "texts": texts})
		}
		c.queued = nil
		c.waiting = nil
		c.deferred = nil
		prob := c.applyPendingLocked()
		stopped := c.interruptedEvent
		c.interruptedEvent = nil
		c.mu.Unlock()

		state := c.State()
		if stopped != nil {
			stopped["state"] = state
			c.Emit(stopped)
		}
		idleEv := map[string]any{"type": "idle", "state": state}
		if prob != "" {
			idleEv["problem"] = prob
		}
		c.Emit(idleEv)
	}()

	msg := text
	imgs := images
	for msg != "" {
		if !c.runSingleTurn(msg, imgs) {
			break
		}
		c.mu.Lock()
		left := c.Agent.TakePending(1)
		if len(left) > 0 {
			msg = left[0].Text
			imgs = nil
			ent := c.forgetWaitingLocked(msg, "steer", false)
			var qid any
			if ent != nil {
				qid = ent.ID
			}
			c.mu.Unlock()
			c.Emit(map[string]any{"type": "user", "text": msg, "images": 0, "queue_id": qid, "n": len(c.Asked())})
			continue
		}
		if len(c.deferred) > 0 {
			next := c.deferred[0]
			c.deferred = c.deferred[1:]
			msg = next.Text
			imgs = next.Images
			ent := c.forgetWaitingLocked(msg, "queue", false)
			var qid any
			if ent != nil {
				qid = ent.ID
			}
			c.mu.Unlock()
			c.Emit(map[string]any{"type": "user", "text": msg, "images": len(imgs), "queue_id": qid, "n": len(c.Asked())})
			continue
		}
		c.mu.Unlock()
		break
	}
}

func (c *Controller) runSingleTurn(text string, images []NamedImage) bool {
	c.Agent.Sync()
	asked := text
	at := len(c.Agent.Items)
	sent := float64(time.Now().UnixMilli()) / 1000.0
	c.mu.Lock()
	c.turnTools = 0
	c.mu.Unlock()

	var snapCommit string
	var snapMu sync.Mutex
	ready := c.Snaps.CheckpointAsync(strings.SplitN(asked, "\n", 2)[0], func(commit string) {
		snapMu.Lock()
		snapCommit = commit
		snapMu.Unlock()
		c.mu.Lock()
		recs := c.Messages()
		trunc := asked
		if len(trunc) > 4000 {
			trunc = trunc[:4000]
		}
		recs = append(recs, map[string]any{
			"items":  at,
			"commit": commit,
			"text":   trunc,
			"time":   sent,
		})
		_ = c.SaveMessages(recs)
		c.mu.Unlock()
	})
	c.mu.Lock()
	c.lastSnap = ready
	c.mu.Unlock()
	c.Agent.ToolsGate = func(ctx context.Context) error {
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { c.Agent.ToolsGate = nil }()

	var parts []map[string]any
	for _, img := range images {
		_, _ = export.StoreImage(c.Dir, img.Data)
		if ip := imageDataPart(img.Data); ip != nil {
			parts = append(parts, ip)
		}
	}
	if c.Fresh {
		trusted := c.Agent.Cfg["project_instructions"] != false
		text = session.ContextBlock(c.CWD, trusted, c.MCPNames, c.Agent.Shell) + text
		c.Fresh = false
	} else if c.MCPRefresh != "" {
		text = c.MCPRefresh + "\n\n" + text
		c.MCPRefresh = ""
	}

	t0 := time.Now()
	kept := false
	onCancel := func() {
		c.mu.RLock()
		said := strings.TrimSpace(c.said)
		saidAt := c.saidAt
		c.mu.RUnlock()
		var keptItem json.RawMessage
		if said != "" && len(c.Agent.Items) == saidAt {
			keptItem = SaidItem(c.Agent.Provider.Name(), said)
			c.Agent.Journal("assistant", map[string]any{"text": said})
			kept = true
		}
		c.Agent.Interrupted()
		if len(keptItem) > 0 {
			c.Agent.Items = append(c.Agent.Items, keptItem)
			c.Agent.SaveTranscript(true)
			c.Agent.SaveMeta()
		}
	}

	status, summary, err := c.Agent.Submit(context.Background(), text, parts, false, onCancel)
	if errors.Is(err, fhruntime.ErrCancelled) || status == "interrupted" {
		c.mu.Lock()
		c.said = ""
		pending := c.Agent.TakePending(0)
		var dropped []string
		for _, p := range pending {
			dropped = append(dropped, p.Text)
		}
		for _, d := range c.deferred {
			dropped = append(dropped, d.Text)
		}
		c.deferred = nil
		giveBack := append([]string(nil), c.queued...)
		c.interruptedEvent = map[string]any{
			"type":     "turn_end",
			"status":   "interrupted",
			"summary":  "",
			"not_sent": dropped,
			"give_back": giveBack,
			"kept":     kept,
		}
		c.mu.Unlock()
		return false
	}
	if errors.Is(err, fhruntime.ErrSessionBusy) {
		<-ready
		c.mu.Lock()
		c.elsewhere = true
		c.mu.Unlock()
		c.Emit(map[string]any{
			"type":      "turn_end",
			"status":    "error",
			"not_sent":  []string{asked},
			"give_back": []string{asked},
			"summary":   "The model is working on this session in another Nowt window or terminal; your message was not sent.",
		})
		return false
	}
	<-ready
	snapMu.Lock()
	cm := snapCommit
	snapMu.Unlock()
	c.reportChanges(cm)

	elapsedS := float64(int(time.Since(t0).Seconds()*10+0.5)) / 10.0
	evSummary := summary
	if status == "replied" {
		evSummary = ""
	}
	c.Emit(map[string]any{
		"type":      "turn_end",
		"status":    status,
		"summary":   evSummary,
		"elapsed_s": elapsedS,
	})
	hooks.RunEvent("post_turn", map[string]any{
		"session":   filepath.Base(c.Dir),
		"cwd":       c.CWD,
		"status":    status,
		"elapsed_s": elapsedS,
	}, c.CWD, false)
	return status == "replied" || status == "done"
}

func (c *Controller) reportChanges(commit string) {
	if commit == "" || c.Snaps.Disabled != "" {
		return
	}
	res, err := c.Snaps.Diff(commit, "", 0, "")
	if err != nil {
		return
	}
	c.Snaps.Finish(commit, res.To)
	if len(res.Files) > 0 {
		files := res.Files
		if len(files) > 200 {
			files = files[:200]
		}
		c.Agent.Journal("changes", map[string]any{"files": files, "commit": commit, "to": res.To})
		c.Emit(map[string]any{"type": "changes", "files": files, "commit": commit, "to": res.To})
	}
}

func (c *Controller) Interrupt() {
	c.mu.Lock()
	pg := c.shellPG
	sc := c.shellCancel
	busy := c.busy
	first := !c.stopping
	if busy {
		c.stopping = true
	}
	c.mu.Unlock()
	if sc != nil {
		sc()
	}
	if pg != nil {
		_ = pg.Kill()
		return
	}
	if !busy {
		return
	}
	if first {
		c.Emit(map[string]any{"type": "stopping"})
	}
	c.Agent.Cancel()
}

func (c *Controller) Idle() error {
	if c.Busy() {
		return &ControlError{Message: "This waits until the model is done."}
	}
	return nil
}

func (c *Controller) WaitSnapshot() {
	c.mu.RLock()
	ch := c.lastSnap
	c.mu.RUnlock()
	if ch != nil {
		<-ch
	}
}

func (c *Controller) Shell(command string, share bool) (map[string]any, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil, &ControlError{Message: "There is no command."}
	}
	c.mu.Lock()
	if c.shellPG != nil {
		c.mu.Unlock()
		return nil, &ControlError{Message: "A shell command is already running."}
	}
	c.invalidateSuggestionLocked(true)
	ctx, cancel := context.WithCancel(context.Background())
	c.shellCancel = cancel
	c.mu.Unlock()

	defer func() {
		cancel()
		c.mu.Lock()
		c.shellPG = nil
		c.shellCancel = nil
		c.mu.Unlock()
	}()

	c.Emit(map[string]any{"type": "shell_start", "command": command})
	argv := c.Agent.Shell.CommandArgs(command)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = c.CWD
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	platform.PrepareProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, &ControlError{Message: err.Error()}
	}
	pg, _ := platform.AttachProcessGroup(cmd)
	c.mu.Lock()
	c.shellPG = pg
	c.mu.Unlock()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		if pg != nil {
			_ = pg.Kill()
		}
		waitErr = <-waitCh
	}
	if pg != nil {
		_ = pg.Close()
	}

	rc := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else {
			rc = -1
		}
	}
	output := outBuf.String()
	if ctx.Err() != nil {
		output += "\n[stopped]"
	}
	if share {
		shared := fmt.Sprintf("I ran this command myself:\n$ %s\n%s\n[exit %d]", command, strings.TrimRight(output, "\n"), rc)
		if c.Busy() {
			c.Agent.QueueMessage(shared, nil)
		} else {
			if err := c.Agent.AddUserContext(shared); errors.Is(err, fhruntime.ErrSessionBusy) {
				share = false
				c.mu.Lock()
				c.elsewhere = true
				c.mu.Unlock()
			} else {
				c.mine()
			}
		}
	}
	ev := map[string]any{
		"type":    "shell",
		"command": command,
		"rc":      rc,
		"output":  Clip(strings.TrimRight(output, "\n"), OutputMax),
		"shared":  share,
	}
	c.Emit(ev)
	return ev, nil
}

func (c *Controller) Changes(commit, to string) (map[string]any, error) {
	c.WaitSnapshot()
	if c.Snaps.Disabled != "" {
		return map[string]any{"off": c.Snaps.Disabled, "files": []any{}, "patch": "", "label": ""}, nil
	}
	label := ""
	if commit == "" {
		entries := c.Snaps.Entries()
		if len(entries) == 0 {
			return map[string]any{"files": []any{}, "patch": "", "label": ""}, nil
		}
		last := entries[len(entries)-1]
		commit = last.Commit
		label = last.Label
	}
	res, err := c.Snaps.Diff(commit, to, 400_000, "")
	if err != nil {
		return nil, &ControlError{Message: "Could not read saved checkpoint diff.", Detail: err.Error()}
	}
	return map[string]any{
		"commit": res.Commit,
		"to":     res.To,
		"files":  res.Files,
		"patch":  res.Patch,
		"cut":    res.Cut,
		"label":  label,
	}, nil
}

func (c *Controller) Undo() (map[string]any, error) {
	if err := c.Idle(); err != nil {
		return nil, err
	}
	c.invalidateSuggestion(true)
	c.WaitSnapshot()
	if c.Snaps.Disabled != "" {
		return nil, &ControlError{Message: c.Snaps.Disabled}
	}
	last, done, err := c.Snaps.Undo(true)
	if err != nil {
		return nil, &ControlError{Message: err.Error()}
	}
	if last == nil {
		return nil, &ControlError{Message: "Nothing to undo in this session."}
	}
	if len(done) > 0 {
		var paths []string
		for i, fc := range done {
			if i >= 20 {
				break
			}
			paths = append(paths, fc.Path)
		}
		c.Agent.Notes = append(c.Agent.Notes, fmt.Sprintf("[harness] the user undid the file changes made since their message “%s”; restored: %s.", last.Label, strings.Join(paths, ", ")))
	}
	return map[string]any{"label": last.Label, "files": done}, nil
}

func (c *Controller) RevertFiles(paths []string) (map[string]any, error) {
	if err := c.Idle(); err != nil {
		return nil, err
	}
	c.invalidateSuggestion(true)
	c.WaitSnapshot()
	if c.Snaps.Disabled != "" {
		return nil, &ControlError{Message: c.Snaps.Disabled}
	}
	entries := c.Snaps.Entries()
	if len(entries) == 0 {
		return nil, &ControlError{Message: "No checkpoint to restore."}
	}
	last := entries[len(entries)-1]
	done, err := c.Snaps.RestorePaths(last.Commit, paths)
	if err != nil {
		return nil, &ControlError{Message: err.Error()}
	}
	return map[string]any{"label": last.Label, "files": done}, nil
}

func (c *Controller) PutBack() (map[string]any, error) {
	if err := c.Idle(); err != nil {
		return nil, err
	}
	c.invalidateSuggestion(true)
	c.WaitSnapshot()
	if c.Snaps.Overwritten == nil {
		return nil, &ControlError{Message: "There are no overwritten changes to put back."}
	}
	done, err := c.Snaps.RestorePaths(c.Snaps.Overwritten.Commit, c.Snaps.Overwritten.Paths)
	if err != nil {
		return nil, &ControlError{Message: err.Error()}
	}
	c.Snaps.Overwritten = nil
	return map[string]any{"files": done}, nil
}

func (c *Controller) RewindPreview(n int) (map[string]any, error) {
	if err := c.Idle(); err != nil {
		return nil, err
	}
	shown := c.Asked()
	records := c.Messages()
	if n < 0 || n >= len(shown) {
		return nil, &ControlError{Message: "There is no such message to go back to."}
	}
	at := n - (len(shown) - len(records))
	var commit string
	if at >= 0 && at < len(records) {
		commit, _ = records[at]["commit"].(string)
	}
	if c.Snaps.Disabled != "" || commit == "" {
		msg := c.Snaps.Disabled
		if msg == "" {
			msg = "No saved file checkpoint for this message."
		}
		return map[string]any{"files": []any{}, "off": msg}, nil
	}
	files, err := c.Snaps.PreviewRestoreTo(commit)
	if err != nil {
		return map[string]any{"files": []any{}, "off": err.Error()}, nil
	}
	return map[string]any{"files": files}, nil
}

func (c *Controller) Rewind(n int, what string, force bool) (map[string]any, error) {
	if err := c.Idle(); err != nil {
		return nil, err
	}
	c.invalidateSuggestion(true)
	c.WaitSnapshot()
	shown := c.Asked()
	if n < 0 || n >= len(shown) || (what != "conversation" && what != "code" && what != "both") {
		return nil, &ControlError{Message: "There is no such message to go back to."}
	}
	records := c.Messages()
	offset := len(shown) - len(records)
	var commit string
	var rec map[string]any
	if n-offset >= 0 && n-offset < len(records) {
		rec = records[n-offset]
		commit, _ = rec["commit"].(string)
	}
	text, _ := shown[n]["text"].(string)
	cut := c.cutPoint(rec, text)
	code := what == "code" || what == "both"
	talk := what == "conversation" || what == "both"
	if talk && cut < 0 {
		return nil, &ControlError{Message: "A context edit took this message out of the transcript; only the files can go back."}
	}

	var restoredCount int
	var overwritten []string
	if code && commit != "" && c.Snaps.Disabled == "" {
		done, err := c.Snaps.RestoreTo(commit, true, force)
		if err != nil {
			return nil, &ControlError{Message: err.Error()}
		}
		restoredCount = len(done)
		if c.Snaps.Overwritten != nil {
			overwritten = c.Snaps.Overwritten.Paths
		}
	}
	if talk && cut >= 0 {
		c.Agent.Items = c.Agent.Items[:cut]
		c.Agent.SaveTranscript(true)
		c.Agent.Journal("rewind", map[string]any{"users": n})
		c.Agent.SaveMeta()
		c.mine()
		if n-offset >= 0 {
			_ = c.SaveMessages(records[:n-offset])
		}
		if cut == 0 {
			c.Fresh = true
		}
	}
	resText := ""
	if talk {
		resText = text
	}
	return map[string]any{
		"text":         resText,
		"files":        restoredCount,
		"conversation": talk,
		"overwritten":  overwritten,
	}, nil
}

func (c *Controller) cutPoint(rec map[string]any, text string) int {
	snippet := strings.TrimSpace(text)
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	var found []int
	for i, item := range c.Agent.Items {
		if snippet != "" && strings.Contains(fhruntime.ExtractUserItemText(item), snippet) {
			found = append(found, i)
		}
	}
	if rec != nil {
		at := int(jsonFloat(rec["items"]))
		for _, idx := range found {
			if idx >= at && idx <= at+2 {
				return at
			}
		}
	}
	if len(found) > 0 {
		return found[0]
	}
	return -1
}

func (c *Controller) Branch(n int) (string, error) {
	if err := c.Idle(); err != nil {
		return "", err
	}
	c.WaitSnapshot()
	shown := c.Asked()
	if n < 0 || n >= len(shown) {
		return "", &ControlError{Message: "There is no such reply to branch from."}
	}
	info := session.Info(c.Dir)
	hasProj := session.ProjectPath(info) != ""
	newDir, err := session.Create(session.CreateOptions{
		CWD:         c.CWD,
		Interactive: true,
		Project:     hasProj,
	})
	if err != nil {
		return "", &ControlError{Message: err.Error()}
	}
	for _, name := range []string{"config.yaml", "config.json", "prompt.md", "snapshots.json"} {
		copyFileIfExists(filepath.Join(c.Dir, name), filepath.Join(newDir, name))
	}
	copyFileIfExists(filepath.Join(c.Dir, "log", "journal.jsonl"), filepath.Join(newDir, "log", "journal.jsonl"))

	records := c.Messages()
	offset := len(shown) - len(records)
	items := append([]json.RawMessage(nil), c.Agent.Items...)
	keptCount := n + 1 - offset
	if keptCount < 0 {
		keptCount = 0
	}
	if keptCount > len(records) {
		keptCount = len(records)
	}
	if n+1 < len(shown) {
		nxt := n + 1
		var rec map[string]any
		if nxt-offset >= 0 && nxt-offset < len(records) {
			rec = records[nxt-offset]
		}
		txt, _ := shown[nxt]["text"].(string)
		cut := c.cutPoint(rec, txt)
		if cut < 0 {
			return "", &ControlError{Message: "A context edit took the next message out of the transcript."}
		}
		items = items[:cut]
		if f, err := os.OpenFile(filepath.Join(newDir, "log", "journal.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			b, _ := json.Marshal(map[string]any{"ts": float64(time.Now().UnixMilli()) / 1000.0, "kind": "rewind", "users": n + 1})
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
	_ = session.AtomicWriteJSON(filepath.Join(newDir, "messages.json"), records[:keptCount])

	newMeta := fhruntime.CloneMap(c.Agent.Meta)
	newMeta["status"] = "idle"
	newMeta["finish_summary"] = nil
	_ = session.AtomicWriteJSON(filepath.Join(newDir, ".state", "meta.json"), newMeta)

	copyAg := fhruntime.NewAgent(newDir)
	copyAg.LogToStderr = false
	_, _ = copyAg.Start()
	copyAg.Items = items
	copyAg.SaveTranscript(true)
	copyAg.SaveMeta()

	title, _ := info["title"].(string)
	if title == "" {
		title = "Untitled"
	}
	if !strings.HasSuffix(title, "(branch)") {
		title += " (branch)"
	}
	_ = session.SetTitle(newDir, title)
	return newDir, nil
}

func (c *Controller) Context() map[string]any {
	rows := make([]map[string]any, 0, len(c.Agent.Items))
	total := 0
	for _, it := range c.Agent.Items {
		s := ItemSummary(it)
		rows = append(rows, s)
		total += s["chars"].(int)
	}
	if total == 0 {
		total = 1
	}
	tok := int(jsonFloat(c.Agent.MetaValue("last_context_tokens")))
	for _, r := range rows {
		ch := r["chars"].(int)
		if tok > 0 {
			r["tokens"] = (tok*ch + total/2) / total
		} else {
			r["tokens"] = (ch + 2) / 4
		}
	}
	cfg := c.Agent.CfgSnapshot()
	return map[string]any{
		"items":  rows,
		"tokens": tok,
		"window": cfg["context_window"],
		"path":   c.Agent.TranscriptPath(),
	}
}

func (c *Controller) Configure(key string, value any) error {
	c.mu.Lock()
	if c.busy {
		c.pending[key] = value
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	if key == "reasoning_effort" {
		sVal, _ := value.(string)
		offered := session.ModelEfforts(c.Agent.Cfg)
		ok := false
		for _, o := range offered {
			if o == sVal {
				ok = true
				break
			}
		}
		if !ok && len(offered) > 0 {
			return &ControlError{Message: fmt.Sprintf("Unsupported reasoning effort %q.", sVal)}
		}
	}
	c.invalidateSuggestion(true)
	changes := map[string]any{key: value}
	if key == "model" {
		if mStr, ok := value.(string); ok {
			if gw, ok := c.Agent.Cfg["gateway"].(map[string]any); ok {
				if route := session.GatewayRoute(mStr, gw); route != nil {
					rp, _ := route["provider"].(string)
					if rp != "" && rp != c.Agent.Provider.Name() {
						if err := c.Agent.SwitchAPI(mStr, rp, route); err != nil {
							return &ControlError{Message: err.Error()}
						}
					}
					for rk, rv := range route {
						changes[rk] = rv
					}
				}
			}
			for mk, mv := range session.ModelChanges(c.Agent.Cfg, mStr) {
				changes[mk] = mv
			}
		}
	}
	var diskCfg map[string]any
	if raw, err := os.ReadFile(c.Agent.ConfigPath()); err == nil {
		_ = json.Unmarshal(raw, &diskCfg)
	}
	if diskCfg == nil {
		diskCfg = map[string]any{}
	}
	for k, v := range changes {
		diskCfg[k] = v
		c.Agent.Cfg[k] = v
	}
	_ = session.AtomicWriteJSON(c.Agent.ConfigPath(), diskCfg)
	if key == "progress_updates" {
		c.Agent.LoadPrompt()
	}
	c.mine()
	if key == "model" || key == "reasoning_effort" {
		session.SaveSessionSetting(c.Agent.Cfg, key, value)
	} else {
		_ = session.SaveSetting(key, value)
	}
	return nil
}

func (c *Controller) applyPendingLocked() string {
	pending := c.pending
	c.pending = map[string]any{}
	c.mu.Unlock()
	defer c.mu.Lock()
	if m, ok := pending["model"]; ok {
		if err := c.Configure("model", m); err != nil {
			return err.Error()
		}
		delete(pending, "model")
	}
	for k, v := range pending {
		if k == "reasoning_effort" {
			if s, ok := v.(string); ok {
				v = session.FitEffort(s, session.ModelEfforts(c.Agent.Cfg))
			}
		}
		if err := c.Configure(k, v); err != nil {
			return err.Error()
		}
	}
	return ""
}

func (c *Controller) Suggest(turn string, cancel bool) map[string]any {
	c.mu.RLock()
	st := c.suggestionTurn
	closed := c.closed
	busy := c.busy
	elsewhere := c.elsewhere
	c.mu.RUnlock()
	if turn == "" || turn != st {
		return map[string]any{"turn": turn, "status": "stale", "text": ""}
	}
	if cancel {
		c.Suggestions.Cancel(turn)
		return map[string]any{"turn": turn, "status": "cancelled", "text": ""}
	}
	if closed || busy || elsewhere || c.Agent.Cfg["next_question"] != true {
		return map[string]any{"turn": turn, "status": "disabled", "text": ""}
	}
	return c.Suggestions.Request(turn, c.Agent.Cfg, History(c.Dir))
}

func (c *Controller) publishSuggestion(res map[string]any) {
	c.mu.RLock()
	ok := !c.closed && !c.busy && res["turn"] == c.suggestionTurn && c.Agent.Cfg["next_question"] == true
	c.mu.RUnlock()
	if ok {
		ev := map[string]any{"type": "suggestion"}
		for k, v := range res {
			ev[k] = v
		}
		c.Emit(ev)
	}
}

func (c *Controller) invalidateSuggestion(persist bool) {
	c.mu.Lock()
	c.invalidateSuggestionLocked(persist)
	c.mu.Unlock()
}

func (c *Controller) invalidateSuggestionLocked(persist bool) {
	c.Suggestions.Cancel()
	c.suggestionTurn = ""
	if !persist {
		return
	}
	p := filepath.Join(c.Dir, ".state", "workbench.json")
	if raw, err := os.ReadFile(p); err == nil {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil && m != nil {
			delete(m, "turn_id")
			_ = session.AtomicWriteJSON(p, m)
		}
	}
}

func (c *Controller) Asked() []map[string]any {
	var out []map[string]any
	for _, ev := range export.Timeline(c.Dir) {
		if ev["kind"] == "user" && ev["queued"] != true {
			out = append(out, ev)
		}
	}
	return out
}

func (c *Controller) Messages() []map[string]any {
	raw, err := os.ReadFile(filepath.Join(c.Dir, "messages.json"))
	if err != nil {
		return nil
	}
	var out []map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func (c *Controller) SaveMessages(recs []map[string]any) error {
	return session.AtomicWriteJSON(filepath.Join(c.Dir, "messages.json"), recs)
}

func (c *Controller) ImageFile(rawPath string) ([]byte, string, int, error) {
	workdir := fhruntime.CfgString(c.Agent.Cfg, "workdir", c.CWD)
	p, pErr := platform.ParseFileURLOrPath(rawPath)
	if pErr != nil {
		return nil, "", 404, fmt.Errorf("no such image here")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(workdir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, "", 404, fmt.Errorf("no such image here")
	}
	allowed := false
	for _, root := range []string{workdir, c.Dir, os.TempDir()} {
		if absR, err := filepath.EvalSymlinks(root); err == nil {
			rel, rErr := filepath.Rel(absR, resolved)
			if rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				allowed = true
				break
			}
		}
	}
	if !allowed && gitflow.InRelatedWorktree(workdir, resolved) {
		allowed = true
	}
	if !allowed {
		return nil, "", 404, fmt.Errorf("no such image here")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", 404, fmt.Errorf("no such image here")
	}
	if info.Size() > fhruntime.ImageMaxBytes {
		return nil, "", 413, fmt.Errorf("the image is too large to show")
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, "", 404, err
	}
	mime := fhruntime.ImageMIME(data)
	if mime == "" {
		return nil, "", 404, fmt.Errorf("that is not an image")
	}
	return data, mime, 200, nil
}

// History builds the web UI conversation array from log/journal.jsonl.
func History(sessDir string) []map[string]any {
	var out []map[string]any
	asked := 0
	stored := export.StoredImages(sessDir)
	storedIdx := 0
	picturesByTS := map[string][]string{}
	for _, ev := range export.Journal(sessDir) {
		if ev["kind"] == "user" {
			nImgs := int(jsonFloat(ev["images"]))
			if nImgs > 0 {
				var names []string
				for i := 0; i < nImgs && storedIdx < len(stored); i++ {
					names = append(names, filepath.Base(stored[storedIdx]))
					storedIdx++
				}
				picturesByTS[fmt.Sprint(ev["ts"])] = names
			}
		}
	}

	for _, e := range export.Timeline(sessDir) {
		k, _ := e["kind"].(string)
		switch k {
		case "user":
			queued := e["queued"] == true
			entry := map[string]any{
				"type":     "user",
				"text":     e["text"],
				"queued":   queued,
				"images":   e["images"],
				"at":       e["ts"],
				"pictures": picturesByTS[fmt.Sprint(e["ts"])],
			}
			if entry["pictures"] == nil {
				entry["pictures"] = []string{}
			}
			if !queued {
				entry["n"] = asked
				asked++
			}
			out = append(out, entry)
		case "shared":
			txt, _ := e["text"].(string)
			out = append(out, map[string]any{"type": "shared", "text": Clip(txt, OutputMax)})
		case "assistant":
			out = append(out, map[string]any{"type": "assistant", "text": e["text"], "at": e["ts"]})
		case "reasoning":
			out = append(out, map[string]any{"type": "thought", "text": e["text"], "at": e["ts"]})
		case "finish":
			out = append(out, map[string]any{"type": "finish", "summary": e["summary"], "at": e["ts"]})
		case "edit":
			out = append(out, editEvent(e, e["you"] == true))
		case "compaction", "compaction_failed":
			out = append(out, map[string]any{"type": "compaction", "note": export.CompactionNote(e)})
		case "interrupt":
			if len(out) > 0 && out[len(out)-1]["type"] == "assistant" {
				out[len(out)-1]["cut"] = true
			}
			out = append(out, map[string]any{"type": "interrupt", "at": e["ts"]})
		case "refusal":
			out = append(out, map[string]any{"type": "turn_end", "status": "stopped_refusal", "summary": ""})
		case "turn_end":
			out = append(out, map[string]any{"type": "turn_end", "status": e["status"], "summary": e["summary"], "at": e["ts"]})
		case "changes":
			out = append(out, map[string]any{"type": "changes", "files": e["files"], "commit": e["commit"], "to": e["to"]})
		case "bash", "shell":
			res, _ := e["result"].(map[string]any)
			entry := map[string]any{
				"type":   "tool",
				"name":   "bash",
				"args":   e["args"],
				"done":   res != nil,
				"ok":     true,
				"status": "",
			}
			if res != nil {
				entry["at"] = res["ts"]
				dur := jsonFloat(res["duration_s"])
				took := fmt.Sprintf("%.1fs", dur)
				rc := int(jsonFloat(res["exit_code"]))
				killed := res["killed"] == true
				ok := rc == 0 && !killed
				entry["ok"] = ok
				entry["output"] = Clip(strings.TrimRight(export.BashOutput(e), "\n"), OutputMax)
				if killed {
					entry["status"] = "killed after " + took
				} else if ok {
					entry["status"] = took
				} else {
					entry["status"] = fmt.Sprintf("exit %d · %s", rc, took)
				}
			} else {
				entry["ok"] = false
				if e["stopped"] == true {
					entry["status"] = "stopped"
				} else {
					entry["status"] = "no result"
				}
			}
			out = append(out, entry)
		}
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

func ItemSummary(raw json.RawMessage) map[string]any {
	size := len(raw)
	kind := "note"
	var texts []string
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil && m != nil {
		role, _ := m["role"].(string)
		typ, _ := m["type"].(string)
		switch {
		case typ == "reasoning":
			kind = "reasoning"
		case typ == "function_call" || (role == "assistant" && m["tool_calls"] != nil):
			kind = "call"
		case typ == "function_call_output" || role == "tool":
			kind = "result"
		case role == "user":
			kind = "user"
		case role == "assistant":
			kind = "assistant"
		}
		if s, ok := m["content"].(string); ok {
			texts = append(texts, s)
		} else if arr, ok := m["content"].([]any); ok {
			for _, p := range arr {
				if pm, ok := p.(map[string]any); ok {
					if pm["type"] == "tool_use" && kind != "call" {
						kind = "call"
					} else if pm["type"] == "tool_result" && kind != "result" {
						kind = "result"
					}
					if t, _ := pm["text"].(string); t != "" {
						texts = append(texts, t)
					}
				}
			}
		}
		if o, _ := m["output"].(string); o != "" {
			texts = append(texts, o)
		}
	}
	preview := strings.Join(strings.Fields(strings.Join(texts, " ")), " ")
	if len(preview) > 160 {
		preview = preview[:160]
	}
	if kind == "user" && strings.HasPrefix(preview, "[harness]") {
		kind = "note"
	}
	return map[string]any{
		"kind":    kind,
		"chars":   size,
		"preview": preview,
		"images":  0,
	}
}

func SaidItem(providerName, text string) json.RawMessage {
	switch providerName {
	case fhruntime.ProviderResponses:
		b, _ := json.Marshal(map[string]any{
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": text}},
		})
		return b
	case fhruntime.ProviderAnthropic:
		b, _ := json.Marshal(map[string]any{
			"role":    "assistant",
			"content": []any{map[string]any{"type": "text", "text": text}},
		})
		return b
	default:
		b, _ := json.Marshal(map[string]any{"role": "assistant", "content": text})
		return b
	}
}

func BashParts(raw string) (output string, ok bool, status string) {
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(lines) == 0 {
		return raw, true, ""
	}
	last := lines[len(lines)-1]
	if strings.HasPrefix(last, "[exit ") && strings.HasSuffix(last, "]") {
		inner := strings.TrimSuffix(strings.TrimPrefix(last, "[exit "), "]")
		rcStr, durStr, _ := strings.Cut(inner, ",")
		var rc int
		_, _ = fmt.Sscanf(strings.TrimSpace(rcStr), "%d", &rc)
		durStr = strings.TrimSpace(durStr)
		body := strings.Join(lines[:len(lines)-1], "\n")
		if rc == 0 {
			return body, true, durStr
		}
		return body, false, fmt.Sprintf("exit %d · %s", rc, durStr)
	}
	if strings.HasPrefix(last, "[killed after ") && strings.HasSuffix(last, "]") {
		body := strings.Join(lines[:len(lines)-1], "\n")
		return body, false, strings.TrimSuffix(strings.TrimPrefix(last, "["), "]")
	}
	return raw, true, ""
}

func Clip(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	half := limit / 2
	return text[:half] + fmt.Sprintf("\n… %d characters …\n", len(text)-limit) + text[len(text)-half:]
}

func editEvent(data map[string]any, you bool) map[string]any {
	if data["viewed"] != nil {
		return map[string]any{"type": "context_edit", "viewed": true, "note": export.ViewedNote(data["viewed"])}
	}
	return map[string]any{
		"type":          "context_edit",
		"you":           you,
		"note":          export.EditNote(data),
		"tokens_before": data["tokens_before"],
		"tokens_after":  data["tokens_after_est"],
	}
}

func imageDataPart(data []byte) map[string]any {
	mime := fhruntime.ImageMIME(data)
	if mime == "" {
		return nil
	}
	return map[string]any{
		"type":      "input_image",
		"image_url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
	}
}

func copyFileIfExists(src, dst string) {
	if data, err := os.ReadFile(src); err == nil {
		_ = platform.EnsurePrivateDir(filepath.Dir(dst))
		_ = os.WriteFile(dst, data, 0o600)
	}
}

func newHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func jsonFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}
