package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"freehand/internal/platform"
)

const (
	ImageSchemePrefix = "freehand-image:"
	ImageBlobDir      = "image-blobs"
	ImageMaxBytes     = 20_000_000
)

var hex64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ImageMIME identifies PNG, JPEG, GIF, or WEBP purely from magic bytes.
func ImageMIME(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return "image/gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	default:
		return ""
	}
}

// ImageDimensions returns (width, height) for PNG, GIF, JPEG, or (0, 0) if unknown.
func ImageDimensions(data []byte) (int, int) {
	mime := ImageMIME(data)
	switch mime {
	case "image/png":
		if len(data) >= 24 {
			return int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24]))
		}
	case "image/gif":
		if len(data) >= 10 {
			return int(binary.LittleEndian.Uint16(data[6:8])), int(binary.LittleEndian.Uint16(data[8:10]))
		}
	case "image/jpeg":
		i := 2
		for i+9 < len(data) {
			if data[i] != 0xff {
				i++
				continue
			}
			marker := data[i+1]
			i += 2
			if marker == 0xd8 || marker == 0xd9 || (marker >= 0xd0 && marker <= 0xd7) {
				continue
			}
			if i+2 > len(data) {
				break
			}
			segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
			if segLen < 2 || i+segLen > len(data) {
				break
			}
			if marker == 0xc0 || marker == 0xc1 || marker == 0xc2 {
				if i+7 <= len(data) {
					h := int(binary.BigEndian.Uint16(data[i+3 : i+5]))
					w := int(binary.BigEndian.Uint16(data[i+5 : i+7]))
					return w, h
				}
			}
			i += segLen
		}
	}
	return 0, 0
}

func allowedImageRoots(sessionDir, workdir string) []string {
	var roots []string
	add := func(p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.EvalSymlinks(p); err == nil {
			roots = append(roots, abs)
		} else if abs, err := filepath.Abs(p); err == nil {
			roots = append(roots, abs)
		}
	}
	add(workdir)
	add(os.TempDir())
	if runtime.GOOS != "windows" {
		add("/tmp")
	}
	imgDir := filepath.Join(sessionDir, "images")
	if info, err := os.Lstat(imgDir); err == nil && info.Mode()&os.ModeSymlink == 0 {
		add(imgDir)
	}
	return roots
}

func isWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

func resolveLocalImageRef(rawRef, sessionDir, workdir string, maxBytes int) ([]byte, string, error) {
	if strings.ContainsRune(rawRef, 0) {
		return nil, "", fmt.Errorf("invalid image path")
	}
	ref := rawRef
	if strings.HasPrefix(strings.ToLower(ref), "file:") {
		u, err := url.Parse(ref)
		if err != nil || (u.Host != "" && u.Host != "localhost") {
			return nil, "", fmt.Errorf("unsupported file URL")
		}
		p, err := url.PathUnescape(u.Path)
		if err != nil {
			return nil, "", fmt.Errorf("invalid file URL path")
		}
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		ref = filepath.FromSlash(p)
	} else if strings.Contains(ref, "://") || strings.HasPrefix(ref, "data:") || strings.HasPrefix(ref, ImageSchemePrefix) {
		return nil, "", nil // Not a local path reference
	}

	p := ref
	if !filepath.IsAbs(p) {
		p = filepath.Join(workdir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, "", fmt.Errorf("image file not found: %s", rawRef)
	}
	roots := allowedImageRoots(sessionDir, workdir)
	allowed := false
	for _, r := range roots {
		if isWithinRoot(resolved, r) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, "", fmt.Errorf("image path outside allowed workspace/temp directories: %s", rawRef)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("not a regular image file: %s", rawRef)
	}
	if maxBytes <= 0 || maxBytes > ImageMaxBytes {
		maxBytes = ImageMaxBytes
	}
	if info.Size() > int64(maxBytes) {
		return nil, "", fmt.Errorf("image exceeds %d byte limit", maxBytes)
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, "", err
	}
	mime := ImageMIME(data)
	if mime == "" {
		return nil, "", fmt.Errorf("unsupported image format (expected PNG, JPEG, GIF, or WEBP)")
	}
	return data, mime, nil
}

// CaptureImages scans user messages in items for local image paths/file URLs, stores blobs under image-blobs/,
// and rewrites references to freehand-image:<sha256>. Returns (updatedItems, changed).
func CaptureImages(items []json.RawMessage, sessionDir, workdir string, maxBytes int) ([]json.RawMessage, bool) {
	blobRoot := filepath.Join(sessionDir, ImageBlobDir)
	out := make([]json.RawMessage, len(items))
	changed := false
	for i, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m["role"] != "user" {
			out[i] = raw
			continue
		}
		parts, ok := m["content"].([]any)
		if !ok {
			out[i] = raw
			continue
		}
		itemChanged := false
		for pi, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			newPart, mod := capturePart(pm, blobRoot, sessionDir, workdir, maxBytes)
			if mod {
				parts[pi] = newPart
				itemChanged = true
			}
		}
		if itemChanged {
			m["content"] = parts
			b, err := json.Marshal(m)
			if err == nil {
				out[i] = b
				changed = true
				continue
			}
		}
		out[i] = raw
	}
	return out, changed
}

