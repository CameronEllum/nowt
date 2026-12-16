package export

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"freehand/internal/platform"
	fhruntime "freehand/internal/runtime"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

var picRe = regexp.MustCompile(`^\d{4}\.(png|jpg|gif|webp)$`)

// Journal reads all JSONL records from <sessionDir>/log/journal.jsonl.
func Journal(sessDir string) []map[string]any {
	f, err := os.Open(filepath.Join(sessDir, "log", "journal.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil && m != nil {
			out = append(out, m)
		}
	}
	return out
}

// Timeline replays journal.jsonl into UI-ready chronological events, handling tool matching and rewind.
func Timeline(sessDir string) []map[string]any {
	raw := Journal(sessDir)
	var out []map[string]any
	var pendingTools []*map[string]any

	for _, ev := range raw {
		kind, _ := ev["kind"].(string)
		switch kind {
		case "user":
			if ev["context_only"] == true {
				txt, _ := ev["text"].(string)
				out = append(out, map[string]any{"kind": "shared", "text": txt, "ts": ev["ts"]})
				continue
			}
			out = append(out, map[string]any{
				"kind":   "user",
				"text":   ev["text"],
				"queued": ev["queued"] == true,
				"images": ev["images"],
				"ts":     ev["ts"],
			})
		case "assistant":
			out = append(out, map[string]any{"kind": "assistant", "text": ev["text"], "ts": ev["ts"]})
		case "reasoning":
			out = append(out, map[string]any{"kind": "reasoning", "text": ev["text"], "ts": ev["ts"]})
		case "tool_call":
			toolName, _ := ev["tool"].(string)
			entry := map[string]any{
				"kind": toolName,
				"args": ev["args"],
				"ts":   ev["ts"],
			}
			out = append(out, entry)
			ptr := &out[len(out)-1]
			pendingTools = append(pendingTools, ptr)
		case "tool_result":
			if len(pendingTools) > 0 {
				t := pendingTools[0]
				pendingTools = pendingTools[1:]
				(*t)["result"] = ev
			}
		case "transcript_edit":
			e := map[string]any{"kind": "edit"}
			for k, v := range ev {
				if k != "kind" {
					e[k] = v
				}
			}
			out = append(out, e)
		case "compaction", "compaction_failed":
			out = append(out, ev)
		case "changes":
			out = append(out, ev)
		case "interrupt":
			for _, t := range pendingTools {
				(*t)["stopped"] = true
			}
			pendingTools = nil
			out = append(out, ev)
		case "refusal":
			out = append(out, ev)
		case "turn_end":
			out = append(out, ev)
		case "finish":
			out = append(out, map[string]any{"kind": "finish", "summary": ev["summary"], "ts": ev["ts"]})
		case "rewind":
			users := int(jsonFloat(ev["users"]))
			// Trim back to before non-queued user message #users.
			seenUsers := 0
			cut := len(out)
			for i, item := range out {
				if item["kind"] == "user" && item["queued"] != true {
					if seenUsers == users {
						cut = i
						break
					}
					seenUsers++
				}
			}
			out = out[:cut]
			pendingTools = nil
		}
	}
	return out
}

func BashOutput(e map[string]any) string {
	res, _ := e["result"].(map[string]any)
	if res == nil {
		return ""
	}
	if p, _ := res["path"].(string); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			txt := string(raw)
			if nl := strings.IndexByte(txt, '\n'); nl >= 0 && strings.HasPrefix(txt, "$ ") {
				txt = txt[nl+1:]
			}
			return txt
		}
	}
	s, _ := res["output"].(string)
	return s
}

func StoredImages(dir string) []string {
	imgDir := filepath.Join(dir, "images")
	entries, err := os.ReadDir(imgDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && picRe.MatchString(entry.Name()) {
			names = append(names, filepath.Join(imgDir, entry.Name()))
		}
	}
	sort.Strings(names)
	return names
}

// StoreImage saves image bytes under <dir>/images/NNNN.<ext> atomically.
func StoreImage(dir string, data []byte) (string, error) {
	mime := fhruntime.ImageMIME(data)
	ext := "png"
	switch mime {
	case "image/jpeg":
		ext = "jpg"
	case "image/gif":
		ext = "gif"
	case "image/webp":
		ext = "webp"
	}
	imgDir := filepath.Join(dir, "images")
	if err := platform.EnsurePrivateDir(imgDir); err != nil {
		return "", err
	}
	existing := StoredImages(dir)
	nextIdx := len(existing) + 1
	for {
		name := fmt.Sprintf("%04d.%s", nextIdx, ext)
		p := filepath.Join(imgDir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, wErr := f.Write(data)
			_ = f.Close()
			return name, wErr
		}
		if !os.IsExist(err) {
			return "", err
		}
		nextIdx++
	}
}

// ExportMarkdown formats the session timeline as Markdown (60-line output cap).
func ExportMarkdown(sessDir string) string {
	var b strings.Builder
	b.WriteString("# Freehand Session " + filepath.Base(sessDir) + "\n\n")
	for _, ev := range Timeline(sessDir) {
		switch ev["kind"] {
		case "user":
			txt, _ := ev["text"].(string)
			fmt.Fprintf(&b, "## User\n\n%s\n\n", txt)
		case "assistant":
			txt, _ := ev["text"].(string)
			fmt.Fprintf(&b, "## Assistant\n\n%s\n\n", txt)
		case "bash", "shell":
			args, _ := ev["args"].(map[string]any)
			cmd, _ := args["command"].(string)
			out := BashOutput(ev)
			lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
			if len(lines) > 60 {
				lines = append(lines[:60], fmt.Sprintf("... (%d more lines)", len(lines)-60))
			}
			fmt.Fprintf(&b, "### Shell: `%s`\n\n```text\n%s\n```\n\n", cmd, strings.Join(lines, "\n"))
		}
	}
	return b.String()
}

