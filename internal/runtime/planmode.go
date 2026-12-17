package runtime

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// PlanMode reports whether this agent session is currently in read-only Plan Mode.
func (a *Agent) PlanMode() bool {
	return CfgBool(a.CfgSnapshot(), "plan_mode", false)
}

// SetPlanMode toggles read-only Plan Mode in the agent's live config.
func (a *Agent) SetPlanMode(on bool) {
	a.SetCfg("plan_mode", on)
}

// PlanFilePath returns the dedicated markdown plan file path ($NOWT_PLAN_FILE).
// Defaults to <sessionDir>/plan.md so git status stays clean unless overridden via plan_file.
func (a *Agent) PlanFilePath() string {
	cfg := a.CfgSnapshot()
	raw := strings.TrimSpace(CfgString(cfg, "plan_file", ""))
	if raw == "" {
		return filepath.Join(a.Root, "plan.md")
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	workdir := CfgString(cfg, "workdir", ".")
	return filepath.Clean(filepath.Join(workdir, raw))
}

// PlanModeNote returns the concise turn-level instruction injected while in Plan Mode.
func (a *Agent) PlanModeNote() string {
	return fmt.Sprintf(
		"[harness: plan mode] Read-only on the repository. Explore and design only — do NOT modify repo files or run mutating commands. To write or update a detailed plan, write only to $NOWT_PLAN_FILE (%s), e.g. cat <<'EOF' > \"$NOWT_PLAN_FILE\". Keep chat replies concise and wait for the user to switch to Build mode.",
		a.PlanFilePath(),
	)
}

var (
	heredocHeaderRe = regexp.MustCompile(`(?i)^\s*cat\s+(?:<<-?\s*['"]?([A-Za-z0-9_]+)['"]?\s*(>>?)\s*(\S+)|(>>?)\s*(\S+)\s*<<-?\s*['"]?([A-Za-z0-9_]+)['"]?)\s*$`)
	simpleWriteRe   = regexp.MustCompile(`(?i)^\s*(?:printf|echo)\s+[^;|&` + "`" + `$()]+?(>>?)\s*(\S+)\s*$`)
	redirCheckRe    = regexp.MustCompile(`(^|[^0-9&>])(>>?)\s*([^\s;|&]+)`)
	cmdSplitRe      = regexp.MustCompile(`\s*(?:&&|\|\||[;|\n])\s*`)
	subshellTokenRe = regexp.MustCompile(`\$\([^)]*\)`)
)

// isStandalonePlanWrite reports whether cmdText is a single unchained write/append
// strictly targeting $NOWT_PLAN_FILE (or the resolved planPath).
func isStandalonePlanWrite(cmdText, planPath, workdir string) bool {
	norm := strings.ReplaceAll(cmdText, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	first := strings.TrimSpace(lines[0])
	if first == "" {
		return false
	}
	if m := heredocHeaderRe.FindStringSubmatch(first); m != nil {
		delim := m[1]
		target := m[3]
		if delim == "" {
			target = m[5]
			delim = m[6]
		}
		if !isPlanTarget(target, planPath, workdir) {
			return false
		}
		termIdx := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == delim {
				termIdx = i
				break
			}
		}
		if termIdx < 0 {
			return false
		}
		for i := termIdx + 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) != "" {
				return false
			}
		}
		return true
	}
	if len(lines) == 1 {
		if m := simpleWriteRe.FindStringSubmatch(first); m != nil {
			return isPlanTarget(m[2], planPath, workdir)
		}
	}
	return false
}

func isPlanTarget(rawTarget, planPath, workdir string) bool {
	t := strings.TrimSpace(rawTarget)
	t = strings.Trim(t, `"'`)
	if t == "" {
		return false
	}
	if t == "$NOWT_PLAN_FILE" || t == "${NOWT_PLAN_FILE}" || strings.EqualFold(t, "$env:NOWT_PLAN_FILE") {
		return true
	}
	if planPath == "" {
		return false
	}
	cleanPlan := filepath.Clean(planPath)
	cand := t
	if !filepath.IsAbs(cand) && workdir != "" {
		cand = filepath.Join(workdir, cand)
	}
	return filepath.Clean(cand) == cleanPlan
}

