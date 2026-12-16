//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

type ProcessGroup struct {
	cmd *exec.Cmd
}

// PrepareProcessGroup configures cmd to start in its own process group.
func PrepareProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// AttachProcessGroup tracks a started cmd's process group.
func AttachProcessGroup(cmd *exec.Cmd) (*ProcessGroup, error) {
	return &ProcessGroup{cmd: cmd}, nil
}

// Kill sends SIGKILL to the entire process group.
func (pg *ProcessGroup) Kill() error {
	if pg == nil || pg.cmd == nil || pg.cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-pg.cmd.Process.Pid, syscall.SIGKILL)
	if err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// Terminate sends SIGTERM, waits up to grace, then sends SIGKILL to the process group.
func (pg *ProcessGroup) Terminate(grace time.Duration) error {
	if pg == nil || pg.cmd == nil || pg.cmd.Process == nil {
		return nil
	}
	pid := pg.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if grace > 0 {
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(-pid, 0); err == syscall.ESRCH {
				return nil
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	return pg.Kill()
}

// Close releases process-group handles (no-op on Unix).
func (pg *ProcessGroup) Close() error {
	return nil
}

// SignalProcessGroup sends sig (e.g., SIGHUP or SIGWINCH) to the process group.
func SignalProcessGroup(pid int, sig os.Signal) error {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return nil
	}
	return syscall.Kill(-pid, s)
}
