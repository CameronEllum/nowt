package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"nowt/internal/platform"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const (
	PasteCollapseLines = 5
	PasteCollapseChars = 400
	HistoryCap         = 200
	// PasteBurstWindow is how close two key messages must be to count as one paste. Only
	// Windows needs it: Bubble Tea reads that console as individual key records, so a pasted
	// newline arrives as a plain Enter. Unices get one bracketed-paste KeyMsg with Paste set.
	// It sits below the fastest keyboard auto-repeat (~33ms) so a held Enter is not a paste.
	PasteBurstWindow = 30 * time.Millisecond
)

var tokenPattern = regexp.MustCompile(`\[(Pasted text|Image) #(\d+)\]`)

type PlaceholderToken struct {
	Token string // e.g. "[Pasted text #1]" or "[Image #1]"
	Kind  string // "paste" | "image"
	Text  string
	Image []byte
	MIME  string
	Name  string
}

type CompletionItem struct {
	Label       string
	Description string
	Insert      string
}

type FileIndex struct {
	CWD   string
	Files []string
}

func LoadFileIndex(cwd string) *FileIndex {
	idx := &FileIndex{CWD: cwd}
	if cwd == "" {
		return idx
	}
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = cwd
	if out, err := cmd.Output(); err == nil {
		for _, item := range strings.Split(string(out), "\x00") {
			if item != "" {
				idx.Files = append(idx.Files, filepath.ToSlash(item))
				if len(idx.Files) >= 20000 {
					break
				}
			}
		}
		return idx
	}
	_ = filepath.WalkDir(cwd, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if (strings.HasPrefix(name, ".") && p != cwd) || name == "node_modules" || name == "__pycache__" || name == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(cwd, p)
		if err == nil {
			idx.Files = append(idx.Files, filepath.ToSlash(rel))
		}
		if len(idx.Files) >= 20000 {
			return filepath.SkipAll
		}
		return nil
	})
	return idx
}

// Match scores workspace paths across 5 tiers matching Nowt's @-completion:
// 1. exact basename prefix, 2. path prefix, 3. basename contains,
// 4. path contains, 5. ordered subsequence match.
func (fi *FileIndex) Match(query string, limit int) []CompletionItem {
	if fi == nil || len(fi.Files) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 12
	}
	q := strings.ToLower(strings.TrimPrefix(query, "./"))
	type scored struct {
		path  string
		tier  int
		extra int
	}
	var hits []scored
	for _, f := range fi.Files {
		low := strings.ToLower(f)
		base := strings.ToLower(filepath.Base(f))
		if q == "" {
			hits = append(hits, scored{path: f, tier: 1, extra: len(f)})
			continue
		}
		switch {
		case strings.HasPrefix(base, q):
			hits = append(hits, scored{path: f, tier: 1, extra: len(base)})
		case strings.HasPrefix(low, q):
			hits = append(hits, scored{path: f, tier: 2, extra: len(low)})
		case strings.Contains(base, q):
			hits = append(hits, scored{path: f, tier: 3, extra: len(base)})
		case strings.Contains(low, q):
			hits = append(hits, scored{path: f, tier: 4, extra: len(low)})
		case subseqMatch(low, q):
			hits = append(hits, scored{path: f, tier: 5, extra: len(low)})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].tier != hits[j].tier {
			return hits[i].tier < hits[j].tier
		}
		if hits[i].extra != hits[j].extra {
			return hits[i].extra < hits[j].extra
		}
		return hits[i].path < hits[j].path
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]CompletionItem, len(hits))
	for i, h := range hits {
		out[i] = CompletionItem{
			Label:  h.path,
			Insert: "@" + h.path + " ",
		}
	}
	return out
}

func subseqMatch(hay, needle string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	nr := []rune(needle)
	for _, r := range hay {
		if r == nr[ni] {
			ni++
			if ni == len(nr) {
				return true
			}
		}
	}
	return false
}

// matchSlashCompletions fuzzy-matches slash commands once a non-empty query follows '/'.
// Bare '/' returns nil so the composer does not pop open or shift up until matching begins.
func matchSlashCompletions(slash []CompletionItem, q string) []CompletionItem {
	if q == "" || len(slash) == 0 {
		return nil
	}
	type scored struct {
		item CompletionItem
		tier int
		nlen int
		idx  int
	}
	var hits []scored
	for idx, c := range slash {
		name := strings.TrimPrefix(strings.ToLower(c.Label), "/")
		var tier int
		switch {
		case strings.HasPrefix(name, q):
			tier = 1
		case strings.Contains(name, q):
			tier = 2
		case subseqMatch(name, q):
			tier = 3
		default:
			continue
		}
		hits = append(hits, scored{item: c, tier: tier, nlen: len(name), idx: idx})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].tier != hits[j].tier {
			return hits[i].tier < hits[j].tier
		}
		if hits[i].nlen != hits[j].nlen {
			return hits[i].nlen < hits[j].nlen
		}
		return hits[i].idx < hits[j].idx
	})
	out := make([]CompletionItem, len(hits))
	for i, h := range hits {
		out[i] = h.item
	}
	return out
}

// ProjectHistory persists recent non-secret input lines per workspace under NowtHome.
type ProjectHistory struct {
	Path    string
	Entries []string
	Cursor  int
	Draft   string
}

