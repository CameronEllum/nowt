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

	notifyPlayMu    sync.Mutex
	notifyCachedVol = -1
	notifyOkWav     []byte
	notifyErrWav    []byte
)

// PlayNotifySound plays a subtle OS notification chime at the default volume.
func PlayNotifySound(ok bool) {
	PlayNotifySoundWithVolume(ok, DefaultNotifySoundVolume)
}

// PlayNotifySoundWithVolume plays a subtle PCM chime scaled to volume (0..100) via winmm PlaySoundW.
func PlayNotifySoundWithVolume(ok bool, volume int) {
	vol := ClampNotifyVolume(volume)
	if vol == 0 {
		return
	}
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		if procPlaySoundW.Find() == nil {
			notifyPlayMu.Lock()
			if notifyCachedVol != vol {
				notifyOkWav = buildSoftChimeWAVWithVolume(true, vol)
				notifyErrWav = buildSoftChimeWAVWithVolume(false, vol)
				notifyCachedVol = vol
			}
			wav := notifyOkWav
			if !ok {
				wav = notifyErrWav
			}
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
