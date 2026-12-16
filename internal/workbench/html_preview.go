package workbench

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var HTMLFiles = map[string]bool{
	".html": true, ".htm": true, ".xhtml": true,
}

// HTMLPreviews serves local HTML files on an isolated 127.0.0.1 ephemeral port so model-written scripts
// never share the Freehand Workbench origin.
type HTMLPreviews struct {
	mu     sync.Mutex
	srv    *http.Server
	port   int
	tokens map[string]string // token -> abs file path
}

func NewHTMLPreviews() *HTMLPreviews {
	return &HTMLPreviews{
		tokens: map[string]string{},
	}
}

func (h *HTMLPreviews) ensureStarted() (int, error) {
	if h.srv != nil {
		return h.port, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	h.port = ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("/", h.serve)
	h.srv = &http.Server{Handler: mux}
	go func() {
		_ = h.srv.Serve(ln)
	}()
	return h.port, nil
}

func (h *HTMLPreviews) URL(path string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	port, err := h.ensureStarted()
	if err != nil {
		return ""
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	tok := hex.EncodeToString(b[:])
	h.tokens[tok] = path
	return fmt.Sprintf("http://127.0.0.1:%d/%s/", port, tok)
}

func (h *HTMLPreviews) serve(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	tok, rest, _ := strings.Cut(trimmed, "/")
	h.mu.Lock()
	target, ok := h.tokens[tok]
	h.mu.Unlock()
	if !ok || target == "" {
		http.NotFound(w, r)
		return
	}
	fileToServe := target
	if rest != "" {
		baseDir := filepath.Dir(target)
		cand := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(rest)))
		rel, err := filepath.Rel(baseDir, cand)
		if err != nil || strings.HasPrefix(rel, "..") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		fileToServe = cand
	}
	data, err := os.ReadFile(fileToServe)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, filepath.Base(fileToServe), time.Time{}, strings.NewReader(string(data)))
}

func (h *HTMLPreviews) Close() {
	h.mu.Lock()
	srv := h.srv
	h.srv = nil
	h.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}
