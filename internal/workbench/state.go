package workbench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"freehand/internal/platform"
)

var uiStateMu sync.Mutex

func stateFilePath() string {
	return filepath.Join(platform.FreehandHome(), "ui.json")
}

// ReadUIState returns the persisted workbench UI state dictionary.
func ReadUIState() map[string]any {
	uiStateMu.Lock()
	defer uiStateMu.Unlock()
	raw, err := os.ReadFile(stateFilePath())
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// UIStateSize returns the byte size of ui.json.
func UIStateSize() int64 {
	info, err := os.Stat(stateFilePath())
	if err != nil {
		return 0
	}
	return info.Size()
}

// PatchUIState merges changes into ui.json (nil deletes keys).
func PatchUIState(changes map[string]any, _client string, _seq any) map[string]any {
	uiStateMu.Lock()
	defer uiStateMu.Unlock()
	cur := map[string]any{}
	if raw, err := os.ReadFile(stateFilePath()); err == nil {
		_ = json.Unmarshal(raw, &cur)
	}
	if cur == nil {
		cur = map[string]any{}
	}
	for k, v := range changes {
		if v == nil {
			delete(cur, k)
		} else {
			cur[k] = v
		}
	}
	b, _ := json.MarshalIndent(cur, "", " ")
	_ = platform.AtomicWriteFile(stateFilePath(), append(b, '\n'), 0o600)
	return map[string]any{"ok": true, "state": cur}
}