func capturePart(pm map[string]any, blobRoot, sessionDir, workdir string, maxBytes int) (map[string]any, bool) {
	typ, _ := pm["type"].(string)
	if typ == "tool_result" {
		if inner, ok := pm["content"].([]any); ok {
			changed := false
			for idx, sub := range inner {
				if sm, ok := sub.(map[string]any); ok {
					ns, mod := capturePart(sm, blobRoot, sessionDir, workdir, maxBytes)
					if mod {
						inner[idx] = ns
						changed = true
					}
				}
			}
			if changed {
				pm["content"] = inner
				return pm, true
			}
		}
		return pm, false
	}

	var ref string
	switch typ {
	case "input_image":
		ref, _ = pm["image_url"].(string)
	case "image_url":
		if iu, ok := pm["image_url"].(map[string]any); ok {
			ref, _ = iu["url"].(string)
		} else if s, ok := pm["image_url"].(string); ok {
			ref = s
		}
	case "image":
		if src, ok := pm["source"].(map[string]any); ok {
			if src["type"] == "url" || src["type"] == "file" {
				ref, _ = src["url"].(string)
				if ref == "" {
					ref, _ = src["path"].(string)
				}
			}
		}
	default:
		return pm, false
	}
	if ref == "" || strings.HasPrefix(ref, "data:") || strings.HasPrefix(ref, ImageSchemePrefix) ||
		strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return pm, false
	}

	data, _, err := resolveLocalImageRef(ref, sessionDir, workdir, maxBytes)
	if err != nil {
		return map[string]any{"type": "input_text", "text": fmt.Sprintf("[harness] image not sent: %v", err)}, true
	}
	if len(data) == 0 {
		return pm, false
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	blobPath := filepath.Join(blobRoot, hexSum)
	if info, statErr := os.Lstat(blobPath); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return map[string]any{"type": "input_text", "text": "[harness] image not sent: blob is a symlink"}, true
		}
	} else {
		if writeErr := platform.AtomicWriteFile(blobPath, data, 0o600); writeErr != nil {
			return map[string]any{"type": "input_text", "text": fmt.Sprintf("[harness] image not sent: %v", writeErr)}, true
		}
	}
	schemeURL := ImageSchemePrefix + hexSum
	switch typ {
	case "input_image":
		pm["image_url"] = schemeURL
	case "image_url":
		if iu, ok := pm["image_url"].(map[string]any); ok {
			iu["url"] = schemeURL
		} else {
			pm["image_url"] = map[string]any{"url": schemeURL}
		}
	case "image":
		pm["source"] = map[string]any{"type": "url", "url": schemeURL}
	}
	return pm, true
}

