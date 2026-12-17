//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"runtime"
)

// PlayNotifySound plays a short non-intrusive OS notification chime (or BEL over SSH).
func PlayNotifySound(ok bool) {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if runtime.GOOS == "darwin" {
			snd := "/System/Library/Sounds/Glass.aiff"
			if !ok {
				snd = "/System/Library/Sounds/Basso.aiff"
			}
			if _, err := os.Stat(snd); err == nil {
				if p, err := exec.LookPath("afplay"); err == nil {
					if exec.Command(p, snd).Run() == nil {
						return
					}
				}
			}
		} else {
			oga := "/usr/share/sounds/freedesktop/stereo/complete.oga"
			canbID := "complete"
			if !ok {
				oga = "/usr/share/sounds/freedesktop/stereo/dialog-warning.oga"
				canbID = "dialog-warning"
			}
			if _, err := os.Stat(oga); err == nil {
				if p, err := exec.LookPath("paplay"); err == nil {
					if exec.Command(p, oga).Run() == nil {
						return
					}
				}
			}
			if p, err := exec.LookPath("canberra-gtk-play"); err == nil {
				if exec.Command(p, "-i", canbID).Run() == nil {
					return
				}
			}
		}
	}
	_, _ = os.Stderr.WriteString("\a")
}
