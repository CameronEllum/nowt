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

// NowtHome returns $NOWT_HOME (default ~/.nowt), ensuring it exists privately.
func NowtHome() string {
	dir := os.Getenv("NOWT_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = "."
		}
		dir = filepath.Join(home, ".nowt")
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
