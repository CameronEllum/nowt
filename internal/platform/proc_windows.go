//go:build windows

package platform

import (
	"os"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ProcessGroup struct {
	mu  sync.Mutex
	cmd *exec.Cmd
	job windows.Handle
}

// PrepareProcessGroup configures cmd to start in a new process group on Windows.
func PrepareProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

// AttachProcessGroup creates a Win32 Job Object with KILL_ON_JOB_CLOSE and assigns cmd's process to it.
func AttachProcessGroup(cmd *exec.Cmd) (*ProcessGroup, error) {
	if cmd == nil || cmd.Process == nil {
		return &ProcessGroup{cmd: cmd}, nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return &ProcessGroup{cmd: cmd}, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return &ProcessGroup{cmd: cmd}, err
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return &ProcessGroup{cmd: cmd}, err
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return &ProcessGroup{cmd: cmd}, err
	}
	return &ProcessGroup{cmd: cmd, job: job}, nil
}

// Kill forcefully terminates the Job Object (or process) and all child processes.
func (pg *ProcessGroup) Kill() error {
	if pg == nil {
		return nil
	}
	pg.mu.Lock()
	job := pg.job
	cmd := pg.cmd
	pg.mu.Unlock()
	if job != 0 {
		return windows.TerminateJobObject(job, 1)
	}
	if cmd != nil && cmd.Process != nil {
		return cmd.Process.Kill()
	}
	return nil
}

// Terminate terminates the job object cleanly on Windows.
func (pg *ProcessGroup) Terminate(_ time.Duration) error {
	return pg.Kill()
}

// Close closes the Job Object handle.
func (pg *ProcessGroup) Close() error {
	if pg == nil {
		return nil
	}
	pg.mu.Lock()
	job := pg.job
	pg.job = 0
	pg.mu.Unlock()
	if job != 0 {
		return windows.CloseHandle(job)
	}
	return nil
}

// SignalProcessGroup is a no-op fallback on Windows.
func SignalProcessGroup(_ int, _ os.Signal) error {
	return nil
}
