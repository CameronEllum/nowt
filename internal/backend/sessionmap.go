package backend

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"nowt/internal/platform"
)

type sessionMapFile struct {
	// ShortToRemote maps Nowt short ID -> backend name -> remote session ID.
	ShortToRemote map[string]map[string]string `json:"short_to_remote"`
}

// SessionMap maintains persistent bidirectional mappings between Nowt's short readable
// session IDs (e.g. "moor-9x") and external backend session IDs (e.g. "ses_...").
type SessionMap struct {
	mu   sync.Mutex
	path string
	data sessionMapFile
}

// SessionMapPath returns $NOWT_HOME/backend_sessions.json.
func SessionMapPath() string {
	return filepath.Join(platform.NowtHome(), "backend_sessions.json")
}

// LoadSessionMap loads (or initializes) the persistent backend session map.
func LoadSessionMap(path string) *SessionMap {
	if strings.TrimSpace(path) == "" {
		path = SessionMapPath()
	}
	sm := &SessionMap{
		path: path,
		data: sessionMapFile{ShortToRemote: map[string]map[string]string{}},
	}
	if raw, err := os.ReadFile(path); err == nil {
		var f sessionMapFile
		if json.Unmarshal(raw, &f) == nil && f.ShortToRemote != nil {
			sm.data = f
		}
	}
	return sm
}

func (sm *SessionMap) saveLocked() error {
	if err := platform.EnsurePrivateDir(filepath.Dir(sm.path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(sm.data, "", "  ")
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(sm.path, append(b, '\n'), 0o600)
}

// Link associates shortID <-> (backendName, remoteID) and persists the mapping.
func (sm *SessionMap) Link(shortID, backendName, remoteID string) error {
	shortID = strings.TrimSpace(shortID)
	backendName = strings.TrimSpace(backendName)
	remoteID = strings.TrimSpace(remoteID)
	if shortID == "" || backendName == "" || remoteID == "" {
		return nil
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.data.ShortToRemote == nil {
		sm.data.ShortToRemote = map[string]map[string]string{}
	}
	// Remove any stale shortID pointing to this same (backendName, remoteID).
	for sid, m := range sm.data.ShortToRemote {
		if sid != shortID && m[backendName] == remoteID {
			delete(m, backendName)
			if len(m) == 0 {
				delete(sm.data.ShortToRemote, sid)
			}
		}
	}
	if sm.data.ShortToRemote[shortID] == nil {
		sm.data.ShortToRemote[shortID] = map[string]string{}
	}
	sm.data.ShortToRemote[shortID][backendName] = remoteID
	return sm.saveLocked()
}

// RemoteID returns the remote session ID mapped to (shortID, backendName), or "".
func (sm *SessionMap) RemoteID(shortID, backendName string) string {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if m := sm.data.ShortToRemote[shortID]; m != nil {
		return m[backendName]
	}
	return ""
}

// ShortID returns the Nowt short ID mapped to (backendName, remoteID), or "".
func (sm *SessionMap) ShortID(backendName, remoteID string) string {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for sid, m := range sm.data.ShortToRemote {
		if m[backendName] == remoteID {
			return sid
		}
	}
	return ""
}

// EnsureShortID returns the existing short ID for (backendName, remoteID), or mints
// and persists a fresh short ID using mintFn.
func (sm *SessionMap) EnsureShortID(backendName, remoteID string, mintFn func() string) (string, error) {
	if existing := sm.ShortID(backendName, remoteID); existing != "" {
		return existing, nil
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for sid, m := range sm.data.ShortToRemote {
		if m[backendName] == remoteID {
			return sid, nil
		}
	}
	var shortID string
	for i := 0; i < 16; i++ {
		cand := ""
		if mintFn != nil {
			cand = strings.TrimSpace(mintFn())
		}
		if cand != "" && sm.data.ShortToRemote[cand] == nil {
			shortID = cand
			break
		}
	}
	if shortID == "" {
		shortID = remoteID
	}
	if sm.data.ShortToRemote == nil {
		sm.data.ShortToRemote = map[string]map[string]string{}
	}
	sm.data.ShortToRemote[shortID] = map[string]string{backendName: remoteID}
	return shortID, sm.saveLocked()
}

// ResolveShortID resolves an exact remote ID, exact short ID, word prefix, or 2-char suffix for backendName.
func (sm *SessionMap) ResolveShortID(query, backendName string) (shortID, remoteID string, err error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", "", fmt.Errorf("empty session query")
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()

	for sid, m := range sm.data.ShortToRemote {
		if rid := m[backendName]; rid != "" && strings.EqualFold(rid, q) {
			return sid, rid, nil
		}
	}
	for sid, m := range sm.data.ShortToRemote {
		if rid := m[backendName]; rid != "" && strings.EqualFold(sid, q) {
			return sid, rid, nil
		}
	}
	var hits []string
	for sid, m := range sm.data.ShortToRemote {
		if m[backendName] == "" {
			continue
		}
		low := strings.ToLower(sid)
		if strings.HasPrefix(low, q) {
			hits = append(hits, sid)
			continue
		}
		if word, suffix, ok := strings.Cut(low, "-"); ok {
			if word == q || (len(q) == 2 && suffix == q) {
				hits = append(hits, sid)
			}
		}
	}
	sort.Strings(hits)
	if len(hits) == 1 {
		return hits[0], sm.data.ShortToRemote[hits[0]][backendName], nil
	}
	if len(hits) > 1 {
		return "", "", fmt.Errorf("ambiguous session %q matches: %s", query, strings.Join(hits, ", "))
	}
	return "", "", fmt.Errorf("no %s session matching %q", backendName, query)
}

// Remove deletes the mapping for (backendName, remoteID).
func (sm *SessionMap) Remove(backendName, remoteID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	changed := false
	for sid, m := range sm.data.ShortToRemote {
		if m[backendName] == remoteID {
			delete(m, backendName)
			if len(m) == 0 {
				delete(sm.data.ShortToRemote, sid)
			}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return sm.saveLocked()
}
