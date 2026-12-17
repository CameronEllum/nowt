package platform

import (
	"bufio"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAtomicWriteAndRemoveAll(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "data.json")
	if err := AtomicWriteFile(target, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("unexpected content %q err=%v", string(got), err)
	}
	// Overwrite existing file
	if err := AtomicWriteFile(target, []byte(`{"ok":2}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile overwrite failed: %v", err)
	}
	// Read-only file inside dir should still be removable via RemoveAll
	ro := filepath.Join(dir, "sub", "ro.pack")
	if err := os.WriteFile(ro, []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAll(filepath.Join(dir, "sub")); err != nil {
		t.Fatalf("RemoveAll failed: %v", err)
	}
}

func TestLockFileBlockingAndNonBlocking(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "test.lock")

	l1, err := LockFile(lockPath, false, true)
	if err != nil {
		t.Fatalf("first exclusive lock failed: %v", err)
	}
	if !IsLocked(lockPath) {
		t.Fatalf("expected IsLocked to return true while exclusive lock held")
	}
	if _, err := LockFile(lockPath, false, true); err != ErrWouldBlock {
		t.Fatalf("expected ErrWouldBlock on second lock, got %v", err)
	}
	if err := l1.Unlock(); err != nil {
		t.Fatalf("unlock failed: %v", err)
	}
	if IsLocked(lockPath) {
		t.Fatalf("expected IsLocked to return false after unlock")
	}
}

func TestResolveShellAuto(t *testing.T) {
	spec, err := ResolveShell("auto")
	if err != nil {
		t.Fatalf("ResolveShell(auto) failed: %v", err)
	}
	if runtime.GOOS == "windows" {
		if spec.Kind != ShellPowerShell && spec.Kind != ShellCmd {
			t.Fatalf("expected powershell or cmd on windows, got %+v", spec)
		}
		if spec.ToolName != "shell" {
			t.Fatalf("expected tool name 'shell' on windows, got %q", spec.ToolName)
		}
	} else {
		if spec.Kind != ShellBash || spec.ToolName != "bash" {
			t.Fatalf("expected bash on unix, got %+v", spec)
		}
	}
	args := spec.CommandArgs("echo hello")
	if len(args) < 2 {
		t.Fatalf("unexpected CommandArgs: %v", args)
	}
}

func TestProcessGroupKill(t *testing.T) {
	spec, err := ResolveShell("auto")
	if err != nil {
		t.Fatal(err)
	}
	var commandText string
	if spec.Kind == ShellPowerShell {
		commandText = "Start-Sleep -Seconds 30"
	} else if spec.Kind == ShellCmd {
		commandText = "ping -n 30 127.0.0.1 >nul"
	} else {
		commandText = "sleep 30"
	}
	args := spec.CommandArgs(commandText)
	cmd := exec.Command(args[0], args[1:]...)
	PrepareProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	pg, err := AttachProcessGroup(cmd)
	if err != nil {
		t.Fatalf("AttachProcessGroup failed: %v", err)
	}
	defer pg.Close()

	if err := pg.Kill(); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("process did not exit after Kill()")
	}
}

func TestLocalIPC(t *testing.T) {
	dir := t.TempDir()
	epPath := filepath.Join(dir, "test.sock")
	ep, err := ListenLocal(epPath)
	if err != nil {
		t.Fatalf("ListenLocal failed: %v", err)
	}
	defer ep.Close()

	srvDone := make(chan string, 1)
	go func() {
		conn, err := ep.Listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = conn.Write([]byte("pong:" + strings.TrimSpace(line) + "\n"))
		srvDone <- strings.TrimSpace(line)
	}()

	conn, err := DialLocal(epPath, 2*time.Second)
	if err != nil {
		t.Fatalf("DialLocal failed: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(resp) != "pong:hello" {
		t.Fatalf("unexpected IPC response %q", resp)
	}
	if got := <-srvDone; got != "hello" {
		t.Fatalf("unexpected server read %q", got)
	}
	// Avoid unused import warnings if net.Conn check needed
	var _ net.Conn = conn
}

func TestParseFileURLOrPath(t *testing.T) {
	p, err := ParseFileURLOrPath("file:///C:/Users/demo/my%20file.png")
	if err != nil || p != "C:/Users/demo/my file.png" {
		t.Fatalf("expected C:/Users/demo/my file.png, got %q err=%v", p, err)
	}
	p2, err := ParseFileURLOrPath("file:///tmp/test.png")
	if err != nil || p2 != "/tmp/test.png" {
		t.Fatalf("expected /tmp/test.png, got %q err=%v", p2, err)
	}
	if _, err := ParseFileURLOrPath("   "); err == nil {
		t.Fatalf("expected error on blank path")
	}
}

func TestBuildSoftChimeWAV(t *testing.T) {
	peak := func(wav []byte) int {
		maxAbs := 0
		for i := 44; i+1 < len(wav); i += 2 {
			v := int(int16(binary.LittleEndian.Uint16(wav[i : i+2])))
			if v < 0 {
				v = -v
			}
			if v > maxAbs {
				maxAbs = v
			}
		}
		return maxAbs
	}
	for _, st := range NotifySoundStyles {
		wav := buildNotifyChimeWAV(st, 50)
		if len(wav) <= 44 {
			t.Fatalf("expected valid WAV payload for %s, got %d bytes", st, len(wav))
		}
		if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
			t.Fatalf("invalid WAV header for %s: %q / %q / %q", st, wav[0:4], wav[8:12], wav[36:40])
		}
		dataLen := binary.LittleEndian.Uint32(wav[40:44])
		if int(dataLen) != len(wav)-44 {
			t.Fatalf("WAV data length mismatch for %s: header=%d actual=%d", st, dataLen, len(wav)-44)
		}
		maxAbs := peak(wav)
		if maxAbs == 0 || maxAbs > 11500 {
			t.Fatalf("unexpected peak amplitude %d for style=%s", maxAbs, st)
		}
	}
	p0 := peak(buildNotifyChimeWAV(SoundStyleStill, 0))
	p20 := peak(buildNotifyChimeWAV(SoundStyleStill, 20))
	p50 := peak(buildNotifyChimeWAV(SoundStyleStill, 50))
	p100 := peak(buildNotifyChimeWAV(SoundStyleStill, 100))
	if p0 != 0 || !(p20 < p50 && p50 < p100) {
		t.Fatalf("expected monotonic volume peaks (0 < p20 < p50 < p100), got %d, %d, %d, %d", p0, p20, p50, p100)
	}
	if NormalizeNotifySoundStyle("SETTLE") != SoundStyleSettle || NormalizeNotifySoundStyle("unknown") != SoundStyleStill {
		t.Fatalf("unexpected NormalizeNotifySoundStyle behavior")
	}
}