func LoadProjectHistory(cwd string) *ProjectHistory {
	key := "global"
	if cwd != "" {
		abs, err := filepath.Abs(cwd)
		if err == nil {
			cwd = abs
		}
		key = strings.ReplaceAll(strings.ReplaceAll(cwd, ":", "_"), string(filepath.Separator), "_")
		if len(key) > 80 {
			key = key[len(key)-80:]
		}
	}
	p := filepath.Join(platform.NowtHome(), "history", key+".json")
	h := &ProjectHistory{Path: p}
	if raw, err := os.ReadFile(p); err == nil {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			h.Entries = list
		}
	}
	h.Cursor = len(h.Entries)
	return h
}

func (h *ProjectHistory) Push(entry string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return
	}
	if len(h.Entries) > 0 && h.Entries[len(h.Entries)-1] == entry {
		h.Cursor = len(h.Entries)
		return
	}
	h.Entries = append(h.Entries, entry)
	if len(h.Entries) > HistoryCap {
		h.Entries = h.Entries[len(h.Entries)-HistoryCap:]
	}
	h.Cursor = len(h.Entries)
	_ = os.MkdirAll(filepath.Dir(h.Path), 0o700)
	b, _ := json.Marshal(h.Entries)
	_ = platform.AtomicWriteFile(h.Path, b, 0o600)
}

func (h *ProjectHistory) Prev(current string) (string, bool) {
	if len(h.Entries) == 0 || h.Cursor <= 0 {
		return "", false
	}
	if h.Cursor == len(h.Entries) {
		h.Draft = current
	}
	h.Cursor--
	return h.Entries[h.Cursor], true
}

func (h *ProjectHistory) Next() (string, bool) {
	if h.Cursor >= len(h.Entries) {
		return "", false
	}
	h.Cursor++
	if h.Cursor == len(h.Entries) {
		return h.Draft, true
	}
	return h.Entries[h.Cursor], true
}

func (h *ProjectHistory) ResetCursor() {
	h.Cursor = len(h.Entries)
	h.Draft = ""
}

// InputModel is the TUI prompt composer supporting atomic paste/image tokens,
// !/!! shell-escape styling, @ fuzzy file completion, / completion, Vi/Emacs modes,
// and Ctrl-R history search.
type MetaSpan struct {
	Action string
	Start  int
	End    int
}

const (
	UndoCap         = 100
	UndoGroupWindow = 400 * time.Millisecond
)

// editSnapshot captures composer state for one undo/redo step.
type editSnapshot struct {
	Runes       []rune
	Pos         int
	Tokens      map[string]PlaceholderToken
	NextPasteID int
	NextImageID int
}

type InputModel struct {
	Runes       []rune
	Pos         int
	Tokens      map[string]PlaceholderToken
	NextPasteID int
	NextImageID int
	ViEnabled    bool
	ViMode       string // "insert" | "normal"
	ShellMode    bool
	MaxTextWidth int
	History      *ProjectHistory
	undo            []editSnapshot
	redo            []editSnapshot
	lastEditAt      time.Time
	lastEditWasType bool

	// Popups (completion or Ctrl-R history search)
	Completions  []CompletionItem
	CompIdx      int
	CompKind     string // "" | "slash" | "file"
	LastMetaRowOffset int
	LastMetaSpans     []MetaSpan
	LastBodyRows      []composerRowRef
	LastBodyRowOffset int
	CompStartPos int    // rune index where @ or / token begins

	HistSearchActive bool
	HistSearchQuery  string
	HistSearchHits   []string
	HistSearchIdx    int

	// Composer-local text selection (rune offsets; -1 = no selection).
	SelAnchor int
	SelFocus  int
}

func NewInputModel(cwd string, vi bool) *InputModel {
	mode := "insert"
	return &InputModel{
		Tokens:      map[string]PlaceholderToken{},
		NextPasteID: 1,
		NextImageID: 1,
		ViEnabled:   vi,
		ViMode:      mode,
		History:     LoadProjectHistory(cwd),
		SelAnchor:   -1,
		SelFocus:    -1,
	}
}

func (m *InputModel) Value() string {
	return string(m.Runes)
}

func (m *InputModel) SetValue(s string) {
	m.pushUndo(false)
	m.Runes = []rune(s)
	m.Pos = len(m.Runes)
	m.Completions = nil
	m.CompKind = ""
	m.ClearSelection()
}

func (m *InputModel) Clear() {
	m.Runes = nil
	m.Pos = 0
	m.Tokens = map[string]PlaceholderToken{}
	m.Completions = nil
	m.CompKind = ""
	m.ViMode = "insert"
	if m.History != nil {
		m.History.ResetCursor()
	}
	m.undo = nil
	m.redo = nil
	m.lastEditAt = time.Time{}
	m.lastEditWasType = false
	m.ClearSelection()
}

func (m *InputModel) snapshot() editSnapshot {
	toks := make(map[string]PlaceholderToken, len(m.Tokens))
	for k, v := range m.Tokens {
		toks[k] = v
	}
	return editSnapshot{
		Runes:       append([]rune(nil), m.Runes...),
		Pos:         m.Pos,
		Tokens:      toks,
		NextPasteID: m.NextPasteID,
		NextImageID: m.NextImageID,
	}
}

