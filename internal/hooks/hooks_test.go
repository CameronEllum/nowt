package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"freehand/internal/session"
)

func TestPreBashHookBlocking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FREEHAND_HOME", home)

	var cmdStr string
	if runtime.GOOS == "windows" {
		cmdStr = "echo blocked by policy 1>&2 & exit /b 1"
	} else {
		cmdStr = "echo blocked by policy >&2; exit 1"
	}

	cfg := map[string]any{
		"hooks": map[string]any{
			"pre_bash": cmdStr,
		},
	}
	b, _ := json.Marshal(cfg)
	_ = os.MkdirAll(home, 0o700)
	_ = os.WriteFile(filepath.Join(home, "config.json"), b, 0o600)
	_ = session.LoadSettings()

	reason := RunEvent("pre_bash", map[string]any{"command": "git push"}, t.TempDir(), true)
	if reason == "" {
		t.Fatal("expected pre_bash hook to block execution")
	}
}
