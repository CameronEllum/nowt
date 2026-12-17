package runtime

import (
	"os"
	"path"
	"runtime"
	"strings"
)

var coreEnvPOSIX = map[string]bool{
	"HOME": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
	"LOGNAME": true, "PATH": true, "SHELL": true, "TERM": true,
	"TMPDIR": true, "USER": true, "TZ": true,
	"NOWT_HOME": true, "NOWT_SESSION": true, "NOWT_PLAN_FILE": true,
}

var coreEnvWindows = map[string]bool{
	"SYSTEMROOT": true, "COMSPEC": true, "WINDIR": true, "PATHEXT": true,
	"TEMP": true, "TMP": true, "USERPROFILE": true, "APPDATA": true,
	"LOCALAPPDATA": true, "PROGRAMFILES": true, "PROGRAMFILES(X86)": true,
	"COMMONPROGRAMFILES": true, "SYSTEMDRIVE": true,
}

var DefaultEnvExcludes = []string{"*KEY*", "*SECRET*", "*TOKEN*"}

// FilterEnv applies shell_environment_policy to environ ("KEY=VAL" or map) and returns "KEY=VAL" pairs.
func FilterEnv(base map[string]string, policy any) []string {
	if base == nil {
		base = EnvironMap()
	}
	pol, ok := policy.(map[string]any)
	if !ok || len(pol) == 0 {
		return mapToEnviron(base)
	}

	inherit := strings.ToLower(CfgString(pol, "inherit", "all"))
	out := make(map[string]string)
	switch inherit {
	case "none":
		// start empty
	case "core":
		for k, v := range base {
			up := strings.ToUpper(k)
			if coreEnvPOSIX[up] || (runtime.GOOS == "windows" && coreEnvWindows[up]) {
				out[k] = v
			}
		}
	default: // "all"
		for k, v := range base {
			out[k] = v
		}
	}

	var excludes []string
	if ignoreDef, exists := pol["ignore_default_excludes"]; exists {
		if b, ok := ignoreDef.(bool); ok && !b {
			excludes = append(excludes, DefaultEnvExcludes...)
		}
	}
	if rawExcl, ok := pol["exclude"].([]any); ok {
		for _, item := range rawExcl {
			if s, ok := item.(string); ok && s != "" {
				excludes = append(excludes, s)
			}
		}
	}
	for k := range out {
		for _, pat := range excludes {
			if matchGlobCI(pat, k) {
				delete(out, k)
				break
			}
		}
	}

	if rawInc, ok := pol["include_only"].([]any); ok && len(rawInc) > 0 {
		var includes []string
		for _, item := range rawInc {
			if s, ok := item.(string); ok && s != "" {
				includes = append(includes, s)
			}
		}
		if len(includes) > 0 {
			for k := range out {
				keep := false
				for _, pat := range includes {
					if matchGlobCI(pat, k) {
						keep = true
						break
					}
				}
				if !keep {
					delete(out, k)
				}
			}
		}
	}

	if rawSet, ok := pol["set"].(map[string]any); ok {
		for k, v := range rawSet {
			if k != "" && v != nil {
				out[k] = toString(v)
			}
		}
	}

	return mapToEnviron(out)
}

func matchGlobCI(pattern, value string) bool {
	ok, err := path.Match(strings.ToUpper(pattern), strings.ToUpper(value))
	return err == nil && ok
}

func EnvironMap() map[string]string {
	env := os.Environ()
	m := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}
	return m
}

func mapToEnviron(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	default:
		return ""
	}
}