// pushUndo records the pre-edit composer state. Consecutive plain typing within
// UndoGroupWindow collapses into a single undo step; any other edit starts a new one.
func (m *InputModel) pushUndo(typing bool) {
	now := time.Now()
	if typing && m.lastEditWasType && len(m.undo) > 0 && now.Sub(m.lastEditAt) < UndoGroupWindow {
		m.lastEditAt = now
		m.redo = nil
		return
	}
	m.undo = append(m.undo, m.snapshot())
	if len(m.undo) > UndoCap {
		m.undo = m.undo[len(m.undo)-UndoCap:]
	}
	m.redo = nil
	m.lastEditAt = now
	m.lastEditWasType = typing
}

func (m *InputModel) restoreSnapshot(s editSnapshot) {
	m.Runes = append([]rune(nil), s.Runes...)
	m.Pos = s.Pos
	toks := make(map[string]PlaceholderToken, len(s.Tokens))
	for k, v := range s.Tokens {
		toks[k] = v
	}
	m.Tokens = toks
	m.NextPasteID = s.NextPasteID
	m.NextImageID = s.NextImageID
	m.Completions = nil
	m.CompKind = ""
	m.CompIdx = 0
	m.lastEditWasType = false
}

// Undo restores the composer to its state before the last edit step.
func (m *InputModel) Undo() bool {
	if len(m.undo) == 0 {
		return false
	}
	cur := m.snapshot()
	prev := m.undo[len(m.undo)-1]
	m.undo = m.undo[:len(m.undo)-1]
	m.redo = append(m.redo, cur)
	if len(m.redo) > UndoCap {
		m.redo = m.redo[len(m.redo)-UndoCap:]
	}
	m.restoreSnapshot(prev)
	return true
}

// Redo reapplies the most recently undone composer edit step.
func (m *InputModel) Redo() bool {
	if len(m.redo) == 0 {
		return false
	}
	cur := m.snapshot()
	next := m.redo[len(m.redo)-1]
	m.redo = m.redo[:len(m.redo)-1]
	m.undo = append(m.undo, cur)
	if len(m.undo) > UndoCap {
		m.undo = m.undo[len(m.undo)-UndoCap:]
	}
	m.restoreSnapshot(next)
	return true
}

func (m *InputModel) IsShellInput() bool {
	for _, r := range m.Runes {
		if unicode.IsSpace(r) {
			continue
		}
		return r == '!'
	}
	return false
}

// InsertText inserts typed or pasted text, collapsing large multi-line/long pastes
// into atomic [Pasted text #N] tokens matching Nowt behavior.
func (m *InputModel) InsertText(s string, fromPaste bool) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return ""
	}
	if fromPaste {
		lines := strings.Count(s, "\n") + 1
		if lines > PasteCollapseLines || len([]rune(s)) > PasteCollapseChars {
			tok := fmt.Sprintf("[Pasted text #%d]", m.NextPasteID)
		m.pushUndo(false)
			m.NextPasteID++
			m.Tokens[tok] = PlaceholderToken{
				Token: tok,
				Kind:  "paste",
				Text:  s,
			}
			m.insertRunes([]rune(tok))
			return tok
		}
	}
	ins := []rune(s)
	m.pushUndo(len(ins) == 1 && ins[0] != '\n')
	m.insertRunes(ins)
	return ""
}

// ImageCount reports how many image tokens the composer currently holds.
func (m *InputModel) ImageCount() int {
	n := 0
	for _, info := range m.Tokens {
		if info.Kind == "image" {
			n++
		}
	}
	return n
}

// AddImage attaches an image as an atomic [Image #N] token. It returns the token text
// and true when a new token was created; false means the same bytes were already
// attached, so mashing Ctrl-V cannot pile up duplicates.
func (m *InputModel) AddImage(data []byte, mime, name string) (string, bool) {
	for _, info := range m.Tokens {
		if info.Kind == "image" && bytes.Equal(info.Image, data) {
			return info.Token, false
		}
	}
	m.pushUndo(false)
	tok := fmt.Sprintf("[Image #%d]", m.NextImageID)
	m.NextImageID++
	if name == "" {
		name = fmt.Sprintf("clipboard-%d", m.NextImageID-1)
	}
	m.Tokens[tok] = PlaceholderToken{
		Token: tok,
		Kind:  "image",
		Image: data,
		MIME:  mime,
		Name:  name,
	}
	m.insertRunes([]rune(tok + " "))
	return tok, true
}

func (m *InputModel) insertRunes(ins []rune) {
	// Never insert inside the middle of a token: snap out first.
	m.ClearSelection()
	m.snapOutOfToken(true)
	next := make([]rune, 0, len(m.Runes)+len(ins))
	next = append(next, m.Runes[:m.Pos]...)
	next = append(next, ins...)
	next = append(next, m.Runes[m.Pos:]...)
	m.Runes = next
	m.Pos += len(ins)
}

func (m *InputModel) tokenBounds() [][2]int {
	if len(m.Tokens) == 0 {
		return nil
	}
	s := string(m.Runes)
	locs := tokenPattern.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return nil
	}
	var out [][2]int
	byteToRune := map[int]int{0: 0}
	rIdx := 0
	for bIdx := range s {
		byteToRune[bIdx] = rIdx
		rIdx++
	}
	byteToRune[len(s)] = rIdx
	for _, loc := range locs {
		tok := s[loc[0]:loc[1]]
		if _, exists := m.Tokens[tok]; !exists {
			continue
		}
		out = append(out, [2]int{byteToRune[loc[0]], byteToRune[loc[1]]})
	}
	return out
}

