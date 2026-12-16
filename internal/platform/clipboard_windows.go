//go:build windows

package platform

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// CopyText copies text to the Windows clipboard (via clip.exe / PowerShell) or OSC 52 over SSH.
func CopyText(text string) error {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if p, err := exec.LookPath("powershell.exe"); err == nil {
			b64 := base64.StdEncoding.EncodeToString([]byte(text))
			script := fmt.Sprintf(`[System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s')) | Set-Clipboard`, b64)
			if exec.Command(p, "-NoProfile", "-NonInteractive", "-STA", "-Command", script).Run() == nil {
				return nil
			}
		}
		if p, err := exec.LookPath("clip.exe"); err == nil {
			cmd := exec.Command(p)
			cmd.Stdin = strings.NewReader(text)
			if cmd.Run() == nil {
				return nil
			}
		}
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	_, err := fmt.Fprintf(os.Stdout, "\x1b]52;c;%s\a", encoded)
	return err
}

// ReadClipboardImage reads an image from the Windows clipboard as PNG bytes.
func ReadClipboardImage() ([]byte, string, error) {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		ps, err = exec.LookPath("pwsh")
		if err != nil {
			return nil, "", errors.New("no PowerShell available to read Windows clipboard image")
		}
	}
	tmp, err := os.CreateTemp("", "fh-clip-*.png")
	if err != nil {
		return nil, "", err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	script := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms,System.Drawing
if ([System.Windows.Forms.Clipboard]::ContainsImage()) {
  $img = [System.Windows.Forms.Clipboard]::GetImage()
  $img.Save(%q, [System.Drawing.Imaging.ImageFormat]::Png)
  exit 0
}
exit 1`, tmpPath)
	if err := exec.Command(ps, "-NoProfile", "-NonInteractive", "-STA", "-Command", script).Run(); err != nil {
		return nil, "", errors.New("no image in Windows clipboard")
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil || len(data) == 0 {
		return nil, "", errors.New("no image in Windows clipboard")
	}
	return data, "image/png", nil
}