// ExportHTML builds a self-contained HTML export of the session.
func ExportHTML(sessDir string) string {
	md := goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Strikethrough))
	renderMD := func(src string) string {
		var buf bytes.Buffer
		if err := md.Convert([]byte(src), &buf); err != nil {
			return "<pre>" + html.EscapeString(src) + "</pre>"
		}
		return buf.String()
	}

	var body strings.Builder
	stored := StoredImages(sessDir)
	imgIdx := 0

	for _, ev := range Timeline(sessDir) {
		switch ev["kind"] {
		case "user":
			txt, _ := ev["text"].(string)
			body.WriteString(`<section class="msg user"><div class="role">You</div><div class="content">`)
			body.WriteString(renderMD(txt))
			nImgs := int(jsonFloat(ev["images"]))
			for i := 0; i < nImgs && imgIdx < len(stored); i++ {
				p := stored[imgIdx]
				imgIdx++
				if info, err := os.Stat(p); err == nil && info.Size() <= 8*1024*1024 {
					if data, err := os.ReadFile(p); err == nil {
						if mime := fhruntime.ImageMIME(data); mime != "" {
							fmt.Fprintf(&body, `<img src="data:%s;base64,%s" alt="attachment">`, mime, base64.StdEncoding.EncodeToString(data))
						}
					}
				}
			}
			body.WriteString(`</div></section>`)
		case "assistant":
			txt, _ := ev["text"].(string)
			body.WriteString(`<section class="msg assistant"><div class="role">Assistant</div><div class="content">`)
			body.WriteString(renderMD(txt))
			body.WriteString(`</div></section>`)
		case "bash", "shell":
			args, _ := ev["args"].(map[string]any)
			cmd, _ := args["command"].(string)
			out := BashOutput(ev)
			lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
			if len(lines) > 400 {
				lines = append(lines[:400], fmt.Sprintf("... (%d more lines omitted)", len(lines)-400))
			}
			fmt.Fprintf(&body, `<details class="tool"><summary>$ %s</summary><pre>%s</pre></details>`,
				html.EscapeString(cmd), html.EscapeString(strings.Join(lines, "\n")))
		case "edit":
			fmt.Fprintf(&body, `<div class="note">%s</div>`, html.EscapeString(EditNote(ev)))
		case "compaction", "compaction_failed":
			fmt.Fprintf(&body, `<div class="note">%s</div>`, html.EscapeString(CompactionNote(ev)))
		}
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Freehand Session %s</title>
<style>
:root{color-scheme:light dark;--bg:#0f0f12;--fg:#f5f5f2;--card:#1a1a20;--muted:#9c9ca1;--border:#2d2d35}
@media(prefers-color-scheme:light){:root{--bg:#fafaf8;--fg:#111;--card:#f0f0ec;--muted:#666;--border:#dcdcd6}}
body{font-family:system-ui,-apple-system,sans-serif;background:var(--bg);color:var(--fg);max-width:860px;margin:2rem auto;padding:0 1rem;line-height:1.55}
.msg{border:1px solid var(--border);border-radius:10px;padding:1rem 1.25rem;margin:1rem 0;background:var(--card)}
.msg.user{border-left:4px solid #a48bff}
.role{font-size:.78rem;text-transform:uppercase;letter-spacing:.06em;color:var(--muted);margin-bottom:.4rem}
details.tool{border:1px solid var(--border);border-radius:8px;padding:.6rem .9rem;margin:.6rem 0}
details.tool summary{cursor:pointer;font-family:ui-monospace,monospace;font-size:.9rem}
pre{overflow-x:auto;padding:.75rem;border-radius:6px;background:rgba(128,128,128,.12);font-size:.85rem}
img{max-width:100%%;border-radius:8px;margin-top:.5rem}
.note{font-size:.85rem;color:var(--muted);border-top:1px dashed var(--border);padding:.5rem 0;margin:.75rem 0}
</style>
</head>
<body>
<h1>Freehand Session %s</h1>
%s
</body>
</html>`, html.EscapeString(filepath.Base(sessDir)), html.EscapeString(filepath.Base(sessDir)), body.String())
}

func EditNote(data map[string]any) string {
	before := int(jsonFloat(data["tokens_before"]))
	after := int(jsonFloat(data["tokens_after_est"]))
	if before > 0 && after >= 0 {
		pct := int(float64(after-before) * 100 / float64(before))
		return fmt.Sprintf("The model edited its own context · %s → ≈%s tokens (%+d%%)", formatK(before), formatK(after), pct)
	}
	return "Context edited"
}

func ViewedNote(viewed any) string {
	return "The model viewed an image in its context"
}

func CompactionNote(e map[string]any) string {
	if e["kind"] == "compaction_failed" {
		errMsg, _ := e["error"].(string)
		return "Context compaction failed: " + errMsg
	}
	before := int(jsonFloat(e["tokens_before"]))
	after := int(jsonFloat(e["estimated_tokens_after"]))
	return fmt.Sprintf("Context compacted · %s → ≈%s tokens", formatK(before), formatK(after))
}

func formatK(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fK", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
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