func (m *InputModel) snapOutOfToken(forward bool) {
	for _, b := range m.tokenBounds() {
		if m.Pos > b[0] && m.Pos < b[1] {
			if forward {
				m.Pos = b[1]
			} else {
				m.Pos = b[0]
			}
			return
		}
	}
}

func (m *InputModel) MoveLeft() {
	if m.Pos <= 0 {
		return
	}
	for _, b := range m.tokenBounds() {
		if m.Pos == b[1] || (m.Pos > b[0] && m.Pos < b[1]) {
			m.Pos = b[0]
			return
		}
	}
	m.Pos--
}

func (m *InputModel) MoveRight() {
	if m.Pos >= len(m.Runes) {
		return
	}
	for _, b := range m.tokenBounds() {
		if m.Pos == b[0] || (m.Pos > b[0] && m.Pos < b[1]) {
			m.Pos = b[1]
			return
		}
	}
	m.Pos++
}

func (m *InputModel) Home() {
	for i := m.Pos - 1; i >= 0; i-- {
		if m.Runes[i] == '\n' {
			m.Pos = i + 1
			return
		}
	}
	m.Pos = 0
}

func (m *InputModel) End() {
	for i := m.Pos; i < len(m.Runes); i++ {
		if m.Runes[i] == '\n' {
			m.Pos = i
			return
		}
	}
	m.Pos = len(m.Runes)
}

func (m *InputModel) MoveWordLeft() {
	for m.Pos > 0 && unicode.IsSpace(m.Runes[m.Pos-1]) {
		m.MoveLeft()
	}
	for m.Pos > 0 && !unicode.IsSpace(m.Runes[m.Pos-1]) {
		m.MoveLeft()
	}
}

func (m *InputModel) MoveWordRight() {
	for m.Pos < len(m.Runes) && !unicode.IsSpace(m.Runes[m.Pos]) {
		m.MoveRight()
	}
	for m.Pos < len(m.Runes) && unicode.IsSpace(m.Runes[m.Pos]) {
		m.MoveRight()
	}
}

func (m *InputModel) KillToStart() {
	start := 0
	for i := m.Pos - 1; i >= 0; i-- {
		if m.Runes[i] == '\n' {
			start = i + 1
			break
		}
	}
	if start == m.Pos {
		return
	}
	m.pushUndo(false)
	m.Runes = append(m.Runes[:start], m.Runes[m.Pos:]...)
	m.Pos = start
}

func (m *InputModel) KillToEnd() {
	end := len(m.Runes)
	for i := m.Pos; i < len(m.Runes); i++ {
		if m.Runes[i] == '\n' {
			end = i
			break
		}
	}
	if end == m.Pos {
		return
	}
	m.pushUndo(false)
	m.Runes = append(m.Runes[:m.Pos], m.Runes[end:]...)
}

func (m *InputModel) BackspaceWord() {
	if m.Pos <= 0 {
		return
	}
	m.pushUndo(false)
	end := m.Pos
	m.MoveWordLeft()
	m.Runes = append(m.Runes[:m.Pos], m.Runes[end:]...)
}

// Backspace deletes atomically when the cursor sits at or inside a placeholder token.
func (m *InputModel) Backspace() {
	if m.Pos <= 0 {
		return
	}
	m.pushUndo(false)
	for _, b := range m.tokenBounds() {
		if m.Pos == b[1] || (m.Pos > b[0] && m.Pos <= b[1]) {
			tok := string(m.Runes[b[0]:b[1]])
			delete(m.Tokens, tok)
			m.Runes = append(m.Runes[:b[0]], m.Runes[b[1]:]...)
			m.Pos = b[0]
			return
		}
	}
	m.Runes = append(m.Runes[:m.Pos-1], m.Runes[m.Pos:]...)
	m.Pos--
}

// DeleteForward deletes atomically when the cursor sits before a placeholder token.
func (m *InputModel) DeleteForward() {
	if m.Pos >= len(m.Runes) {
		return
	}
	m.pushUndo(false)
	for _, b := range m.tokenBounds() {
		if m.Pos == b[0] || (m.Pos >= b[0] && m.Pos < b[1]) {
			tok := string(m.Runes[b[0]:b[1]])
			delete(m.Tokens, tok)
			m.Runes = append(m.Runes[:b[0]], m.Runes[b[1]:]...)
			m.Pos = b[0]
			return
		}
	}
	m.Runes = append(m.Runes[:m.Pos], m.Runes[m.Pos+1:]...)
}

// Expand converts composer text + atomic tokens into final text & image attachments.
func (m *InputModel) Expand() (string, []PlaceholderToken) {
	raw := m.Value()
	var imgs []PlaceholderToken
	usedPastes := map[string]string{}
	for tok, info := range m.Tokens {
		if info.Kind == "image" {
			if strings.Contains(raw, tok) {
				imgs = append(imgs, info)
			}
		} else if info.Kind == "paste" {
			usedPastes[tok] = info.Text
		}
	}
	out := tokenPattern.ReplaceAllStringFunc(raw, func(match string) string {
		if replacement, ok := usedPastes[match]; ok {
			return replacement
		}
		if info, ok := m.Tokens[match]; ok && info.Kind == "image" {
			return ""
		}
		return match
	})
	return strings.TrimSpace(out), imgs
}