// OutgoingImages expands freehand-image:<sha256> blobs into wire base64 image parts for providerName.
func OutgoingImages(items []json.RawMessage, sessionDir, providerName string) []json.RawMessage {
	blobRoot := filepath.Join(sessionDir, ImageBlobDir)
	out := make([]json.RawMessage, len(items))
	for i, raw := range items {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m["role"] != "user" {
			out[i] = raw
			continue
		}
		parts, ok := m["content"].([]any)
		if !ok {
			out[i] = raw
			continue
		}
		changed := false
		for pi, p := range parts {
			if pm, ok := p.(map[string]any); ok {
				np, mod := expandOutgoingPart(pm, blobRoot, providerName)
				if mod {
					parts[pi] = np
					changed = true
				}
			}
		}
		if changed {
			m["content"] = parts
			if b, err := json.Marshal(m); err == nil {
				out[i] = b
				continue
			}
		}
		out[i] = raw
	}
	return out
}

func expandOutgoingPart(pm map[string]any, blobRoot, providerName string) (map[string]any, bool) {
	typ, _ := pm["type"].(string)
	if typ == "tool_result" {
		if inner, ok := pm["content"].([]any); ok {
			changed := false
			for idx, sub := range inner {
				if sm, ok := sub.(map[string]any); ok {
					ns, mod := expandOutgoingPart(sm, blobRoot, providerName)
					if mod {
						inner[idx] = ns
						changed = true
					}
				}
			}
			if changed {
				pm["content"] = inner
				return pm, true
			}
		}
		return pm, false
	}

	var ref string
	var detail any
	var cacheCtrl any
	cacheCtrl = pm["cache_control"]

	switch typ {
	case "input_image":
		ref, _ = pm["image_url"].(string)
		detail = pm["detail"]
	case "image_url":
		if iu, ok := pm["image_url"].(map[string]any); ok {
			ref, _ = iu["url"].(string)
			detail = iu["detail"]
		}
	case "image":
		if src, ok := pm["source"].(map[string]any); ok {
			ref, _ = src["url"].(string)
		}
	}
	if !strings.HasPrefix(ref, ImageSchemePrefix) {
		return pm, false
	}
	hashHex := strings.TrimPrefix(ref, ImageSchemePrefix)
	if !hex64Re.MatchString(hashHex) {
		return map[string]any{"type": textTypeForProvider(providerName), "text": "[harness] image not sent: invalid image blob hash"}, true
	}
	blobPath := filepath.Join(blobRoot, hashHex)
	info, err := os.Lstat(blobPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return map[string]any{"type": textTypeForProvider(providerName), "text": "[harness] image not sent: blob missing"}, true
	}
	data, err := os.ReadFile(blobPath)
	if err != nil {
		return map[string]any{"type": textTypeForProvider(providerName), "text": "[harness] image not sent: unreadable blob"}, true
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != hashHex {
		return map[string]any{"type": textTypeForProvider(providerName), "text": "[harness] image not sent: blob checksum mismatch"}, true
	}
	mime := ImageMIME(data)
	if mime == "" {
		return map[string]any{"type": textTypeForProvider(providerName), "text": "[harness] image not sent: invalid image bytes"}, true
	}
	b64 := base64.StdEncoding.EncodeToString(data)
	dataURL := "data:" + mime + ";base64," + b64

	switch providerName {
	case "anthropic":
		res := map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mime,
				"data":       b64,
			},
		}
		if cacheCtrl != nil {
			res["cache_control"] = cacheCtrl
		}
		return res, true
	case "openai-chat", "copilot":
		iu := map[string]any{"url": dataURL}
		if detail != nil {
			iu["detail"] = detail
		}
		res := map[string]any{"type": "image_url", "image_url": iu}
		if cacheCtrl != nil {
			res["cache_control"] = cacheCtrl
		}
		return res, true
	default: // openai-responses
		res := map[string]any{"type": "input_image", "image_url": dataURL}
		if detail != nil {
			res["detail"] = detail
		}
		return res, true
	}
}

func textTypeForProvider(providerName string) string {
	if providerName == "openai-responses" {
		return "input_text"
	}
	return "text"
}
