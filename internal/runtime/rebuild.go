package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"
)

// RebuildResult reports the outcome of a local source rebuild.
type RebuildResult struct {
	BackupPath string
	NewPath    string
	Skipped    bool
}

// RebuildSelf rebuilds the nowt binary from the current source tree and installs it
// alongside the running executable. On Windows the running exe cannot be overwritten,
// so it is first renamed to nowt-<date-time>.exe (the running process keeps executing
// from the renamed file); the freshly built binary takes the original name and is used
// on the next start. On other platforms the binary is replaced in place via a rename.
//
// Options allow tests to redirect paths; zero values use the running executable and
// locate the module root from it (or the working directory).
func RebuildSelf(ctx context.Context, opts SelfUpdateOptions) (*RebuildResult, error) {
	exePath := opts.ExecPath
	if strings.TrimSpace(exePath) == "" {
		p, err := resolveExecutablePath("")
		if err != nil {
			return nil, fmt.Errorf("locate running executable: %w", err)
		}
		exePath = p
	}
	moduleRoot, err := findNowtModuleRoot(exePath)
	if err != nil {
		return nil, err
	}

	stamp := time.Now().Format("20060102-150405")
	ext := filepath.Ext(exePath)
	stem := strings.TrimSuffix(exePath, ext)
	backupPath := fmt.Sprintf("%s-%s%s", stem, stamp, ext)

	// Record the environment for the build; tests pin GOOS/GOARCH if provided.
	env := os.Environ()
	if opts.GOOS != "" {
		env = setEnv(env, "GOOS", opts.GOOS)
	} else {
		env = setEnv(env, "GOOS", goruntime.GOOS)
	}
	if opts.GOARCH != "" {
		env = setEnv(env, "GOARCH", opts.GOARCH)
	} else {
		env = setEnv(env, "GOARCH", goruntime.GOARCH)
	}
	env = setEnv(env, "CGO_ENABLED", "0")

	ldflags := "-X nowt/internal/runtime.Version=" + Version
	if goruntime.GOOS != "windows" {
		ldflags = "-s -w " + ldflags
	}

	renamed := false
	if _, statErr := os.Stat(exePath); statErr == nil {
		if err := os.Rename(exePath, backupPath); err != nil {
			return nil, fmt.Errorf("rename running binary to %s: %w", backupPath, err)
		}
		renamed = true
	}

	out, buildErr := runGoBuild(ctx, moduleRoot, exePath, ldflags, env)
	if buildErr != nil {
		if renamed {
			_ = os.Rename(backupPath, exePath)
		}
		return nil, fmt.Errorf("go build failed in %s: %v\n%s", moduleRoot, buildErr, strings.TrimSpace(string(out)))
	}

	return &RebuildResult{BackupPath: backupPath, NewPath: exePath}, nil
}

// findNowtModuleRoot walks up from the executable (and cwd) to the directory whose
// go.mod declares `module nowt`.
func findNowtModuleRoot(exePath string) (string, error) {
	var starts []string
	if exePath != "" {
		starts = append(starts, filepath.Dir(exePath))
	}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	for _, start := range starts {
		dir := start
		for {
			raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
			if err == nil && strings.Contains(string(raw), "module nowt") {
				return dir, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", fmt.Errorf("could not find the nowt source tree (go.mod with `module nowt`) above %s or the working directory", filepath.Dir(exePath))
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			out = append(out, prefix+value)
			replaced = true
			continue
		}
		out = append(out, e)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// runGoBuild runs `go build` for the nowt module. It is a package variable so tests
// can exercise the rename/restore paths without invoking the real toolchain.
var runGoBuild = func(ctx context.Context, moduleRoot, outPath, ldflags string, env []string) ([]byte, error) {
	build := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", outPath, "./cmd/nowt")
	build.Dir = moduleRoot
	build.Env = env
	return build.CombinedOutput()
}