// NeedsSlashCompletions reports whether the cursor is in a leading /command line (for completion or argument help).
func (m *InputModel) NeedsSlashCompletions() bool {
	if m.HistSearchActive || m.Pos <= 0 || m.Runes[0] != '/' {
		return false
	}
	for i := 1; i < m.Pos; i++ {
		if m.Runes[i] == '\n' {
			return false
		}
	}
	return true
}

// RefreshCompletions updates @-file, /-command completion, or /-command argument help for the current cursor.
func (m *InputModel) RefreshCompletions(files *FileIndex, slash []CompletionItem) {
	if m.HistSearchActive {
		m.Completions = nil
		m.CompKind = ""
		return
	}
	// Check leading slash command (no newline before Pos).
	if m.NeedsSlashCompletions() {
		spaceIdx := -1
		for i := 1; i < m.Pos; i++ {
			if m.Runes[i] == ' ' || m.Runes[i] == '\t' {
				spaceIdx = i
				break
			}
		}
		if spaceIdx < 0 {
			q := strings.ToLower(string(m.Runes[1:m.Pos]))
			m.Completions = matchSlashCompletions(slash, q)
			m.CompKind = "slash"
			m.CompStartPos = 0
			if m.CompIdx >= len(m.Completions) {
				m.CompIdx = 0
			}
			return
		}
	}
	// Check @mention token ending at Pos.
	atIdx := -1
	for i := m.Pos - 1; i >= 0; i-- {
		r := m.Runes[i]
		if r == '@' {
			if i == 0 || unicode.IsSpace(m.Runes[i-1]) {
				atIdx = i
			}
			break
		}
		if unicode.IsSpace(r) {
			break
		}
	}
	if atIdx >= 0 && files != nil {
		q := string(m.Runes[atIdx+1 : m.Pos])
		m.Completions = files.Match(q, 10)
		m.CompKind = "file"
		m.CompStartPos = atIdx
		if m.CompIdx >= len(m.Completions) {
			m.CompIdx = 0
		}
		return
	}
	// Keep the active slash command's help text visible while typing arguments after "/cmd ".
	if m.NeedsSlashCompletions() && len(slash) > 0 {
		spaceIdx := -1
		for i := 1; i < m.Pos; i++ {
			if m.Runes[i] == ' ' || m.Runes[i] == '\t' {
				spaceIdx = i
				break
			}
		}
		if spaceIdx > 1 {
			cmd := strings.ToLower(string(m.Runes[1:spaceIdx]))
			for _, c := range slash {
				if strings.TrimPrefix(strings.ToLower(c.Label), "/") == cmd {
					m.Completions = []CompletionItem{c}
					m.CompKind = "slash-hint"
					m.CompStartPos = 0
					m.CompIdx = 0
					return
				}
			}
		}
	}
	m.Completions = nil
	m.CompKind = ""
	m.CompIdx = 0
}

func (m *InputModel) AcceptCompletion() bool {
	if len(m.Completions) == 0 || m.CompIdx < 0 || m.CompIdx >= len(m.Completions) {
		return false
	}
	item := m.Completions[m.CompIdx]
	ins := []rune(item.Insert)
	if item.Insert == "" {
		ins = []rune(item.Label + " ")
	}
	m.pushUndo(false)
	next := make([]rune, 0, len(m.Runes)+len(ins))
	next = append(next, m.Runes[:m.CompStartPos]...)
	next = append(next, ins...)
	next = append(next, m.Runes[m.Pos:]...)
	m.Runes = next
	m.Pos = m.CompStartPos + len(ins)
	m.Completions = nil
	m.CompKind = ""
	m.CompIdx = 0
	return true
}

func (m *InputModel) UpdateHistorySearch() {
	if m.History == nil {
		return
	}
	q := strings.ToLower(m.HistSearchQuery)
	var hits []string
	seen := map[string]bool{}
	for i := len(m.History.Entries) - 1; i >= 0; i-- {
		e := m.History.Entries[i]
		if seen[e] {
			continue
		}
		if q == "" || strings.Contains(strings.ToLower(e), q) {
			seen[e] = true
			hits = append(hits, e)
		}
	}
	m.HistSearchHits = hits
	if m.HistSearchIdx >= len(hits) {
		m.HistSearchIdx = 0
	}
}

// ComposerMeta carries the styled attributes shown below the composer prompt.
type ComposerMeta struct {
	Mode     string
	Model    string
	Provider string
	Effort   string
	Extra    string
}

func (cm ComposerMeta) Empty() bool {
	return cm.Mode == "" && cm.Model == "" && cm.Provider == "" && cm.Effort == "" && cm.Extra == ""
}

// RenderLines renders the composer card with a right-hand accent bar and completion popup.
func (m *InputModel) RenderLines(width int, p Palette, placeholder string, focused bool) []string {
	return m.RenderLinesWithMeta(width, p, placeholder, focused, ComposerMeta{})
}

