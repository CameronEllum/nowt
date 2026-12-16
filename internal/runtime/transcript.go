package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ImageTokensEst     = 1500
	ViewLabelChars     = 400
	NoResultNote       = "[harness] this tool call has no result: the agent process stopped before it returned"
	InterruptedToolMsg = "[interrupted by the user before this finished]"
)

// ViewedImageInfo describes an image inserted via transcript edit.
type ViewedImageInfo struct {
	Label string `json:"label,omitempty"`
	Width int    `json:"width,omitempty"`
	Height int   `json:"height,omitempty"`
	KB    int    `json:"kb,omitempty"`
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ParseTranscriptItems accepts {"items": [...]} or a bare JSON array [...].
func ParseTranscriptItems(raw []byte) ([]json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("empty transcript")
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, err
		}
		for i, item := range arr {
			var obj map[string]any
			if err := json.Unmarshal(item, &obj); err != nil || obj == nil {
				return nil, fmt.Errorf("transcript item %d is not a JSON object", i)
			}
		}
		return arr, nil
	}
	var doc struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Items == nil {
		return nil, fmt.Errorf("transcript JSON missing 'items' array")
	}
	for i, item := range doc.Items {
		var obj map[string]any
		if err := json.Unmarshal(item, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("transcript item %d is not a JSON object", i)
		}
	}
	return doc.Items, nil
}

// MarshalTranscript wraps items into {"items": [...]}\n.
func MarshalTranscript(items []json.RawMessage) ([]byte, error) {
	if items == nil {
		items = []json.RawMessage{}
	}
	doc := struct {
		Items []json.RawMessage `json:"items"`
	}{Items: items}
	raw, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func EstimateItemTokens(item json.RawMessage) int {
	var m map[string]any
	if json.Unmarshal(item, &m) != nil {
		return (len(item) + 3) / 4
	}
	chars, imgs := countCharsAndImages(m)
	return (chars+3)/4 + imgs*ImageTokensEst
}

func EstimateItemsTokens(items []json.RawMessage) int {
	total := 0
	for _, it := range items {
		total += EstimateItemTokens(it)
	}
	return total
}

func countCharsAndImages(v any) (chars int, imgs int) {
	switch x := v.(type) {
	case string:
		return len(x), 0
	case []any:
		for _, el := range x {
			c, im := countCharsAndImages(el)
			chars += c
			imgs += im
		}
		return chars, imgs
	case map[string]any:
		typ, _ := x["type"].(string)
		if typ == "input_image" || typ == "image_url" || typ == "image" {
			return 0, 1
		}
		for k, val := range x {
			if k == "id" || k == "signature" || k == "encrypted_content" || k == "thought_signature" {
				continue
			}
			c, im := countCharsAndImages(val)
			chars += len(k) + c
			imgs += im
		}
		return chars, imgs
	default:
		return 4, 0
	}
}

func CountImages(items []json.RawMessage) int {
	total := 0
	for _, it := range items {
		var v any
		if json.Unmarshal(it, &v) == nil {
			_, im := countCharsAndImages(v)
			total += im
		}
	}
	return total
}

// DetectViewedImages checks if an edit only appended small user image-viewing messages.
func DetectViewedImages(oldItems, newItems []json.RawMessage, sessionDir string) []ViewedImageInfo {
	if len(newItems) <= len(oldItems) {
		return nil
	}
	for i := range oldItems {
		if string(oldItems[i]) != string(newItems[i]) {
			return nil
		}
	}
	added := newItems[len(oldItems):]
	var out []ViewedImageInfo
	labelChars := 0
	for _, raw := range added {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m["role"] != "user" {
			return nil
		}
		parts, ok := m["content"].([]any)
		if !ok {
			return nil
		}
		hasImg := false
		var curLabel string
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				return nil
			}
			typ, _ := pm["type"].(string)
			switch typ {
			case "input_text", "text":
				txt, _ := pm["text"].(string)
				labelChars += len(txt)
				curLabel = strings.TrimSpace(txt)
			case "input_image", "image_url", "image":
				hasImg = true
				w, h, kb := inspectImagePart(pm, sessionDir)
				out = append(out, ViewedImageInfo{Label: curLabel, Width: w, Height: h, KB: kb})
			default:
				return nil
			}
		}
		if !hasImg {
			return nil
		}
	}
	if labelChars > ViewLabelChars || len(out) == 0 {
		return nil
	}
	return out
}

func inspectImagePart(pm map[string]any, sessionDir string) (int, int, int) {
	var ref string
	switch pm["type"] {
	case "input_image":
		ref, _ = pm["image_url"].(string)
	case "image_url":
		if iu, ok := pm["image_url"].(map[string]any); ok {
			ref, _ = iu["url"].(string)
		}
	case "image":
		if src, ok := pm["source"].(map[string]any); ok {
			ref, _ = src["url"].(string)
		}
	}
	if strings.HasPrefix(ref, ImageSchemePrefix) {
		h := strings.TrimPrefix(ref, ImageSchemePrefix)
		if data, err := os.ReadFile(filepath.Join(sessionDir, ImageBlobDir, h)); err == nil {
			w, ht := ImageDimensions(data)
			return w, ht, (len(data) + 1023) / 1024
		}
	}
	return 0, 0, 0
}

var unpairedRegex = regexp.MustCompile("(?i)`tool_use` ids were found without `tool_result` blocks|No tool output found for function call|must be followed by tool messages responding to each|number of function response parts|not the same number of function calls and responses")

func ExtractUserItemText(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["role"] != "user" {
		return ""
	}
	switch c := m["content"].(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, p := range c {
			if pm, ok := p.(map[string]any); ok {
				if t, ok := pm["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}
