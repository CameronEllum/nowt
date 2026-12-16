//go:build !windows

package platform

import (
	"os/exec"
	"syscall"
)

// PrepareDetached configures cmd to run in a detached background session.
func PrepareDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