// composerRowRef records where one rendered composer body row sits in the composer's
// text: the column where text begins (after the left bar/padding/prompt glyph) and the
// rune range [start,end) it shows.
type composerRowRef struct {
	textCol int
	start   int
	end     int
}

// RenderLinesWithMeta renders the composer card with a blank spacer row and styled model attributes underneath.
func (m *InputModel) RenderLinesWithMeta(width int, p Palette, placeholder string, focused bool, meta ComposerMeta) []string {
	if width < 20 {
		width = 20
	}
	m.LastBodyRows = m.LastBodyRows[:0]
	m.LastBodyRowOffset = -1
	isShell := m.IsShellInput()
	barCol := p.Code
	promptCol := p.Accent
	promptGlyph := ""
	if isShell {
		barCol = p.Shell
		promptCol = p.Shell
		promptGlyph = "! "
	} else if meta.Mode == "Plan" {
		barCol = p.Warn
	}
	if m.ViEnabled && m.ViMode == "normal" {
		promptGlyph = ": "
	}

	bandBG := lipgloss.Color(p.Band)
	bandStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
	dimBandStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Dim))
	glyphStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(promptCol)).Bold(true)
	tokStyle := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Code)).Bold(true)
	cursorStyle := lipgloss.NewStyle().Background(lipgloss.Color(p.Text)).Foreground(bandBG)
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color(p.Accent)).Foreground(bandBG)
	lhsBar := lipgloss.NewStyle().Foreground(lipgloss.Color(barCol)).Render("┃")

	cardW := width - 2
	if cardW < 16 {
		cardW = width
	}
	leftMargin := ""
	if width-cardW >= 2 {
		leftMargin = " "
	}
	innerTotal := cardW - 1 // reserve 1 cell for lhsBar
	contentW := innerTotal - 4
	if contentW < 10 {
		contentW = 10
	}
	textContentW := contentW
	if m.MaxTextWidth > 0 && m.MaxTextWidth-5 < textContentW {
		textContentW = maxInt(10, m.MaxTextWidth-5)
	}
	ruleRow := leftMargin + StyleFG(p.Rule).Render(strings.Repeat("─", cardW))
	topRow := leftMargin + lhsBar + bandStyle.Render(strings.Repeat(" ", innerTotal))
	spacerRow := leftMargin + lhsBar + bandStyle.Render(strings.Repeat(" ", innerTotal))
	botBar := lipgloss.NewStyle().Foreground(lipgloss.Color(barCol)).Render("╹")
	botRow := leftMargin + botBar + lipgloss.NewStyle().Foreground(bandBG).Render(strings.Repeat("▀", innerTotal))

	renderCardRow := func(prefixStyled string, prefixW int, contentStyled string) string {
		used := 2 + prefixW + xansi.StringWidth(contentStyled)
		fill := innerTotal - used
		if fill < 0 {
			fill = 0
		}
		return leftMargin + lhsBar + bandStyle.Render("  ") + prefixStyled + contentStyled + bandStyle.Render(strings.Repeat(" ", fill))
	}

	var body []string
	if m.HistSearchActive {
		hit := ""
		if m.HistSearchIdx >= 0 && m.HistSearchIdx < len(m.HistSearchHits) {
			hit = m.HistSearchHits[m.HistSearchIdx]
		}
		label := "(reverse-i-search) `" + m.HistSearchQuery + "`: "
		lblStyled := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Accent)).Bold(true).Render(label)
		body = append(body, renderCardRow(lblStyled, xansi.StringWidth(label), bandStyle.Render(truncateLabel(hit, maxInt(8, contentW-xansi.StringWidth(label))))))
	} else if len(m.Runes) == 0 {
		pref := ""
		prefW := 0
		if promptGlyph != "" {
			pref = glyphStyle.Render(promptGlyph)
			prefW = xansi.StringWidth(promptGlyph)
		}
		ph := truncateLabel(placeholder, maxInt(8, textContentW-prefW-1))
		var line strings.Builder
		if focused {
			line.WriteString(cursorStyle.Render(" "))
		}
		line.WriteString(dimBandStyle.Render(ph))
		body = append(body, renderCardRow(pref, prefW, line.String()))
	} else {
		rawLines := strings.Split(string(m.Runes), "\n")
		runeOffset := 0
		prefW := xansi.StringWidth(promptGlyph)
		availW := maxInt(8, textContentW-prefW)
		selA, selB, selOn := 0, 0, false
		if a, b, ok := m.selectionRange(); ok {
			selA, selB, selOn = a, b, true
		}
		for li, raw := range rawLines {
			pref := ""
			if li == 0 && promptGlyph != "" {
				pref = glyphStyle.Render(promptGlyph)
			} else if prefW > 0 {
				pref = bandStyle.Render(strings.Repeat(" ", prefW))
			}
			lineRunes := []rune(raw)
			wrapped, ranges := wrapComposerLine(lineRunes, runeOffset, m.Pos, availW, focused, bandStyle, tokStyle, m.Tokens, cursorStyle, selStyle, selA, selB)
			for wi, wl := range wrapped {
				rowPref := pref
				if wi > 0 && prefW > 0 {
					rowPref = bandStyle.Render(strings.Repeat(" ", prefW))
				}
				_ = selOn
				textCol := len(leftMargin) + 1 + 2 + prefW // leftMargin + bar + "  " + prompt glyph
				body = append(body, renderCardRow(rowPref, prefW, wl))
				if wi < len(ranges) {
					m.LastBodyRows = append(m.LastBodyRows, composerRowRef{textCol: textCol, start: ranges[wi].start, end: ranges[wi].end})
				}
			}
			runeOffset += len(lineRunes) + 1
		}
	}

	var out []string
	if len(m.Completions) > 0 {
		maxShow := 8
		if len(m.Completions) < maxShow {
			maxShow = len(m.Completions)
		}
		start := 0
		if m.CompIdx >= maxShow {
			start = m.CompIdx - maxShow + 1
		}
		end := start + maxShow
		if end > len(m.Completions) {
			end = len(m.Completions)
		}
		maxLbl := 0
		for i := start; i < end; i++ {
			if lw := xansi.StringWidth(m.Completions[i].Label); lw > maxLbl {
				maxLbl = lw
			}
		}
		if maxLbl > 24 {
			maxLbl = 24
		}
		for i := start; i < end; i++ {
			c := m.Completions[i]
			mark := "  "
			padded := c.Label
			if pad := maxLbl - xansi.StringWidth(padded); pad > 0 {
				padded += strings.Repeat(" ", pad)
			}
			lbl := StyleFG(p.Text).Render(padded)
			if i == m.CompIdx {
				if m.CompKind != "slash-hint" {
					mark = StyleFGBold(p.Accent).Render("▸ ")
				}
				lbl = StyleFGBold(p.Accent).Render(padded)
			}
			desc := ""
			if c.Description != "" {
				descW := width - maxLbl - 8
				if descW < 12 {
					descW = 12
				}
				desc = "  " + StyleFG(p.Dim).Render(truncateLabel(c.Description, descW))
			}
			out = append(out, "  "+mark+lbl+desc)
		}
	}

	out = append(out, ruleRow, topRow)
	m.LastBodyRowOffset = len(out)
	out = append(out, body...)
	m.LastMetaRowOffset = -1
	m.LastMetaSpans = nil
	if !meta.Empty() {
		out = append(out, spacerRow)
		prefixW := len(leftMargin) + 1 + 2 // leftMargin + "┃" + "  "
		metaStr, spans := renderComposerMetaWithSpans(meta, p, bandBG, isShell, maxInt(8, contentW))
		for i := range spans {
			spans[i].Start += prefixW
			spans[i].End += prefixW
		}
		m.LastMetaRowOffset = len(out)
		m.LastMetaSpans = spans
		out = append(out, renderCardRow("", 0, metaStr))
	}
	out = append(out, botRow)
	return out
}

