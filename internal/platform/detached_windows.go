//go:build windows

package platform

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

// PrepareDetached configures cmd to run detached without inheriting the parent console.
func PrepareDetached(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
}
