package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
)

const (
	DefaultTimeoutS = 15.0
	MaxReadBytes    = 64 * 1024
	MaxReturnChars  = 1000
)

type HookSpec struct {
	Command  string
	TimeoutS float64
}

func parseHooks(raw any) []HookSpec {
	var items []any
	switch v := raw.(type) {
	case string, map[string]any:
		items = []any{v}
	case []any:
		items = v
	default:
		return nil
	}
	var out []HookSpec
	for _, item := range items {
		switch x := item.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				out = append(out, HookSpec{Command: x, TimeoutS: DefaultTimeoutS})
			}
		case map[string]any:
			cmd, _ := x["command"].(string)
			if strings.TrimSpace(cmd) == "" {
				continue
			}
			ts := DefaultTimeoutS
			if tVal, ok := x["timeout_s"].(float64); ok && tVal > 0 {
				ts = tVal
			}
			if ts < 1.0 {
				ts = 1.0
			}
			if ts > 120.0 {
				ts = 120.0
			}
			out = append(out, HookSpec{Command: cmd, TimeoutS: ts})
		}
	}
	return out
}

// RunEvent executes configured hooks for event from ~/.freehand/config.json.
// When blocking=true (pre_bash), a non-zero exit/timeout/error returns a non-empty block reason.
func RunEvent(event string, payload map[string]any, cwd string, blocking bool) string {
	settings := session.LoadSettings()
	hooksMap, _ := settings["hooks"].(map[string]any)
	if hooksMap == nil {
		return ""
	}
	specs := parseHooks(hooksMap[event])
	if len(specs) == 0 {
		return ""
	}

	fullPayload := map[string]any{"event": event, "cwd": cwd}
	for k, v := range payload {
		fullPayload[k] = v
	}
	stdinBytes, _ := json.Marshal(fullPayload)

	for _, spec := range specs {
		reason := runOneHook(spec, stdinBytes, cwd, blocking)
		if blocking && reason != "" {
			return reason
		}
	}
	return ""
}

func runOneHook(spec HookSpec, stdinBytes []byte, cwd string, blocking bool) string {
	// Use TemporaryFiles instead of pipes so background children spawned by hooks cannot hold EOF open.
	inFile, err := os.CreateTemp("", "fh-hook-in-*")
	if err != nil {
		if blocking {
			return err.Error()
		}
		return ""
	}
	defer os.Remove(inFile.Name())
	_, _ = inFile.Write(stdinBytes)
	_, _ = inFile.Seek(0, 0)
	defer inFile.Close()

	outFile, err := os.CreateTemp("", "fh-hook-out-*")
	if err != nil {
		if blocking {
			return err.Error()
		}
		return ""
	}
	defer os.Remove(outFile.Name())
	defer outFile.Close()

	errFile, err := os.CreateTemp("", "fh-hook-err-*")
	if err != nil {
		if blocking {
			return err.Error()
		}
		return ""
	}
	defer os.Remove(errFile.Name())
	defer errFile.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(spec.TimeoutS*float64(time.Second)))
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd.exe", "/c", spec.Command)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", spec.Command)
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Stdin = inFile
	cmd.Stdout = outFile
	cmd.Stderr = errFile

	runErr := cmd.Run()
	if !blocking || runErr == nil {
		return ""
	}
	if ctx.Err() == context.DeadlineExceeded {
		return "hook timed out"
	}

	readTrunc := func(f *os.File) string {
		_, _ = f.Seek(0, 0)
		buf := make([]byte, MaxReadBytes)
		n, _ := f.Read(buf)
		s := strings.TrimSpace(string(bytes.ToValidUTF8(buf[:n], []byte("\ufffd"))))
		if len(s) > MaxReturnChars {
			s = s[:MaxReturnChars]
		}
		return s
	}
	if msg := readTrunc(errFile); msg != "" {
		return msg
	}
	if msg := readTrunc(outFile); msg != "" {
		return msg
	}
	return runErr.Error()
}

// Attach wires on_session_start, pre_bash, and post_bash hooks onto agent.
func Attach(agent *fhruntime.Agent, sessionDir, cwd string) {
	sid := filepath.Base(sessionDir)
	RunEvent("on_session_start", map[string]any{"session": sid}, cwd, false)
	agent.PreBashHook = func(cmd string) string {
		return RunEvent("pre_bash", map[string]any{"session": sid, "command": cmd}, cwd, true)
	}
	agent.PostBashHook = func(cmd string, exitCode int, durS float64) {
		RunEvent("post_bash", map[string]any{
			"session":    sid,
			"command":    cmd,
			"exit_code":  exitCode,
			"duration_s": durS,
		}, cwd, false)
	}
}
