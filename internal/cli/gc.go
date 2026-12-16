package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"freehand/internal/platform"
	"freehand/internal/session"
)

func cmdGC(args []string) int {
	days := 30
	dryRun := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--days":
			if i+1 < len(args) {
				days, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "--dry-run":
			dryRun = true
		}
	}
	if days < 1 {
		days = 1
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	home := platform.FreehandHome()
	removed := 0

	// 1. Expired trash entries via .trashed-at mtime
	if entries, err := os.ReadDir(session.TrashDir()); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(session.TrashDir(), e.Name())
			sent := filepath.Join(p, session.TrashedAtSentinel)
			info, err := os.Stat(sent)
			if err != nil {
				info, err = e.Info()
			}
			if err == nil && info.ModTime().Before(cutoff) {
				fmt.Printf("trash: %s\n", p)
				removed++
				if !dryRun {
					_ = platform.RemoveAll(p)
				}
			}
		}
	}

	// 2. Orphaned trace/<id>
	traceRoot := filepath.Join(home, "trace")
	if entries, err := os.ReadDir(traceRoot); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			sessPath := filepath.Join(session.SessionsDir(), e.Name())
			trashPath := filepath.Join(session.TrashDir(), e.Name())
			if _, err1 := os.Stat(sessPath); err1 != nil {
				if _, err2 := os.Stat(trashPath); err2 != nil {
					p := filepath.Join(traceRoot, e.Name())
					fmt.Printf("trace: %s\n", p)
					removed++
					if !dryRun {
						_ = platform.RemoveAll(p)
					}
				}
			}
		}
	}

	// 3. Old session tool outputs
	if sessions, err := os.ReadDir(session.SessionsDir()); err == nil {
		for _, s := range sessions {
			outDir := filepath.Join(session.SessionsDir(), s.Name(), "log", "outputs")
			if files, err := os.ReadDir(outDir); err == nil {
				for _, f := range files {
					if info, err := f.Info(); err == nil && info.ModTime().Before(cutoff) {
						p := filepath.Join(outDir, f.Name())
						removed++
						if !dryRun {
							_ = os.Remove(p)
						}
					}
				}
			}
		}
	}

	// 4. Stale snapshot repos whose workdir no longer exists
	snapRoot := filepath.Join(home, "snapshots")
	if entries, err := os.ReadDir(snapRoot); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(snapRoot, e.Name())
			wdBytes, err := os.ReadFile(filepath.Join(p, "workdir"))
			if err != nil {
				continue
			}
			wd := strings.TrimSpace(string(wdBytes))
			if wd != "" {
				if _, stErr := os.Stat(wd); os.IsNotExist(stErr) {
					if info, iErr := e.Info(); iErr == nil && info.ModTime().Before(cutoff) {
						fmt.Printf("snapshot: %s\n", p)
						removed++
						if !dryRun {
							_ = platform.RemoveAll(p)
						}
					}
				}
			}
		}
	}

	// 5. Old web.log.*
	if entries, err := os.ReadDir(home); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "web.log.") {
				if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
					p := filepath.Join(home, e.Name())
					removed++
					if !dryRun {
						_ = os.Remove(p)
					}
				}
			}
		}
	}

	fmt.Printf("gc complete (%d items, dry_run=%v)\n", removed, dryRun)
	return 0
}
