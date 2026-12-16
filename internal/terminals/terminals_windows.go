//go:build windows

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
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	maxRingChars                       = 1_000_000
	procThreadAttributePseudoConsole   = 0x00020016
	extendedStartupInfoPresent         = 0x00080000
)

var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsole       = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole       = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole        = kernel32.NewProc("ClosePseudoConsole")
	procInitProcThreadAttrList    = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttr      = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttrList  = kernel32.NewProc("DeleteProcThreadAttributeList")
)

type coord struct {
	X int16
	Y int16
}

type startupInfoEx struct {
	StartupInfo   windows.StartupInfo
	AttributeList uintptr
}

type Terminal struct {
	ID      string
	Owner   string
	CWD     string
	Name    string
	Started float64

	hPC     windows.Handle
	inWrite *os.File
	outRead *os.File
	hProc   windows.Handle

	mu       sync.Mutex
	output   string
	offset   int
	exited   bool
	exitCode *int
}

// Start launches an interactive shell inside a native Windows ConPTY.
func Start(cwd, owner, name string) (*Terminal, error) {
	if err := procCreatePseudoConsole.Find(); err != nil {
		return nil, fmt.Errorf("Windows ConPTY is not available on this OS version: %w", err)
	}

	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, err
	}

	var hPC windows.Handle
	size := coord{X: 100, Y: 30}
	packedSize := uintptr(uint32(uint16(size.X)) | (uint32(uint16(size.Y)) << 16))
	r1, _, err := procCreatePseudoConsole.Call(
		packedSize,
		uintptr(inRead),
		uintptr(outWrite),
		0,
		uintptr(unsafe.Pointer(&hPC)),
	)
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)
	if r1 != 0 {
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("CreatePseudoConsole failed: 0x%x (%v)", r1, err)
	}

	// Build STARTUPINFOEX with PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE.
	var attrSize uintptr
	_, _, _ = procInitProcThreadAttrList.Call(0, 1, 0, uintptr(unsafe.Pointer(&attrSize)))
	attrBuf := make([]byte, attrSize)
	r2, _, err2 := procInitProcThreadAttrList.Call(uintptr(unsafe.Pointer(&attrBuf[0])), 1, 0, uintptr(unsafe.Pointer(&attrSize)))
	if r2 == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("InitializeProcThreadAttributeList failed: %v", err2)
	}
	defer procDeleteProcThreadAttrList.Call(uintptr(unsafe.Pointer(&attrBuf[0])))

	r3, _, err3 := procUpdateProcThreadAttr.Call(
		uintptr(unsafe.Pointer(&attrBuf[0])),
		0,
		procThreadAttributePseudoConsole,
		uintptr(hPC),
		unsafe.Sizeof(hPC),
		0,
		0,
	)
	if r3 == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("UpdateProcThreadAttribute failed: %v", err3)
	}

	shellExe := "powershell.exe"
	if p, err := exec.LookPath("pwsh.exe"); err == nil {
		shellExe = p
	} else if p, err := exec.LookPath("powershell.exe"); err == nil {
		shellExe = p
	}

	var si startupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	si.AttributeList = uintptr(unsafe.Pointer(&attrBuf[0]))

	cmdLine, _ := syscall.UTF16PtrFromString(`"` + shellExe + `" -NoLogo`)
	cwdPtr, _ := syscall.UTF16PtrFromString(cwd)

	var pi windows.ProcessInformation
	err = windows.CreateProcess(
		nil,
		cmdLine,
		nil,
		nil,
		false,
		extendedStartupInfoPresent,
		nil,
		cwdPtr,
		&si.StartupInfo,
		&pi,
	)
	if err != nil {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("CreateProcess failed: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)

	var idBuf [16]byte
	_, _ = rand.Read(idBuf[:])
	t := &Terminal{
		ID:      hex.EncodeToString(idBuf[:]),
		Owner:   owner,
		CWD:     cwd,
		Name:    name,
		Started: float64(time.Now().UnixMilli()) / 1000.0,
		hPC:     hPC,
		inWrite: os.NewFile(uintptr(inWrite), "conpty-in"),
		outRead: os.NewFile(uintptr(outRead), "conpty-out"),
		hProc:   pi.Process,
	}
	go t.readLoop()
	return t, nil
}

func (t *Terminal) readLoop() {
	buf := make([]byte, 16384)
	for {
		n, err := t.outRead.Read(buf)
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
	_, _ = windows.WaitForSingleObject(t.hProc, windows.INFINITE)
	var ec uint32
	_ = windows.GetExitCodeProcess(t.hProc, &ec)
	code := int(ec)
	t.mu.Lock()
	t.exited = true
	t.exitCode = &code
	t.mu.Unlock()
	_ = windows.CloseHandle(t.hProc)
	t.hProc = 0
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
	_, err := t.inWrite.Write([]byte(text))
	return err
}

func (t *Terminal) Resize(rows, cols int) error {
	if !t.Running() || t.hPC == 0 {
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
	sz := coord{X: int16(cols), Y: int16(rows)}
	packedSz := uintptr(uint32(uint16(sz.X)) | (uint32(uint16(sz.Y)) << 16))
	r1, _, err := procResizePseudoConsole.Call(uintptr(t.hPC), packedSz)
	if r1 != 0 {
		return fmt.Errorf("ResizePseudoConsole failed: %v", err)
	}
	return nil
}

func (t *Terminal) Close() {
	t.mu.Lock()
	hPC := t.hPC
	t.hPC = 0
	hProc := t.hProc
	t.mu.Unlock()

	if hProc != 0 {
		_ = windows.TerminateProcess(hProc, 1)
	}
	if t.inWrite != nil {
		_ = t.inWrite.Close()
	}
	if hPC != 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
	}
	if t.outRead != nil {
		_ = t.outRead.Close()
	}
}
