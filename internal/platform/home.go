package platform

import (
	"os"
	"path/filepath"
	"sync"
)

var (
	privateHomesMu sync.Mutex
	privateHomes   = map[string]bool{}
)

// FreehandHome returns $FREEHAND_HOME (default ~/.freehand), ensuring it exists privately.
func FreehandHome() string {
	dir := os.Getenv("FREEHAND_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = "."
		}
		dir = filepath.Join(home, ".freehand")
	}
	dir = filepath.Clean(dir)
	privateHomesMu.Lock()
	seen := privateHomes[dir]
	if !seen {
		privateHomes[dir] = true
	}
	privateHomesMu.Unlock()
	if !seen {
		_ = EnsurePrivateDir(dir)
	}
	return dir
}