var (
	blockedCommands = map[string]bool{
		"rm": true, "rmdir": true, "mv": true, "cp": true, "touch": true,
		"mkdir": true, "chmod": true, "chown": true, "chgrp": true, "ln": true,
		"dd": true, "truncate": true, "tee": true, "install": true, "patch": true,
		"apply_patch": true, "sponge": true, "mktemp": true,
		"set-content": true, "add-content": true, "out-file": true,
		"new-item": true, "remove-item": true, "move-item": true,
		"copy-item": true, "rename-item": true, "clear-content": true,
		"ni": true, "ri": true, "mi": true, "cpi": true, "del": true, "erase": true, "rd": true,
	}
	blockedGitSubs = map[string]bool{
		"add": true, "am": true, "apply": true, "checkout": true, "cherry-pick": true,
		"clean": true, "commit": true, "init": true, "merge": true, "mv": true,
		"pull": true, "push": true, "rebase": true, "reset": true, "restore": true,
		"revert": true, "rm": true, "stash": true, "switch": true, "tag": true,
	}
)

// CheckPlanModeCommand blocks mutating shell commands while in Plan Mode,
// allowing read-only inspection and standalone writes strictly to $NOWT_PLAN_FILE.
func CheckPlanModeCommand(cmdText, planPath, workdir string) string {
	trimmed := strings.TrimSpace(cmdText)
	if trimmed == "" {
		return ""
	}
	if isStandalonePlanWrite(trimmed, planPath, workdir) {
		return ""
	}

	const blockMsg = "plan mode is read-only: blocked mutating command (switch to Build with Shift+Tab or /build, or write plans only to $NOWT_PLAN_FILE)"

	// Block output redirections unless harmless (/dev/null, nul, or fd dupes like 2>&1).
	for _, m := range redirCheckRe.FindAllStringSubmatch(trimmed, -1) {
		target := strings.Trim(m[3], `"'`)
		if target == "/dev/null" || strings.EqualFold(target, "nul") || strings.HasPrefix(target, "&") {
			continue
		}
		return blockMsg
	}

	checkSegments := func(src string) bool {
		for _, seg := range cmdSplitRe.Split(src, -1) {
			fields := strings.Fields(seg)
			i := 0
			for i < len(fields) && strings.Contains(fields[i], "=") && !strings.HasPrefix(fields[i], "-") {
				i++
			}
			if i >= len(fields) {
				continue
			}
			cmd := strings.ToLower(filepath.Base(strings.Trim(fields[i], `"'`)))
			args := fields[i+1:]
			if blockedCommands[cmd] {
				return true
			}
			switch cmd {
			case "sed", "perl":
				for _, a := range args {
					if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
						return true
					}
				}
			case "git":
				sub := firstGitSubcommand(args)
				if blockedGitSubs[sub] {
					return true
				}
				if sub == "branch" {
					for _, a := range args {
						if a == "-d" || a == "-D" || a == "-m" || a == "-M" || a == "--delete" || a == "--move" {
							return true
						}
					}
				}
			case "npm", "pnpm", "yarn":
				if len(args) > 0 {
					sub := strings.ToLower(args[0])
					if sub == "install" || sub == "i" || sub == "ci" || sub == "add" || sub == "remove" || sub == "uninstall" || sub == "update" || sub == "up" {
						return true
					}
				}
			case "pip", "pip3":
				if len(args) > 0 {
					sub := strings.ToLower(args[0])
					if sub == "install" || sub == "uninstall" {
						return true
					}
				}
			case "go":
				if len(args) > 0 {
					sub := strings.ToLower(args[0])
					if sub == "get" || sub == "install" {
						return true
					}
					if sub == "mod" && len(args) > 1 && strings.ToLower(args[1]) == "tidy" {
						return true
					}
				}
			case "cargo":
				if len(args) > 0 {
					sub := strings.ToLower(args[0])
					if sub == "add" || sub == "install" || sub == "remove" {
						return true
					}
				}
			}
		}
		return false
	}

	if checkSegments(trimmed) {
		return blockMsg
	}
	for _, sub := range subshellTokenRe.FindAllString(trimmed, -1) {
		inner := strings.TrimSuffix(strings.TrimPrefix(sub, "$("), ")")
		if checkSegments(inner) {
			return blockMsg
		}
	}
	return ""
}

func firstGitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return strings.ToLower(a)
	}
	return ""
}
