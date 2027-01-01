package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"nowt/internal/platform"
)

const MaxInstructionChars = 40_000

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Skill describes a discovered Agent Skill (SKILL.md).
type Skill struct {
	Name                   string `json:"name"`
	Description            string `json:"description"`
	Path                   string `json:"path"`
	DisableModelInvocation bool   `json:"disable_model_invocation,omitempty"`
}

// DiscoverSkills searches ~/.agents/skills, ~/.nowt/skills, and (when project=true) repo/cwd .agents/skills and .nowt/skills.
func DiscoverSkills(cwd string, project bool) []Skill {
	var roots []string
	if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
		roots = append(roots, filepath.Join(homeDir, ".agents", "skills"))
	}
	roots = append(roots, filepath.Join(platform.NowtHome(), "skills"))
	if project && cwd != "" {
		if gr := GitRoot(cwd); gr != "" && gr != cwd {
			roots = append(roots, filepath.Join(gr, ".agents", "skills"), filepath.Join(gr, ".nowt", "skills"))
		}
		roots = append(roots, filepath.Join(cwd, ".agents", "skills"), filepath.Join(cwd, ".nowt", "skills"))
	}

	byName := map[string]Skill{}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			skillFile := filepath.Join(root, entry.Name(), "SKILL.md")
			raw, err := os.ReadFile(skillFile)
			if err != nil {
				continue
			}
			if len(raw) > 8000 {
				raw = raw[:8000]
			}
			fm := parseFrontMatter(string(raw))
			name := strings.ToLower(strings.TrimSpace(fm["name"]))
			if name == "" {
				name = strings.ToLower(entry.Name())
			}
			if !skillNameRe.MatchString(name) {
				continue
			}
			desc := strings.TrimSpace(fm["description"])
			disableVal := strings.ToLower(strings.TrimSpace(fm["disable-model-invocation"]))
			disabled := disableVal == "true" || disableVal == "yes" || disableVal == "1"
			byName[name] = Skill{
				Name:                   name,
				Description:            desc,
				Path:                   skillFile,
				DisableModelInvocation: disabled,
			}
		}
	}

	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Skill, 0, len(names))
	for _, n := range names {
		out = append(out, byName[n])
	}
	return out
}

func parseFrontMatter(text string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for i := 1; i < len(lines); i++ {
		ln := lines[i]
		if strings.TrimSpace(ln) == "---" {
			break
		}
		if k, v, ok := strings.Cut(ln, ":"); ok {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.TrimSpace(v)
			val = strings.Trim(val, `"'`)
			out[key] = val
		}
	}
	return out
}

// OwnCommand returns the current executable path quoted safely for shell commands.
func OwnCommand() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "nowt"
	}
	// After a local rebuild the running exe was renamed to nowt-YYYYMMDD-HHMMSS.exe; the
	// canonical name is the freshly built binary, so prefer it for `nowt mcp ...` commands.
	if canon := canonicalExePath(exe); canon != "" {
		exe = canon
	}
	if strings.ContainsAny(exe, " \t\"") {
		return `"` + exe + `"`
	}
	return exe
}

// canonicalExePath maps a timestamped rebuild backup (nowt-20260101-120000.exe) to the
// sibling nowt.exe if it exists; otherwise returns "".
func canonicalExePath(exe string) string {
	base := filepath.Base(exe)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	// stem ends with -YYYYMMDD-HHMMSS (16 chars incl. both dashes)
	if len(stem) < 17 {
		return ""
	}
	tail := stem[len(stem)-16:]
	if tail[0] != '-' {
		return ""
	}
	for i, ch := range tail[1:] {
		if i == 8 {
			if ch != '-' {
				return ""
			}
			continue
		}
		if ch < '0' || ch > '9' {
			return ""
		}
	}
	canon := filepath.Join(filepath.Dir(exe), stem[:len(stem)-16]+ext)
	if _, err := os.Stat(canon); err != nil {
		return ""
	}
	return canon
}

