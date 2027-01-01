package attachments

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
)

// WithinRoots reports whether resolved sits inside any of the given root directories
// (after symlink resolution). Roots that cannot be resolved are skipped.
func WithinRoots(resolved string, roots ...string) bool {
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		absR, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, rErr := filepath.Rel(absR, resolved)
		if rErr != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// ResolvePath turns a raw path or file:// URI into an absolute, symlink-resolved
// path, resolving relative input against workdir.
func ResolvePath(raw, workdir string) (string, error) {
	p, err := platform.ParseFileURLOrPath(raw)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) && workdir != "" {
		p = filepath.Join(workdir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("no such file: %s", raw)
	}
	return resolved, nil
}

// LooksLikeImage reports whether raw names an existing regular file whose leading
// bytes sniff as an image. It reads at most the header, so it is safe to call from
// the UI loop before committing to a full read.
func LooksLikeImage(raw, workdir string) bool {
	resolved, err := ResolvePath(raw, workdir)
	if err != nil {
		return false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(resolved)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if n <= 0 {
		return false
	}
	return fhruntime.ImageMIME(head[:n]) != ""
}

// FromPath reads an image file and runs it through Prepare. Allowed roots default to
// workdir and the session directory; pass extra roots (for example temporary
// directories or related worktrees) as needed.
func FromPath(raw, workdir string, budget int, roots ...string) ([]byte, string, string, error) {
	resolved, err := ResolvePath(raw, workdir)
	if err != nil {
		return nil, "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", "", fmt.Errorf("no such file: %s", raw)
	}
	allowed := append([]string{workdir}, roots...)
	if !WithinRoots(resolved, allowed...) {
		return nil, "", "", fmt.Errorf("%s is outside the project", filepath.Base(resolved))
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, "", "", err
	}
	prep, mime, err := Prepare(data, filepath.Base(resolved), budget)
	if err != nil {
		return nil, "", "", err
	}
	return prep, mime, filepath.Base(resolved), nil
}