func (m *InputModel) MetaActionAt(x int) string {
	for _, s := range m.LastMetaSpans {
		if x >= s.Start && x < s.End {
			return s.Action
		}
	}
	return ""
}

func renderComposerMeta(meta ComposerMeta, p Palette, bandBG lipgloss.Color, isShell bool, maxW int) string {
	s, _ := renderComposerMetaWithSpans(meta, p, bandBG, isShell, maxW)
	return s
}

func renderComposerMetaWithSpans(meta ComposerMeta, p Palette, bandBG lipgloss.Color, isShell bool, maxW int) (string, []MetaSpan) {
	dimSt := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Dim))
	modelSt := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Text))
	modeCol := p.Code
	if isShell {
		modeCol = p.Shell
	} else if meta.Mode == "Plan" {
		modeCol = p.Warn
	}
	modeSt := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(modeCol))
	if !isShell && meta.Mode == "Plan" {
		modeSt = modeSt.Bold(true)
	}
	effortSt := lipgloss.NewStyle().Background(bandBG).Foreground(lipgloss.Color(p.Warn))

	var plain strings.Builder
	var styled strings.Builder
	var spans []MetaSpan
	appendSeg := func(txt string, st lipgloss.Style) (int, int) {
		if txt == "" {
			curW := xansi.StringWidth(plain.String())
			return curW, curW
		}
		curW := xansi.StringWidth(plain.String())
		rem := maxW - curW
		if rem <= 0 {
			return curW, curW
		}
		if xansi.StringWidth(txt) > rem {
			txt = truncateLabel(txt, rem)
		}
		plain.WriteString(txt)
		styled.WriteString(st.Render(txt))
		return curW, curW + xansi.StringWidth(txt)
	}

	wrote := false
	if meta.Mode != "" {
		appendSeg(meta.Mode, modeSt)
		wrote = true
	}
	if meta.Model != "" || meta.Provider != "" {
		if wrote {
			appendSeg(" · ", dimSt)
		}
		mStart := xansi.StringWidth(plain.String())
		mEnd := mStart
		if meta.Model != "" {
			_, mEnd = appendSeg(meta.Model, modelSt)
		}
		if meta.Provider != "" {
			if meta.Model != "" {
				appendSeg(" ", dimSt)
			}
			_, mEnd = appendSeg(meta.Provider, dimSt)
		}
		if mEnd > mStart {
			spans = append(spans, MetaSpan{Action: "model", Start: mStart, End: mEnd})
		}
		wrote = true
	}
	if meta.Effort != "" {
		if wrote {
			appendSeg(" · ", dimSt)
		}
		eStart, eEnd := appendSeg(meta.Effort, effortSt)
		if eEnd > eStart {
			spans = append(spans, MetaSpan{Action: "effort", Start: eStart, End: eEnd})
		}
		wrote = true
	}
	if meta.Extra != "" {
		if wrote {
			appendSeg(" · ", dimSt)
		}
		extraStartByte := len(plain.String())
		xStart, _ := appendSeg(meta.Extra, dimSt)
		tail := plain.String()[extraStartByte:]
		addTailSpan := func(needle, action string) {
			if idx := strings.Index(tail, needle); idx >= 0 {
				base := xStart + xansi.StringWidth(tail[:idx])
				end := base + xansi.StringWidth(needle)
				spans = append(spans, MetaSpan{Action: action, Start: base, End: end})
			}
		}
		addTailSpan("queue", "busy")
		addTailSpan("steer", "busy")
		addTailSpan("FreeHand", "backend")
		addTailSpan("OpenCode", "backend")
	}
	return styled.String(), spans
}

