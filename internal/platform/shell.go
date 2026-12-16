package platform

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ShellKind identifies the resolved command shell flavor.
type ShellKind string

const (
	ShellBash       ShellKind = "bash"
	ShellPowerShell ShellKind = "powershell"
	ShellCmd        ShellKind = "cmd"
)

// ShellSpec describes the single shell tool configured for FreeHand.
type ShellSpec struct {
	Mode       string    // "auto", "bash", "pwsh", "powershell", "cmd", or path
	Kind       ShellKind // "bash", "powershell", "cmd"
	Name       string    // Display name (e.g. "bash", "pwsh", "powershell", "cmd")
	Executable string    // Resolved binary path or name
	ToolName   string    // "bash" when POSIX bash, "shell" when PowerShell/cmd
}

// IsPOSIX reports whether the shell uses POSIX bash -lc semantics.
func (s ShellSpec) IsPOSIX() bool {
	return s.Kind == ShellBash
}

// CommandArgs returns the argv slice for executing cmd in this shell.
func (s ShellSpec) CommandArgs(cmd string) []string {
	switch s.Kind {
	case ShellPowerShell:
		return []string{s.Executable, "-NoProfile", "-NonInteractive", "-Command", cmd}
	case ShellCmd:
		return []string{s.Executable, "/d", "/s", "/c", cmd}
	default:
		return []string{s.Executable, "-lc", cmd}
	}
}

// PromptLine returns the Tool line for prompt.md.
func (s ShellSpec) PromptLine() string {
	switch s.Kind {
	case ShellPowerShell:
		return fmt.Sprintf("Tool: %s (%s).", s.ToolName, s.Name)
	case ShellCmd:
		return fmt.Sprintf("Tool: %s (cmd).", s.ToolName)
	default:
		return "Tool: bash."
	}
}

// EnvSummary returns the shell description for <environment> in context_block.
func (s ShellSpec) EnvSummary() string {
	switch s.Kind {
	case ShellPowerShell:
		return fmt.Sprintf("%s (commands run in %s -NoProfile -NonInteractive -Command)", s.Name, s.Name)
	case ShellCmd:
		return "cmd.exe (commands run in cmd.exe /d /s /c)"
	default:
		return fmt.Sprintf("%s (commands run in bash -lc)", s.Name)
	}
}

// ToolDescription returns the tool description sent to the model.
func (s ShellSpec) ToolDescription(user, workdir string) string {
	switch s.Kind {
	case ShellPowerShell:
		return fmt.Sprintf(
			"Run a PowerShell command (%s -NoProfile -NonInteractive -Command) as %s in %s. "+
				"Returns combined stdout+stderr and the exit code; the process tree is killed after timeout_s seconds (default from config.json). "+
				"For a job that should keep running, start it detached and log to a file using Start-Process with redirected output, then read the log later.",
			s.Name, user, workdir,
		)
	case ShellCmd:
		return fmt.Sprintf(
			"Run a Windows Command Prompt command (cmd.exe /d /s /c) as %s in %s. "+
				"Returns combined stdout+stderr and the exit code; the process tree is killed after timeout_s seconds (default from config.json).",
			user, workdir,
		)
	default:
		return fmt.Sprintf(
			"Run a bash command (bash -lc) as %s in the workdir from config.json. "+
				"Returns combined stdout+stderr and the exit code; the process group is killed after timeout_s seconds (default from config.json). "+
				"For a job that should keep running, start it detached and log to a file: nohup CMD > LOG 2>&1 &  then read LOG later.",
			user,
		)
	}
}

// ResolveShell resolves the shell mode ("auto", "bash", "pwsh", "powershell", "cmd", or explicit path).
func ResolveShell(mode string) (ShellSpec, error) {
	m := strings.TrimSpace(mode)
	if m == "" {
		m = "auto"
	}
	lower := strings.ToLower(m)

	if lower == "auto" {
		if runtime.GOOS == "windows" {
			if p, err := exec.LookPath("pwsh"); err == nil {
				return ShellSpec{Mode: "auto", Kind: ShellPowerShell, Name: "pwsh", Executable: p, ToolName: "shell"}, nil
			}
			if p, err := exec.LookPath("powershell"); err == nil {
				return ShellSpec{Mode: "auto", Kind: ShellPowerShell, Name: "powershell", Executable: p, ToolName: "shell"}, nil
			}
			if p, err := exec.LookPath("cmd"); err == nil {
				return ShellSpec{Mode: "auto", Kind: ShellCmd, Name: "cmd", Executable: p, ToolName: "shell"}, nil
			}
			return ShellSpec{Mode: "auto", Kind: ShellPowerShell, Name: "powershell", Executable: "powershell.exe", ToolName: "shell"}, nil
		}
		return resolveBash("auto")
	}

	switch lower {
	case "bash", "sh":
		return resolveBash(lower)
	case "pwsh":
		p, err := exec.LookPath("pwsh")
		if err != nil {
			return ShellSpec{}, fmt.Errorf("pwsh not found on PATH: %w", err)
		}
		return ShellSpec{Mode: "pwsh", Kind: ShellPowerShell, Name: "pwsh", Executable: p, ToolName: "shell"}, nil
	case "powershell":
		p, err := exec.LookPath("powershell")
		if err != nil {
			if p2, err2 := exec.LookPath("pwsh"); err2 == nil {
				return ShellSpec{Mode: "powershell", Kind: ShellPowerShell, Name: "pwsh", Executable: p2, ToolName: "shell"}, nil
			}
			return ShellSpec{}, fmt.Errorf("powershell not found on PATH: %w", err)
		}
		return ShellSpec{Mode: "powershell", Kind: ShellPowerShell, Name: "powershell", Executable: p, ToolName: "shell"}, nil
	case "cmd", "cmd.exe":
		p, err := exec.LookPath("cmd")
		if err != nil {
			p = "cmd.exe"
		}
		return ShellSpec{Mode: "cmd", Kind: ShellCmd, Name: "cmd", Executable: p, ToolName: "shell"}, nil
	default:
		p, err := exec.LookPath(m)
		if err != nil {
			return ShellSpec{}, fmt.Errorf("shell %q not found: %w", m, err)
		}
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(p), ".exe"))
		switch base {
		case "pwsh", "powershell":
			return ShellSpec{Mode: m, Kind: ShellPowerShell, Name: base, Executable: p, ToolName: "shell"}, nil
		case "cmd":
			return ShellSpec{Mode: m, Kind: ShellCmd, Name: "cmd", Executable: p, ToolName: "shell"}, nil
		default:
			return ShellSpec{Mode: m, Kind: ShellBash, Name: base, Executable: p, ToolName: "bash"}, nil
		}
	}
}

func resolveBash(mode string) (ShellSpec, error) {
	if p, err := exec.LookPath("bash"); err == nil {
		return ShellSpec{Mode: mode, Kind: ShellBash, Name: "bash", Executable: p, ToolName: "bash"}, nil
	}
	if mode == "sh" || runtime.GOOS != "windows" {
		if p, err := exec.LookPath("sh"); err == nil {
			return ShellSpec{Mode: mode, Kind: ShellBash, Name: "sh", Executable: p, ToolName: "bash"}, nil
		}
	}
	if runtime.GOOS == "windows" {
		return ShellSpec{}, fmt.Errorf("bash not found on PATH (install Git Bash or WSL, or use --shell pwsh)")
	}
	return ShellSpec{Mode: mode, Kind: ShellBash, Name: "bash", Executable: "bash", ToolName: "bash"}, nil
}
