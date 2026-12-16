package suggestions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"freehand/internal/auth"
	"freehand/internal/platform"
	fhruntime "freehand/internal/runtime"
)

const TimeoutS = 15 * time.Second

const systemPrompt = `Predict the single most natural short follow-up prompt the user might type next (1 sentence, <= 120 chars, no markdown code blocks or bullet lists). Output ONLY the prompt text, or empty string if none.`

type Suggestions struct {
	Path    string
	Publish func(map[string]any)

	mu     sync.Mutex
	cancel context.CancelFunc
	active string
}

func New(path string, publish func(map[string]any)) *Suggestions {
	return &Suggestions{Path: path, Publish: publish}
}

func (s *Suggestions) Cancel(turnID ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(turnID) > 0 && turnID[0] != "" && s.active != turnID[0] {
		return
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.active = ""
}

// Request starts (or returns cached) next-question prediction for turnID.
func (s *Suggestions) Request(turnID string, cfg map[string]any, history []map[string]any) map[string]any {
	if raw, err := os.ReadFile(s.Path); err == nil {
		var cached map[string]any
		if json.Unmarshal(raw, &cached) == nil && cached["turn"] == turnID {
			return cached
		}
	}

	s.mu.Lock()
	if s.active == turnID {
		s.mu.Unlock()
		return map[string]any{"turn": turnID, "status": "pending", "text": ""}
	}
	if s.cancel != nil {
		s.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutS)
	s.cancel = cancel
	s.active = turnID
	s.mu.Unlock()

	pending := map[string]any{"turn": turnID, "status": "pending", "text": ""}
	if b, err := json.Marshal(pending); err == nil {
		_ = platform.AtomicWriteFile(s.Path, b, 0o600)
	}

	go func() {
		defer cancel()
		text := s.generate(ctx, cfg, history)
		res := map[string]any{"turn": turnID, "status": "ready", "text": text}
		if b, err := json.Marshal(res); err == nil {
			_ = platform.AtomicWriteFile(s.Path, b, 0o600)
		}
		s.mu.Lock()
		if s.active == turnID {
			s.active = ""
		}
		s.mu.Unlock()
		if s.Publish != nil {
			s.Publish(res)
		}
	}()
	return pending
}

func (s *Suggestions) generate(ctx context.Context, cfg map[string]any, history []map[string]any) string {
	var turns []string
	total := 0
	for i := len(history) - 1; i >= 0 && len(turns) < 8; i-- {
		e := history[i]
		typ, _ := e["type"].(string)
		if typ != "user" && typ != "assistant" {
			continue
		}
		txt, _ := e["text"].(string)
		txt = strings.TrimSpace(txt)
		if txt == "" {
			continue
		}
		if len(txt) > 3000 {
			txt = txt[:3000]
		}
		if total+len(txt) > 10000 {
			break
		}
		total += len(txt)
		turns = append([]string{fmt.Sprintf("[%s]: %s", strings.ToUpper(typ), txt)}, turns...)
	}
	if len(turns) == 0 {
		return ""
	}

	provName := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderResponses)
	prov, err := fhruntime.GetProvider(provName)
	if err != nil {
		return ""
	}
	defer prov.Close()

	subCfg := fhruntime.CloneMap(cfg)
	subCfg["reasoning_effort"] = "low"
	subCfg["max_output_tokens"] = 512
	subCfg["mid_turn_steering"] = "off"
	subCfg["stream"] = false

	ag := &fhruntime.Agent{
		Cfg:       subCfg,
		Meta:      map[string]any{"turn": 1},
		Prompt:    systemPrompt,
		Tools:     []map[string]any{},
		Items:     []json.RawMessage{prov.UserMessage([]map[string]any{{"type": "input_text", "text": strings.Join(turns, "\n\n")}})},
		Provider:  prov,
		UserAgent: "freehand/" + fhruntime.Version,
	}
	cred, err := fhruntime.ResolveCredentials(ctx, subCfg, auth.NewStore(""), auth.DefaultRegistry(), false)
	if err != nil {
		return ""
	}
	resp, err := prov.Send(ctx, ag, cred)
	if err != nil || resp.Refusal != nil {
		return ""
	}
	_, calls, reply := prov.Digest(resp, false)
	if len(calls) > 0 {
		return ""
	}
	reply = strings.TrimSpace(reply)
	if len(reply) > 160 || strings.Contains(reply, "\n") ||
		strings.HasPrefix(reply, "```") || strings.HasPrefix(reply, "#") ||
		strings.HasPrefix(reply, "- ") || strings.HasPrefix(reply, "<") {
		return ""
	}
	return reply
}
