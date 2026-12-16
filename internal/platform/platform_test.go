package platform

import (
	"bufio"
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
