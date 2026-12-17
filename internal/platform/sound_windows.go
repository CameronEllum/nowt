//go:build windows

package platform

import (
	"os"
	"syscall"
)

const (
	mbIconExclamation = 0x00000030
	mbIconAsterisk    = 0x00000040
)

var (
	user32DLL       = syscall.NewLazyDLL("user32.dll")
	procMessageBeep = user32DLL.NewProc("MessageBeep")
)

// PlayNotifySound plays a short non-intrusive system notification chime (or BEL over SSH).
func PlayNotifySound(ok bool) {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		uType := uintptr(mbIconAsterisk)
		if !ok {
			uType = uintptr(mbIconExclamation)
		}
		if err := procMessageBeep.Find(); err == nil {
			r, _, _ := procMessageBeep.Call(uType)
			if r != 0 {
				return
			}
		}
	}
	_, _ = os.Stderr.WriteString("\a")
}
