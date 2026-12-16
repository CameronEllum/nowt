package usercommands

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"freehand/internal/platform"
	"freehand/internal/session"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

type Command struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"` // "builtin" | "skill" | "command"
	Template    string `json:"-"`
}

var builtinPrompts = []Command{
	{
		Name:        "init",
		Description: "Write or improve AGENTS.md for this repository",
		Kind:        "builtin",
		Template:    "Inspect this repository and write (or improve) its AGENTS.md with accurate build/test commands, architecture notes, and coding conventions for future sessions.\n\n$ARGUMENTS",
	},
	{
		Name:        "review",
		Description: "Review uncommitted changes without editing files",
		Kind:        "builtin",
		Template:    "Review the uncommitted changes in this repository (git diff, staged changes, and untracked files). Report bugs, regressions, edge cases, and missing tests without editing any files.\n\n$ARGUMENTS",
	},
}

// Available returns all message-expanding slash commands for cwd (built-in prompts, skills, custom .md files),
// excluding names in taken.
func Available(cwd string, project bool, taken []string) []Command {
	takenSet := map[string]bool{}
	for _, t := range taken {
		takenSet[strings.ToLower(t)] = true
	}

	byName := map[string]Command{}
	for _, c := range builtinPrompts {
		if !takenSet[c.Name] {
			byName[c.Name] = c
		}
	}

	for _, sk := range session.DiscoverSkills(cwd, project) {
		if !nameRe.MatchString(sk.Name) || takenSet[sk.Name] {
			continue
		}
		desc := sk.Description
		if desc == "" {
			desc = "Use skill " + sk.Name
		}
		byName[sk.Name] = Command{
			Name:        sk.Name,
			Description: desc,
			Kind:        "skill",
			Template:    fmt.Sprintf("Use the `%s` skill: read %s first and follow it.\n\n$ARGUMENTS", sk.Name, sk.Path),
		}
	}

	var cmdDirs []string
	cmdDirs = append(cmdDirs, filepath.Join(platform.FreehandHome(), "commands"))
	if project && cwd != "" {
		if gr := session.GitRoot(cwd); gr != "" && gr != cwd {
			cmdDirs = append(cmdDirs, filepath.Join(gr, ".freehand", "commands"))
		}
		cmdDirs = append(cmdDirs, filepath.Join(cwd, ".freehand", "commands"))
	}

	for _, dir := range cmdDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
				continue
			}
			cmdName := strings.ToLower(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
			if !nameRe.MatchString(cmdName) || takenSet[cmdName] {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				continue
			}
			desc, body := parseCommandFile(string(raw))
			byName[cmdName] = Command{
				Name:        cmdName,
				Description: desc,
				Kind:        "command",
				Template:    body,
			}
		}
	}

	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Command, 0, len(names))
	for _, n := range names {
		out = append(out, byName[n])
	}
	return out
}

// Expand expands "/name [args]" into its prompt text, or returns "" if text does not match a known command.
func Expand(cwd, text string, project bool, taken []string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return ""
	}
	rest := trimmed[1:]
	name := rest
	args := ""
	if sp := strings.IndexAny(rest, " \t\n"); sp >= 0 {
		name = rest[:sp]
		args = strings.TrimSpace(rest[sp+1:])
	}
	name = strings.ToLower(name)
	for _, cmd := range Available(cwd, project, taken) {
		if cmd.Name == name {
			if strings.Contains(cmd.Template, "$ARGUMENTS") {
				return strings.TrimSpace(strings.ReplaceAll(cmd.Template, "$ARGUMENTS", args))
			}
			if args != "" {
				return strings.TrimSpace(cmd.Template) + "\n\n" + args
			}
			return strings.TrimSpace(cmd.Template)
		}
	}
	return ""
}

func parseCommandFile(raw string) (string, string) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	desc := ""
	body := norm
	if len(lines) >= 3 && strings.TrimSpace(lines[0]) == "---" {
		end := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				end = i
				break
			}
			if k, v, ok := strings.Cut(lines[i], ":"); ok && strings.EqualFold(strings.TrimSpace(k), "description") {
				desc = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		if end >= 0 {
			body = strings.Join(lines[end+1:], "\n")
		}
	}
	if desc == "" {
		for _, ln := range strings.Split(body, "\n") {
			if t := strings.TrimSpace(ln); t != "" {
				desc = strings.TrimLeft(t, "# ")
				if len(desc) > 100 {
					desc = desc[:100]
				}
				break
			}
		}
	}
	return desc, strings.TrimSpace(body)
}
