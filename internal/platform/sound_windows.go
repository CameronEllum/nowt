//go:build windows

package platform

import (
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	sndSync      = 0x00000000
	sndNoDefault = 0x00000002
	sndMemory    = 0x00000004
)

var (
	winmmDLL       = syscall.NewLazyDLL("winmm.dll")
	procPlaySoundW = winmmDLL.NewProc("PlaySoundW")

	notifyPlayMu      sync.Mutex
	notifyCachedVol   = -1
	notifyCachedStyle string
	notifyCachedWav   []byte
)

// PlayNotifySound plays a calm notification chime at default style and volume.
func PlayNotifySound(ok bool) {
	PlayNotifySoundStyled(DefaultNotifySoundStyle, DefaultNotifySoundVolume)
}

// PlayNotifySoundWithVolume plays a calm notification chime at default style scaled by volume (0..100).
func PlayNotifySoundWithVolume(ok bool, volume int) {
	PlayNotifySoundStyled(DefaultNotifySoundStyle, volume)
}

// PlayNotifySoundStyled plays a calm synthesized PCM chime for style ("still", "settle", or "tap")
// scaled to volume (0..100) via winmm PlaySoundW (or BEL over SSH).
func PlayNotifySoundStyled(style string, volume int) {
	vol := ClampNotifyVolume(volume)
	if vol == 0 {
		return
	}
	st := NormalizeNotifySoundStyle(style)
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if procPlaySoundW.Find() == nil {
			notifyPlayMu.Lock()
			if notifyCachedVol != vol || notifyCachedStyle != st {
				notifyCachedWav = buildNotifyChimeWAV(st, vol)
				notifyCachedVol = vol
				notifyCachedStyle = st
			}
			wav := notifyCachedWav
			var r uintptr
			if len(wav) > 0 {
				r, _, _ = procPlaySoundW.Call(
					uintptr(unsafe.Pointer(&wav[0])),
					0,
					uintptr(sndMemory|sndNoDefault|sndSync),
				)
				runtime.KeepAlive(wav)
			}
			notifyPlayMu.Unlock()
			if r != 0 {
				return
			}
		}
	}
	_, _ = os.Stderr.WriteString("\a")
}
