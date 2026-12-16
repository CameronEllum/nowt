package runtime

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"freehand/internal/platform"
)

const traceHole = "<items>"

// TraceDir computes the external call-trace directory for a session root.
func TraceDir(sessionRoot string) string {
	abs, err := filepath.Abs(sessionRoot)
	if err != nil {
		abs = sessionRoot
	}
	parent := filepath.Dir(abs)
	if filepath.Base(parent) == "sessions" {
		return filepath.Join(platform.FreehandHome(), "trace", filepath.Base(abs))
	}
	return filepath.Join(parent, "."+filepath.Base(abs)+".trace")
}

// Trace records content-addressed deduplicated wire requests, responses, and transcript edits.
type Trace struct {
	Dir string

	mu           sync.Mutex
	seenBlobs    map[string]bool
	lastItemSHAs []string
	nextN        int
}

func NewTrace(dir string) *Trace {
	t := &Trace{
		Dir:       dir,
		seenBlobs: map[string]bool{},
		nextN:     1,
	}
	t.loadExisting()
	return t
}

func (t *Trace) blobsPath() string    { return filepath.Join(t.Dir, "blobs.jsonl") }
func (t *Trace) requestsPath() string { return filepath.Join(t.Dir, "requests.jsonl") }

func (t *Trace) loadExisting() {
	if raw, err := os.Open(t.blobsPath()); err == nil {
		sc := bufio.NewScanner(raw)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for sc.Scan() {
			var rec struct {
				H string `json:"h"`
			}
			if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.H != "" {
				t.seenBlobs[rec.H] = true
			}
		}
		_ = raw.Close()
	}
	if raw, err := os.Open(t.requestsPath()); err == nil {
		sc := bufio.NewScanner(raw)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for sc.Scan() {
			var rec map[string]any
			if json.Unmarshal(sc.Bytes(), &rec) == nil {
				if rec["kind"] == "request" {
					if n, ok := rec["n"].(float64); ok && int(n) >= t.nextN {
						t.nextN = int(n) + 1
					}
				}
			}
		}
		_ = raw.Close()
	}
}

func (t *Trace) putBlob(rawJSON json.RawMessage) string {
	// Compact without changing key order.
	var compact []byte
	var buf []byte
	buf = make([]byte, 0, len(rawJSON))
	_ = buf
	sum := sha256.Sum256(rawJSON)
	h := hex.EncodeToString(sum[:])
	if !t.seenBlobs[h] {
		t.seenBlobs[h] = true
		entry, _ := json.Marshal(struct {
			H string          `json:"h"`
			V json.RawMessage `json:"v"`
		}{H: h, V: rawJSON})
		t.appendLine(t.blobsPath(), entry)
	}
	_ = compact
	return h
}

