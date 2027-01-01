//go:build !windows

package platform

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// CopyText copies text to the system clipboard, falling back to OSC 52 over SSH.
func CopyText(text string) error {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if runtime.GOOS == "darwin" {
			if p, err := exec.LookPath("pbcopy"); err == nil {
				cmd := exec.Command(p)
				cmd.Stdin = strings.NewReader(text)
				if cmd.Run() == nil {
					return nil
				}
			}
		} else {
			if os.Getenv("WAYLAND_DISPLAY") != "" {
				if p, err := exec.LookPath("wl-copy"); err == nil {
					cmd := exec.Command(p)
					cmd.Stdin = strings.NewReader(text)
					if cmd.Run() == nil {
						return nil
					}
				}
			}
			if p, err := exec.LookPath("xclip"); err == nil {
				cmd := exec.Command(p, "-selection", "clipboard")
				cmd.Stdin = strings.NewReader(text)
				if cmd.Run() == nil {
					return nil
				}
			}
			if p, err := exec.LookPath("xsel"); err == nil {
				cmd := exec.Command(p, "--clipboard", "--input")
				cmd.Stdin = strings.NewReader(text)
				if cmd.Run() == nil {
					return nil
				}
			}
		}
	}
	// OSC 52 fallback for SSH or headless terminals.
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	_, err := fmt.Fprintf(os.Stdout, "\x1b]52;c;%s\a", encoded)
	return err
}

// ReadClipboardImage reads PNG/JPEG/GIF/WEBP image bytes from the OS clipboard.
func ReadClipboardImage() ([]byte, string, error) {
	if runtime.GOOS == "darwin" {
		if p, err := exec.LookPath("osascript"); err == nil {
			tmp, err := os.CreateTemp("", "fh-clip-*.png")
			if err != nil {
				return nil, "", err
			}
			tmpPath := tmp.Name()
			_ = tmp.Close()
			defer os.Remove(tmpPath)
			script := fmt.Sprintf(`try
set d to the clipboard as «class PNGf»
set f to open for access POSIX file %q with write permission
set eof f to 0
write d to f
close access f
on error
try
set d to the clipboard as TIFF picture
set f to open for access POSIX file %q with write permission
set eof f to 0
write d to f
close access f
on error
error "no image"
end try
end try`, tmpPath, tmpPath)
			if exec.Command(p, "-e", script).Run() == nil {
				if data, err := os.ReadFile(tmpPath); err == nil && len(data) > 0 {
					if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
						return data, "image/png", nil
					}
					if sips, err := exec.LookPath("sips"); err == nil {
						_ = exec.Command(sips, "-s", "format", "png", tmpPath, "--out", tmpPath).Run()
						if pngData, err := os.ReadFile(tmpPath); err == nil && bytes.HasPrefix(pngData, []byte("\x89PNG\r\n\x1a\n")) {
							return pngData, "image/png", nil
						}
					}
				}
			}
		}
		return nil, "", errors.New("no image in macOS clipboard")
	}

	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return nil, "", errors.New("remote session: the local clipboard is unreachable - attach the file by path instead")
	}

	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if p, err := exec.LookPath("wl-paste"); err == nil {
			for _, mime := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
				out, err := exec.Command(p, "--type", mime).Output()
				if err == nil && len(out) > 0 {
					return out, mime, nil
				}
			}
		}
	}
	if p, err := exec.LookPath("xclip"); err == nil {
		for _, mime := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
			out, err := exec.Command(p, "-selection", "clipboard", "-t", mime, "-o").Output()
			if err == nil && len(out) > 0 {
				return out, mime, nil
			}
		}
	}
	return nil, "", errors.New("no image in clipboard (install wl-paste on Wayland or xclip on X11, or attach the file by path)")
}