// ContextBlock builds the <context>...\n</context>\n\n prefix prepended to the first user message.
func ContextBlock(cwd string, project bool, mcpNames []string, shellSpec platform.ShellSpec) string {
	var b strings.Builder
	b.WriteString("<context>\n")

	// 1. <environment>
	osLabel := runtime.GOOS
	if osLabel == "darwin" {
		osLabel = "macOS"
	}
	b.WriteString("<environment>\n")
	if cwd != "" {
		fmt.Fprintf(&b, "cwd: %s\n", cwd)
	}
	fmt.Fprintf(&b, "os: %s/%s\n", osLabel, runtime.GOARCH)
	fmt.Fprintf(&b, "shell: %s\n", shellSpec.EnvSummary())
	fmt.Fprintf(&b, "date: %s\n", time.Now().Format("2006-01-02"))
	if gr := GitRoot(cwd); gr != "" {
		fmt.Fprintf(&b, "git repository: %s\n", gr)
	}
	b.WriteString("</environment>\n")

	// 2. <user_instructions>
	if userPath := UserFile(); userPath != "" {
		if raw, err := os.ReadFile(userPath); err == nil {
			txt := strings.TrimSpace(string(raw))
			if txt != "" {
				if len(txt) > MaxInstructionChars {
					txt = txt[:MaxInstructionChars] + "\n...[truncated]"
				}
				fmt.Fprintf(&b, "<user_instructions path=%q>\n%s\n</user_instructions>\n", userPath, txt)
			}
		}
	}

	// 3. <project_instructions> (only if trusted)
	if project && cwd != "" {
		for _, p := range projectInstructionPaths(cwd) {
			if raw, err := os.ReadFile(p); err == nil {
				txt := strings.TrimSpace(string(raw))
				if txt != "" {
					if len(txt) > MaxInstructionChars {
						txt = txt[:MaxInstructionChars] + "\n...[truncated]"
					}
					fmt.Fprintf(&b, "<project_instructions path=%q>\n%s\n</project_instructions>\n", p, txt)
				}
			}
		}
	}

	// 4. <skills>
	var activeSkills []Skill
	for _, sk := range DiscoverSkills(cwd, project) {
		if !sk.DisableModelInvocation {
			activeSkills = append(activeSkills, sk)
		}
	}
	if len(activeSkills) > 0 {
		b.WriteString("<skills>\n")
		b.WriteString("When a task matches a skill below, read its SKILL.md first and follow its instructions:\n")
		for _, sk := range activeSkills {
			fmt.Fprintf(&b, "- %s: %s (%s)\n", sk.Name, sk.Description, sk.Path)
		}
		b.WriteString("</skills>\n")
	}

	// 5. <mcp_servers>
	if len(mcpNames) == 0 {
		s := LoadSettings()
		if rawMCP, ok := s["mcp_servers"].(map[string]any); ok {
			for name := range rawMCP {
				mcpNames = append(mcpNames, name)
			}
			sort.Strings(mcpNames)
		}
	}
	if len(mcpNames) > 0 {
		b.WriteString(MCPContextNote(mcpNames, OwnCommand()+" mcp"))
		b.WriteString("\n")
	}

	b.WriteString("</context>\n\n")
	return b.String()
}

// MCPContextNote formats the <mcp_servers> snippet injected into context_block or refresh notes.
func MCPContextNote(names []string, cmdPrefix string) string {
	if len(names) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<mcp_servers>\n")
	fmt.Fprintf(&b, "Configured MCP servers: %s\n", strings.Join(names, ", "))
	fmt.Fprintf(&b, "Inspect tools: `%s tools <server> [tool]`\n", cmdPrefix)
	fmt.Fprintf(&b, "Call a tool: `%s call <server> <tool> '<json-args>'`\n", cmdPrefix)
	b.WriteString("</mcp_servers>")
	return b.String()
}

func projectInstructionPaths(cwd string) []string {
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		absCwd = cwd
	}
	root := GitRoot(absCwd)
	if root == "" {
		root = absCwd
	}

	// Walk from root down to absCwd, outermost first.
	var dirs []string
	cur := absCwd
	for {
		dirs = append(dirs, cur)
		if cur == root {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		if root != absCwd {
			rel, rErr := filepath.Rel(root, parent)
			if rErr != nil || strings.HasPrefix(rel, "..") {
				break
			}
		} else {
			break
		}
		cur = parent
	}
	// Reverse so outermost comes first
	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}

	var out []string
	for _, d := range dirs {
		agents := filepath.Join(d, "AGENTS.md")
		if info, err := os.Stat(agents); err == nil && !info.IsDir() {
			out = append(out, agents)
			continue
		}
		claude := filepath.Join(d, "CLAUDE.md")
		if info, err := os.Stat(claude); err == nil && !info.IsDir() {
			out = append(out, claude)
		}
	}
	return out
}

// HasUntrustedProjectFiles reports whether cwd contains AGENTS.md, CLAUDE.md, or project skills.
func HasUntrustedProjectFiles(cwd string) bool {
	if cwd == "" {
		return false
	}
	if len(projectInstructionPaths(cwd)) > 0 {
		return true
	}
	globalCount := len(DiscoverSkills(cwd, false))
	withProjCount := len(DiscoverSkills(cwd, true))
	return withProjCount > globalCount
}
