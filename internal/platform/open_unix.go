//go:build !windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// OpenBrowser opens url in the user's default browser.
func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("/usr/bin/open", url)
	} else {
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// OpenPath opens a file or directory using the OS default handler.
func OpenPath(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("/usr/bin/open", path).Run()
	}
	return exec.Command("xdg-open", path).Run()
}

// RevealPath reveals path in Finder (macOS) or the parent directory (Linux).
func RevealPath(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("/usr/bin/open", "-R", path).Run()
	}
	return exec.Command("xdg-open", filepath.Dir(path)).Run()
}

// OpenInGUIEditor opens path:line in a supported GUI editor (code, cursor, windsurf, zed).
func OpenInGUIEditor(editor, path string, line int) error {
	apps := map[string]string{
		"code":     "Visual Studio Code",
		"cursor":   "Cursor",
		"windsurf": "Windsurf",
		"zed":      "Zed",
	}
	appName, ok := apps[editor]
	if !ok {
		return fmt.Errorf("unsupported editor %q", editor)
	}
	var args []string
	if runtime.GOOS == "darwin" {
		args = []string{"/usr/bin/open", "-a", appName, path}
	} else if line > 0 && editor != "zed" {
		args = []string{editor, "--goto", fmt.Sprintf("%s:%d", path, line)}
	} else {
		args = []string{editor, path}
	}
	return exec.Command(args[0], args[1:]...).Run()
}

// ResolveTerminalEditor returns the argv to launch $VISUAL / $EDITOR / vi on path.
func ResolveTerminalEditor(path string, atEnd bool) []string {
	ed := strings.TrimSpace(os.Getenv("VISUAL"))
	if ed == "" {
		ed = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if ed == "" {
		ed = "vi"
	}
	parts := strings.Fields(ed)
	base := strings.ToLower(filepath.Base(parts[0]))
	if atEnd {
		switch base {
		case "vim", "nvim", "vi", "nano", "emacs", "micro":
			return append(parts, "+"+strconv.Itoa(1000000), path)
		}
	}
	return append(parts, path)
}
