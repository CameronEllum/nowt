//go:build windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// OpenBrowser opens url in the user's default browser on Windows.
func OpenBrowser(url string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

// OpenPath opens a file or directory using the Windows shell association.
func OpenPath(path string) error {
	return exec.Command("cmd.exe", "/c", "start", "", path).Run()
}

// RevealPath highlights path in Windows Explorer.
func RevealPath(path string) error {
	return exec.Command("explorer.exe", "/select,", filepath.Clean(path)).Run()
}

// OpenInGUIEditor opens path:line in a supported GUI editor on Windows.
func OpenInGUIEditor(editor, path string, line int) error {
	switch editor {
	case "code", "cursor", "windsurf", "zed":
	default:
		return fmt.Errorf("unsupported editor %q", editor)
	}
	var args []string
	if line > 0 && editor != "zed" {
		args = []string{editor, "--goto", fmt.Sprintf("%s:%d", path, line)}
	} else {
		args = []string{editor, path}
	}
	return exec.Command(args[0], args[1:]...).Run()
}

// ResolveTerminalEditor returns the argv to launch $VISUAL / $EDITOR / notepad on Windows.
func ResolveTerminalEditor(path string, atEnd bool) []string {
	ed := strings.TrimSpace(os.Getenv("VISUAL"))
	if ed == "" {
		ed = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if ed == "" {
		for _, candidate := range []string{"nvim", "vim", "nano", "code", "notepad"} {
			if p, err := exec.LookPath(candidate); err == nil {
				ed = p
				break
			}
		}
		if ed == "" {
			ed = "notepad.exe"
		}
	}
	parts := strings.Fields(ed)
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(parts[0]), ".exe"))
	if atEnd {
		switch base {
		case "vim", "nvim", "vi", "nano", "emacs", "micro":
			return append(parts, "+"+strconv.Itoa(1000000), path)
		}
	}
	if base == "code" || base == "cursor" || base == "windsurf" {
		return append(parts, "--wait", path)
	}
	return append(parts, path)
}
