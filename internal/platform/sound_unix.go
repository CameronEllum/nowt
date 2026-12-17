//go:build !windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// PlayNotifySound plays a brief, subtle OS notification chime at default style and volume.
func PlayNotifySound(ok bool) {
	PlayNotifySoundStyled(DefaultNotifySoundStyle, DefaultNotifySoundVolume)
}

// PlayNotifySoundWithVolume plays a brief, subtle OS notification chime scaled by volume (0..100).
func PlayNotifySoundWithVolume(ok bool, volume int) {
	PlayNotifySoundStyled(DefaultNotifySoundStyle, volume)
}

// PlayNotifySoundStyled plays a subtle OS notification chime for style ("still", "settle", or "tap")
// scaled by volume (0..100), or BEL over SSH.
func PlayNotifySoundStyled(style string, volume int) {
	vol := ClampNotifyVolume(volume)
	if vol == 0 {
		return
	}
	st := NormalizeNotifySoundStyle(style)
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if runtime.GOOS == "darwin" {
			snd := "/System/Library/Sounds/Blow.aiff"
			switch st {
			case SoundStyleSettle:
				snd = "/System/Library/Sounds/Morse.aiff"
			case SoundStyleTap:
				snd = "/System/Library/Sounds/Tink.aiff"
			}
			if _, err := os.Stat(snd); err == nil {
				if p, err := exec.LookPath("afplay"); err == nil {
					v := fmt.Sprintf("%.2f", 0.60*float64(vol)/100.0)
					if exec.Command(p, "-v", v, snd).Run() == nil {
						return
					}
				}
			}
		} else {
			oga := "/usr/share/sounds/freedesktop/stereo/complete.oga"
			canbID := "complete"
			switch st {
			case SoundStyleSettle:
				oga = "/usr/share/sounds/freedesktop/stereo/message.oga"
				canbID = "message"
			case SoundStyleTap:
				oga = "/usr/share/sounds/freedesktop/stereo/audio-volume-change.oga"
				canbID = "audio-volume-change"
			}
			if _, err := os.Stat(oga); err == nil {
				if p, err := exec.LookPath("paplay"); err == nil {
					paVol := 65536 * 60 * vol / 10000
					if paVol < 1 {
						paVol = 1
					}
					if exec.Command(p, fmt.Sprintf("--volume=%d", paVol), oga).Run() == nil {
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