func (t *Trace) appendLine(path string, line []byte) {
	_ = platform.EnsurePrivateDir(t.Dir)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// RecordRequest records an outgoing API request body, returning request index n.
func (t *Trace) RecordRequest(turn int, wireBody []byte, listKey string, itemList []json.RawMessage, cachePoints []int) int {
	t.mu.Lock()
	defer t.mu.Unlock()

	n := t.nextN
	t.nextN++

	wireSum := sha256.Sum256(wireBody)
	wireSHA := hex.EncodeToString(wireSum[:])

	var frameMap map[string]json.RawMessage
	frameSHA := ""
	if json.Unmarshal(wireBody, &frameMap) == nil {
		holeBytes, _ := json.Marshal(traceHole)
		frameMap[listKey] = holeBytes
		if frameBytes, err := json.Marshal(frameMap); err == nil {
			frameSHA = t.putBlob(frameBytes)
		}
	}

	itemSHAs := make([]string, len(itemList))
	for i, item := range itemList {
		itemSHAs[i] = t.putBlob(item)
	}
	keep := 0
	for keep < len(t.lastItemSHAs) && keep < len(itemSHAs) && t.lastItemSHAs[keep] == itemSHAs[keep] {
		keep++
	}
	add := itemSHAs[keep:]
	t.lastItemSHAs = itemSHAs

	rec := map[string]any{
		"n":     n,
		"kind":  "request",
		"ts":    float64(time.Now().UnixMilli()) / 1000.0,
		"turn":  turn,
		"frame": frameSHA,
		"key":   listKey,
		"keep":  keep,
		"add":   add,
		"items": len(itemSHAs),
		"sha":   wireSHA,
		"bytes": len(wireBody),
	}
	if len(cachePoints) > 0 {
		rec["cache_points"] = cachePoints
	}
	line, _ := json.Marshal(rec)
	t.appendLine(t.requestsPath(), line)
	return n
}

// RecordResponse records a response or error for request n.
func (t *Trace) RecordResponse(n int, ok bool, latencyS float64, extra map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := map[string]any{
		"n":         n,
		"kind":      "response",
		"ts":        float64(time.Now().UnixMilli()) / 1000.0,
		"ok":        ok,
		"latency_s": latencyS,
	}
	for k, v := range extra {
		rec[k] = v
	}
	line, _ := json.Marshal(rec)
	t.appendLine(t.requestsPath(), line)
}

// RecordEdit records a transcript edit (model, user, or compaction).
func (t *Trace) RecordEdit(turn int, when string, oldItems, newItems []json.RawMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	oldSet := map[string]bool{}
	oldHashes := make([]string, len(oldItems))
	for i, it := range oldItems {
		h := t.putBlob(it)
		oldHashes[i] = h
		oldSet[h] = true
	}
	newSet := map[string]bool{}
	newHashes := make([]string, len(newItems))
	for i, it := range newItems {
		h := t.putBlob(it)
		newHashes[i] = h
		newSet[h] = true
	}
	var removed, added []string
	for _, h := range oldHashes {
		if !newSet[h] {
			removed = append(removed, h)
		}
	}
	for _, h := range newHashes {
		if !oldSet[h] {
			added = append(added, h)
		}
	}
	rec := map[string]any{
		"kind":    "edit",
		"ts":      float64(time.Now().UnixMilli()) / 1000.0,
		"turn":    turn,
		"when":    when,
		"removed": removed,
		"added":   added,
		"after":   newHashes,
	}
	line, _ := json.Marshal(rec)
	t.appendLine(t.requestsPath(), line)
}

// RecordNote records a trace annotation (e.g. "summary", "refusal").
func (t *Trace) RecordNote(n *int, kind string, fields map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := map[string]any{
		"n":    n,
		"kind": kind,
		"ts":   float64(time.Now().UnixMilli()) / 1000.0,
	}
	for k, v := range fields {
		rec[k] = v
	}
	line, _ := json.Marshal(rec)
	t.appendLine(t.requestsPath(), line)
}

// TraceReader reads and verifies recorded requests from a trace directory.
type TraceReader struct {
	Dir      string
	Blobs    map[string]json.RawMessage
	Requests []map[string]any
}

func OpenTraceReader(dir string) (*TraceReader, error) {
	r := &TraceReader{
		Dir:   dir,
		Blobs: map[string]json.RawMessage{},
	}
	if f, err := os.Open(filepath.Join(dir, "blobs.jsonl")); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for sc.Scan() {
			var entry struct {
				H string          `json:"h"`
				V json.RawMessage `json:"v"`
			}
			if json.Unmarshal(sc.Bytes(), &entry) == nil && entry.H != "" {
				r.Blobs[entry.H] = entry.V
			}
		}
		_ = f.Close()
	} else {
		return nil, err
	}
	if f, err := os.Open(filepath.Join(dir, "requests.jsonl")); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for sc.Scan() {
			var rec map[string]any
			if json.Unmarshal(sc.Bytes(), &rec) == nil {
				r.Requests = append(r.Requests, rec)
			}
		}
		_ = f.Close()
	} else {
		return nil, err
	}
	return r, nil
}

// ReconstructRequest rebuilds the exact request object for request N.
func (r *TraceReader) ReconstructRequest(targetN int) (map[string]any, string, error) {
	var cur []string
	for _, rec := range r.Requests {
		if rec["kind"] != "request" {
			continue
		}
		keep := int(jsonFloat(rec["keep"]))
		if keep > len(cur) {
			return nil, "", fmt.Errorf("invalid keep=%d > %d", keep, len(cur))
		}
		next := make([]string, keep)
		copy(next, cur[:keep])
		if addRaw, ok := rec["add"].([]any); ok {
			for _, a := range addRaw {
				if s, ok := a.(string); ok {
					next = append(next, s)
				}
			}
		}
		cur = next
		if int(jsonFloat(rec["n"])) == targetN {
			frameHash, _ := rec["frame"].(string)
			frameRaw, ok := r.Blobs[frameHash]
			if !ok {
				return nil, "", fmt.Errorf("missing frame blob %s", frameHash)
			}
			var body map[string]any
			if err := json.Unmarshal(frameRaw, &body); err != nil {
				return nil, "", err
			}
			key, _ := rec["key"].(string)
			items := make([]any, len(cur))
			for i, h := range cur {
				blob, ok := r.Blobs[h]
				if !ok {
					return nil, "", fmt.Errorf("missing item blob %s", h)
				}
				var val any
				if err := json.Unmarshal(blob, &val); err != nil {
					return nil, "", err
				}
				items[i] = val
			}
			body[key] = items
			expectedSHA, _ := rec["sha"].(string)
			return body, expectedSHA, nil
		}
	}
	return nil, "", fmt.Errorf("request %d not found in trace", targetN)
}

func jsonFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}
