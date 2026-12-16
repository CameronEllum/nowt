//go:build !windows

package terminals

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

const maxRingChars = 1_000_000

type Terminal struct {
	ID      string
	Owner   string
	CWD     string
	Name    string
	Started float64

	ptmx *os.File
	cmd  *exec.Cmd

	mu       sync.Mutex
	output   string
	offset   int
	exited   bool
	exitCode *int
}

func Start(cwd, owner, name string) (*Terminal, error) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	cmd := exec.Command(shell)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 30, Cols: 100})
	if err != nil {
		return nil, err
	}

	var idBuf [16]byte
	_, _ = rand.Read(idBuf[:])
	t := &Terminal{
		ID:      hex.EncodeToString(idBuf[:]),
		Owner:   owner,
		CWD:     cwd,
		Name:    name,
		Started: float64(time.Now().UnixMilli()) / 1000.0,
		ptmx:    ptmx,
		cmd:     cmd,
	}
	go t.readLoop()
	return t, nil
}

func (t *Terminal) readLoop() {
	buf := make([]byte, 16384)
	for {
		n, err := t.ptmx.Read(buf)
		if n > 0 {
			chunk := string(buf[:n])
			t.mu.Lock()
			t.output += chunk
			if len(t.output) > maxRingChars {
				cut := len(t.output) - maxRingChars
				t.output = t.output[cut:]
				t.offset += cut
			}
			t.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	err := t.cmd.Wait()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	t.mu.Lock()
	t.exited = true
	t.exitCode = &code
	t.mu.Unlock()
	_ = t.ptmx.Close()
}

func (t *Terminal) Running() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.exited
}

func (t *Terminal) Read(after int) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	start := after - t.offset
	if start < 0 {
		start = 0
	}
	if start > len(t.output) {
		start = len(t.output)
	}
	var exitVal any
	if t.exitCode != nil {
		exitVal = *t.exitCode
	}
	return map[string]any{
		"id":      t.ID,
		"cwd":     t.CWD,
		"owner":   t.Owner,
		"started": t.Started,
		"name":    t.Name,
		"output":  t.output[start:],
		"reset":   after < t.offset,
		"cursor":  t.offset + len(t.output),
		"exit":    exitVal,
	}
}

func (t *Terminal) Write(text string) error {
	if !t.Running() {
		return fmt.Errorf("this terminal has exited; start a new terminal")
	}
	if len(text) > 65536 {
		return fmt.Errorf("terminal input is limited to 64 KB")
	}
	_, err := t.ptmx.Write([]byte(text))
	return err
}

func (t *Terminal) Resize(rows, cols int) error {
	if !t.Running() {
		return nil
	}
	if rows < 2 {
		rows = 2
	} else if rows > 200 {
		rows = 200
	}
	if cols < 10 {
		cols = 10
	} else if cols > 500 {
		cols = 500
	}
	if err := pty.Setsize(t.ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}); err != nil {
		return err
	}
	if t.cmd.Process != nil {
		_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGWINCH)
	}
	return nil
}

func (t *Terminal) Close() {
	if !t.Running() {
		return
	}
	if t.cmd.Process != nil {
		_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGHUP)
		time.Sleep(150 * time.Millisecond)
		if t.Running() {
			_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	_ = t.ptmx.Close()
}