// wrapComposerLine wraps one logical composer line (plus its text start offset) to rows.
// It applies the composer-local selection highlight ([selA,selB), absolute rune offsets,
// -1 when none) and returns each row's rune range.
func wrapComposerLine(runes []rune, lineStartPos, cursorPos, contentW int, focused bool, textStyle, tokStyle lipgloss.Style, tokens map[string]PlaceholderToken, cursorStyle, selStyle lipgloss.Style, selA, selB int) ([]string, []composerRange) {
	if len(runes) == 0 {
		if focused && cursorPos == lineStartPos {
			return []string{cursorStyle.Render(" ")}, []composerRange{{lineStartPos, lineStartPos}}
		}
		return []string{""}, []composerRange{{lineStartPos, lineStartPos}}
	}
	var tokenMask []bool
	if len(tokens) > 0 {
		lineStr := string(runes)
		if locs := tokenPattern.FindAllStringIndex(lineStr, -1); len(locs) > 0 {
			tokenMask = make([]bool, len(runes))
			for _, loc := range locs {
				tok := lineStr[loc[0]:loc[1]]
				if _, ok := tokens[tok]; !ok {
					continue
				}
				rStart := len([]rune(lineStr[:loc[0]]))
				rEnd := len([]rune(lineStr[:loc[1]]))
				for ri := rStart; ri < rEnd && ri < len(tokenMask); ri++ {
					tokenMask[ri] = true
				}
			}
		}
	}

	const (
		runNone = iota
		runText
		runToken
		runSel
	)

	widthOf := func(r rune) int {
		if r < 0x20 || r > 0x7e {
			return uniseg.StringWidth(string(r))
		}
		return 1
	}
	// Greedy word-aware wrap: record rune indices where a new row starts.
	breaks := map[int]bool{}
	for i := 0; i < len(runes); {
		w := 0
		j := i
		lastSpace := -1
		for j < len(runes) {
			rw := widthOf(runes[j])
			if j > i && w+rw > contentW {
				break
			}
			if runes[j] == ' ' {
				lastSpace = j
			}
			w += rw
			j++
		}
		if j >= len(runes) {
			break
		}
		next := j
		if lastSpace >= i {
			next = lastSpace + 1
		}
		if next <= i {
			next = i + 1
		}
		breaks[next] = true
		i = next
	}
	selOn := selA >= 0 && selB > selA

	var rows []string
	var ranges []composerRange
	var cur strings.Builder
	var runBuf strings.Builder
	runKind := runNone
	rowStart := 0
	flushRun := func() {
		if runBuf.Len() == 0 {
			runKind = runNone
			return
		}
		switch runKind {
		case runToken:
			cur.WriteString(tokStyle.Render(runBuf.String()))
		case runSel:
			cur.WriteString(selStyle.Render(runBuf.String()))
		default:
			cur.WriteString(textStyle.Render(runBuf.String()))
		}
		runBuf.Reset()
		runKind = runNone
	}
	closeRow := func(endIdx int) {
		flushRun()
		rows = append(rows, cur.String())
		ranges = append(ranges, composerRange{rowStart, endIdx})
		cur.Reset()
		rowStart = endIdx
	}

	for i, r := range runes {
		if i > 0 && breaks[i] {
			closeRow(i)
		}
		abs := lineStartPos + i
		isCur := focused && abs == cursorPos
		inSel := selOn && abs >= selA && abs < selB
		if isCur {
			flushRun()
			cur.WriteString(cursorStyle.Render(string(r)))
			continue
		}
		wantKind := runText
		switch {
		case inSel:
			wantKind = runSel
		case tokenMask != nil && tokenMask[i]:
			wantKind = runToken
		}
		if runKind != runNone && runKind != wantKind {
			flushRun()
		}
		runKind = wantKind
		runBuf.WriteRune(r)
	}
	if focused && cursorPos == lineStartPos+len(runes) {
		flushRun()
		cur.WriteString(cursorStyle.Render(" "))
	}
	flushRun()
	rows = append(rows, cur.String())
	ranges = append(ranges, composerRange{rowStart, len(runes) + 1})
	return rows, ranges
}

// composerRange is a [start,end) rune range shown on one wrapped composer row.
type composerRange struct{ start, end int }
