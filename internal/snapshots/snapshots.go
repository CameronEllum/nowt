package snapshots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"freehand/internal/platform"
	"freehand/internal/session"
)

const (
	MaxFileBytes = 1 << 20 // 1 MiB
	TimeoutS     = 30 * time.Second
)

var AlwaysLeftOut = []string{
	"node_modules/", ".venv/", "venv/", "__pycache__/", "*.pyc",
	".mypy_cache/", ".pytest_cache/", ".ruff_cache/", ".tox/", ".DS_Store",
}

type SnapshotError struct {
	Message string
}

func (e *SnapshotError) Error() string { return e.Message }

type SnapshotConflict struct {
	Paths []string
}

func (e *SnapshotConflict) Error() string {
	return fmt.Sprintf("files were modified externally since this turn: %s", strings.Join(e.Paths, ", "))
}

type Entry struct {
	Commit  string  `json:"commit"`
	Label   string  `json:"label"`
	Time    float64 `json:"time"`
	Owner   string  `json:"owner"`
	End     string  `json:"end,omitempty"`
	EndTime float64 `json:"end_time,omitempty"`
}

type FileChange struct {
	Status  string `json:"status"`
	Path    string `json:"path"`
	Binary  bool   `json:"binary,omitempty"`
	Added   int    `json:"added,omitempty"`
	Deleted int    `json:"deleted,omitempty"`
}

type DiffResult struct {
	Commit string       `json:"commit"`
	To     string       `json:"to"`
	Files  []FileChange `json:"files"`
	Patch  string       `json:"patch"`
	Cut    bool         `json:"cut"`
}

type OverwrittenRecord struct {
	Commit string
	Paths  []string
}

// Snapshots manages per-folder git plumbing checkpoints for /undo and rewind.
type Snapshots struct {
	SessionDir  string
	Workdir     string
	GitDir      string
	Disabled    string
	Overwritten *OverwrittenRecord

	mu             sync.Mutex
	ignoreCase     *bool
	timeouts       int
	initialized    bool
}

func NewSnapshots(sessionDir, workdir string) *Snapshots {
	absWork, err := filepath.Abs(workdir)
	if err != nil {
		absWork = workdir
	}
	if resolved, err := filepath.EvalSymlinks(absWork); err == nil {
		absWork = resolved
	}
	s := &Snapshots{
		SessionDir: sessionDir,
		Workdir:    absWork,
	}
	s.detectDisabled()
	if s.Disabled == "" {
		legacy := filepath.Join(sessionDir, "snapshots.git")
		if _, err := os.Stat(filepath.Join(legacy, "HEAD")); err == nil {
			s.GitDir = legacy
		} else {
			sum := sha256.Sum256([]byte(absWork))
			base := filepath.Base(absWork)
			if base == "" || base == "." || base == string(filepath.Separator) {
				base = "root"
			}
			s.GitDir = filepath.Join(platform.FreehandHome(), "snapshots", fmt.Sprintf("%s-%s", base, hex.EncodeToString(sum[:])[:16]))
		}
	}
	return s
}

func (s *Snapshots) detectDisabled() {
	if _, err := exec.LookPath("git"); err != nil {
		s.Disabled = "Undo is off because `git` is not installed."
		return
	}
	if s.Workdir == "" || s.Workdir == "/" || isDriveRoot(s.Workdir) {
		s.Disabled = "Undo is off at the filesystem root."
		return
	}
	if home, err := os.UserHomeDir(); err == nil {
		if absHome, err := filepath.EvalSymlinks(home); err == nil && absHome == s.Workdir {
			s.Disabled = "Undo is off in your home directory."
			return
		}
	}
}

func isDriveRoot(p string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	cleaned := filepath.Clean(p)
	return len(cleaned) == 3 && cleaned[1] == ':' && (cleaned[2] == '\\' || cleaned[2] == '/')
}

func (s *Snapshots) indexPath() string { return filepath.Join(s.SessionDir, "snapshots.json") }
func (s *Snapshots) lockPath() string  { return filepath.Join(s.GitDir, "freehand.lock") }

func (s *Snapshots) Entries() []Entry {
	raw, err := os.ReadFile(s.indexPath())
	if err != nil {
		return nil
	}
	var entries []Entry
	_ = json.Unmarshal(raw, &entries)
	return entries
}

func (s *Snapshots) saveEntries(entries []Entry) error {
	return session.AtomicWriteJSON(s.indexPath(), entries)
}

func (s *Snapshots) gitEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

func (s *Snapshots) gitArgs(withWorkTree bool, args ...string) []string {
	base := []string{
		"-c", "core.fsmonitor=false",
		"-c", "core.quotePath=false",
	}
	if s.ignoresCase() {
		base = append(base, "-c", "core.ignorecase=true")
	}
	base = append(base, "--git-dir="+s.GitDir)
	if withWorkTree {
		base = append(base, "--work-tree="+s.Workdir)
	}
	base = append(base,
		"-c", "user.name=freehand",
		"-c", "user.email=freehand@localhost",
		"-c", "commit.gpgsign=false",
	)
	return append(base, args...)
}

func (s *Snapshots) runGit(withWorkTree bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutS)
	defer cancel()
	fullArgs := s.gitArgs(withWorkTree, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = s.Workdir
	cmd.Env = s.gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		s.timeouts++
		if s.timeouts >= 2 {
			s.Disabled = "Undo turned off after repeated git timeouts."
		}
		return "", &SnapshotError{Message: "git snapshot timed out"}
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", &SnapshotError{Message: msg}
	}
	s.timeouts = 0
	return stdout.String(), nil
}

func (s *Snapshots) ignoresCase() bool {
	if s.ignoreCase != nil {
		return *s.ignoreCase
	}
	ic := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	s.ignoreCase = &ic
	return ic
}

func (s *Snapshots) ensureRepo() error {
	if s.Disabled != "" {
		return &SnapshotError{Message: s.Disabled}
	}
	if s.initialized {
		return nil
	}
	_ = platform.EnsurePrivateDir(s.GitDir)
	_ = platform.AtomicWriteFile(filepath.Join(s.GitDir, "workdir"), []byte(s.Workdir+"\n"), 0o600)
	if _, err := os.Stat(filepath.Join(s.GitDir, "HEAD")); err != nil {
		cmd := exec.Command("git", "init", "--bare", s.GitDir)
		cmd.Env = s.gitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			return &SnapshotError{Message: fmt.Sprintf("git init failed: %s", strings.TrimSpace(string(out)))}
		}
	}
	s.borrowObjects()
	s.ensureExclude()
	s.initialized = true
	return nil
}

func (s *Snapshots) borrowObjects() {
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "rev-parse", "--git-common-dir")
	cmd.Dir = s.Workdir
	cmd.Env = s.gitEnv()
	out, err := cmd.Output()
	if err != nil {
		return
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(s.Workdir, common)
	}
	objDir := filepath.Join(common, "objects")
	if info, err := os.Stat(objDir); err == nil && info.IsDir() {
		altPath := filepath.Join(s.GitDir, "objects", "info", "alternates")
		_ = os.MkdirAll(filepath.Dir(altPath), 0o700)
		_ = os.WriteFile(altPath, []byte(objDir+"\n"), 0o600)
	}
}

func (s *Snapshots) ensureExclude() {
	exclPath := filepath.Join(s.GitDir, "info", "exclude")
	_ = os.MkdirAll(filepath.Dir(exclPath), 0o700)
	existing, _ := os.ReadFile(exclPath)
	lines := map[string]bool{}
	for _, ln := range strings.Split(string(existing), "\n") {
		lines[strings.TrimSpace(ln)] = true
	}
	var add []string
	for _, pat := range AlwaysLeftOut {
		if !lines[pat] {
			add = append(add, pat)
		}
	}
	if len(add) > 0 {
		var buf bytes.Buffer
		buf.Write(existing)
		if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
			buf.WriteByte('\n')
		}
		for _, pat := range add {
			buf.WriteString(pat + "\n")
		}
		_ = os.WriteFile(exclPath, buf.Bytes(), 0o600)
	}
}

func (s *Snapshots) leaveOutLarge() {
	out, err := s.runGit(true, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil || out == "" {
		return
	}
	var big []string
	for _, rel := range strings.Split(out, "\x00") {
		if rel == "" {
			continue
		}
		p := filepath.Join(s.Workdir, filepath.FromSlash(rel))
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > MaxFileBytes {
			big = append(big, rel)
		}
	}
	if len(big) == 0 {
		return
	}
	exclPath := filepath.Join(s.GitDir, "info", "exclude")
	existing, _ := os.ReadFile(exclPath)
	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		buf.WriteByte('\n')
	}
	for _, rel := range big {
		esc := strings.NewReplacer(`\`, `\\`, `#`, `\#`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(rel)
		buf.WriteString("/" + esc + "\n")
	}
	_ = os.WriteFile(exclPath, buf.Bytes(), 0o600)
}

func (s *Snapshots) commitWorkingTree(label string) (string, error) {
	if err := s.ensureRepo(); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(s.GitDir, "index.lock"))
	s.leaveOutLarge()
	if _, err := s.runGit(true, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	tree, err := s.runGit(false, "write-tree")
	if err != nil {
		return "", err
	}
	tree = strings.TrimSpace(tree)
	commitOut, err := s.runGit(false, "commit-tree", tree, "-m", label)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(commitOut), nil
}

// Checkpoint commits the current working tree synchronously and records it in snapshots.json.
func (s *Snapshots) Checkpoint(label string) (string, error) {
	if s.Disabled != "" {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(); err != nil {
		return "", err
	}
	var commit string
	err := platform.WithFileLock(s.lockPath(), func() error {
		var cErr error
		commit, cErr = s.commitWorkingTree(label)
		if cErr != nil {
			return cErr
		}
		entries := s.Entries()
		entries = append(entries, Entry{
			Commit: commit,
			Label:  label,
			Time:   float64(time.Now().UnixMilli()) / 1000.0,
			Owner:  filepath.Base(s.SessionDir),
		})
		return s.saveEntries(entries)
	})
	return commit, err
}

// CheckpointAsync runs Checkpoint on a background goroutine and signals the returned channel when done.
func (s *Snapshots) CheckpointAsync(label string, onDone func(commit string)) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		commit, err := s.Checkpoint(label)
		if err != nil {
			commit = ""
		}
		if onDone != nil {
			onDone(commit)
		}
	}()
	return ch
}

// Finish records the end-of-turn commit on the matching checkpoint entry.
func (s *Snapshots) Finish(commit, to string) {
	if commit == "" || to == "" || s.Disabled != "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = platform.WithFileLock(s.lockPath(), func() error {
		entries := s.Entries()
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].Commit == commit {
				entries[i].End = to
				entries[i].EndTime = float64(time.Now().UnixMilli()) / 1000.0
				return s.saveEntries(entries)
			}
		}
		return nil
	})
}

func (s *Snapshots) Diff(commit, to string, maxChars int, filterPath string) (*DiffResult, error) {
	if s.Disabled != "" {
		return &DiffResult{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(); err != nil {
		return nil, err
	}
	var res *DiffResult
	err := platform.WithFileLock(s.lockPath(), func() error {
		target := to
		if target == "" {
			var cErr error
			target, cErr = s.commitWorkingTree("diff-current")
			if cErr != nil {
				return cErr
			}
		}
		numArgs := []string{"diff", "--numstat", "-z", commit, target}
		if filterPath != "" {
			numArgs = append(numArgs, "--", filterPath)
		}
		numOut, err := s.runGit(false, numArgs...)
		if err != nil {
			return err
		}
		statArgs := []string{"diff", "--name-status", "-z", commit, target}
		if filterPath != "" {
			statArgs = append(statArgs, "--", filterPath)
		}
		statOut, err := s.runGit(false, statArgs...)
		if err != nil {
			return err
		}
		statusMap := map[string]string{}
		parts := strings.Split(statOut, "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			if parts[i] == "" {
				continue
			}
			st := parts[i][:1]
			p := parts[i+1]
			statusMap[p] = st
		}

		var files []FileChange
		nParts := strings.Split(numOut, "\x00")
		for _, rec := range nParts {
			if rec == "" {
				continue
			}
			cols := strings.SplitN(rec, "\t", 3)
			if len(cols) != 3 {
				continue
			}
			fc := FileChange{
				Path:   cols[2],
				Status: statusMap[cols[2]],
			}
			if fc.Status == "" {
				fc.Status = "M"
			}
			if cols[0] == "-" || cols[1] == "-" {
				fc.Binary = true
			} else {
				_, _ = fmt.Sscanf(cols[0], "%d", &fc.Added)
				_, _ = fmt.Sscanf(cols[1], "%d", &fc.Deleted)
			}
			files = append(files, fc)
		}

		patch := ""
		cut := false
		if maxChars != 0 {
			pArgs := []string{"diff", "--no-color", commit, target}
			if filterPath != "" {
				pArgs = append(pArgs, "--", filterPath)
			}
			rawPatch, err := s.runGit(false, pArgs...)
			if err != nil {
				return err
			}
			if maxChars > 0 && len(rawPatch) > maxChars {
				patch = rawPatch[:maxChars]
				cut = true
			} else {
				patch = rawPatch
			}
		}
		res = &DiffResult{Commit: commit, To: target, Files: files, Patch: patch, Cut: cut}
		return nil
	})
	return res, err
}

func (s *Snapshots) ChangesSince(commit string) ([]FileChange, error) {
	res, err := s.Diff(commit, "", 0, "")
	if err != nil {
		return nil, err
	}
	return res.Files, nil
}

// Undo restores the working directory to the last turn's start commit using 3-way merge safety.
func (s *Snapshots) Undo(requireEnd bool) (*Entry, []FileChange, error) {
	entries := s.Entries()
	if len(entries) == 0 {
		return nil, nil, nil
	}
	last := entries[len(entries)-1]
	done, err := s.RestoreTo(last.Commit, requireEnd, false)
	if err != nil {
		return nil, nil, err
	}
	_ = s.saveEntries(entries[:len(entries)-1])
	return &last, done, nil
}

func (s *Snapshots) PreviewRestoreTo(commit string) ([]FileChange, error) {
	return s.planOrApply(commit, true, false, false)
}

func (s *Snapshots) RestoreTo(commit string, requireEnd, force bool) ([]FileChange, error) {
	return s.planOrApply(commit, requireEnd, force, true)
}

func (s *Snapshots) planOrApply(commit string, requireEnd, force, apply bool) ([]FileChange, error) {
	if s.Disabled != "" {
		return nil, &SnapshotError{Message: s.Disabled}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(); err != nil {
		return nil, err
	}

	var done []FileChange
	err := platform.WithFileLock(s.lockPath(), func() error {
		entries := s.Entries()
		idx := -1
		for i, e := range entries {
			if e.Commit == commit {
				idx = i
				break
			}
		}
		if idx < 0 {
			return &SnapshotError{Message: "checkpoint not found in this session"}
		}
		slice := entries[idx:]
		if err := s.checkOverlap(slice); err != nil {
			return err
		}
		nowCommit, err := s.commitWorkingTree("restore-now")
		if err != nil {
			return err
		}

		// Collect changed paths from commit..nowCommit
		diffOut, err := s.runGit(false, "diff", "--name-status", "-z", commit, nowCommit)
		if err != nil {
			return err
		}
		parts := strings.Split(diffOut, "\x00")
		var allPaths []string
		statusByPath := map[string]string{}
		for i := 0; i+1 < len(parts); i += 2 {
			if parts[i] == "" {
				continue
			}
			st := parts[i][:1]
			p := parts[i+1]
			allPaths = append(allPaths, p)
			statusByPath[p] = st
		}

		// Legacy fallback when any turn lacks End and requireEnd is false
		hasAllEnds := true
		for _, e := range slice {
			if e.End == "" {
				hasAllEnds = false
				break
			}
		}

		var conflicts []string
		toCheckout := []string{}
		toRemove := []string{}
		toWrite := map[string][]byte{}

		if !hasAllEnds {
			if requireEnd {
				return &SnapshotError{Message: "checkpoint lacks turn end commit; cannot safely 3-way merge"}
			}
			for _, p := range allPaths {
				if statusByPath[p] == "A" {
					toRemove = append(toRemove, p)
				} else {
					toCheckout = append(toCheckout, p)
				}
				done = append(done, FileChange{Status: statusByPath[p], Path: p})
			}
		} else {
			// Reverse each turn newest-first using git merge-file -p on modified files.
			for _, p := range allPaths {
				curBytes, curExists := s.readBlob(nowCommit, p)
				targetBytes, targetExists := s.readBlob(commit, p)
				// Check if external edits occurred since the last recorded end commit.
				lastEnd := slice[len(slice)-1].End
				endBytes, endExists := s.readBlob(lastEnd, p)

				if curExists == endExists && bytes.Equal(curBytes, endBytes) {
					if !targetExists {
						toRemove = append(toRemove, p)
					} else {
						toCheckout = append(toCheckout, p)
					}
					done = append(done, FileChange{Status: "restore", Path: p})
					continue
				}

				if !curExists || !endExists || !targetExists || bytes.IndexByte(curBytes, 0) >= 0 || bytes.IndexByte(targetBytes, 0) >= 0 {
					conflicts = append(conflicts, p)
					if force {
						if !targetExists {
							toRemove = append(toRemove, p)
						} else {
							toCheckout = append(toCheckout, p)
						}
						done = append(done, FileChange{Status: "conflict", Path: p})
					}
					continue
				}

				merged, conflict, mErr := s.merge3Way(curBytes, endBytes, targetBytes)
				if mErr != nil || conflict {
					conflicts = append(conflicts, p)
					if force {
						toCheckout = append(toCheckout, p)
						done = append(done, FileChange{Status: "conflict", Path: p})
					}
				} else {
					toWrite[p] = merged
					done = append(done, FileChange{Status: "kept", Path: p})
				}
			}
		}

		if len(conflicts) > 0 && !force && apply {
			return &SnapshotConflict{Paths: conflicts}
		}
		if !apply {
			return nil
		}

		// Nested git repo guard before modifying files.
		if err := s.checkNestedRepos(allPaths); err != nil {
			return err
		}

		for _, p := range toRemove {
			_ = os.Remove(filepath.Join(s.Workdir, filepath.FromSlash(p)))
		}
		for start := 0; start < len(toCheckout); start += 200 {
			end := start + 200
			if end > len(toCheckout) {
				end = len(toCheckout)
			}
			args := append([]string{"checkout", commit, "--"}, toCheckout[start:end]...)
			if _, err := s.runGit(true, args...); err != nil {
				return err
			}
		}
		for p, data := range toWrite {
			full := filepath.Join(s.Workdir, filepath.FromSlash(p))
			if err := platform.AtomicWriteFile(full, data, 0o644); err != nil {
				return err
			}
		}
		if len(conflicts) > 0 && force {
			s.Overwritten = &OverwrittenRecord{Commit: nowCommit, Paths: conflicts}
		} else {
			s.Overwritten = nil
		}
		return s.saveEntries(entries[:idx])
	})
	return done, err
}

func (s *Snapshots) RestorePaths(commit string, paths []string) ([]FileChange, error) {
	if s.Disabled != "" {
		return nil, &SnapshotError{Message: s.Disabled}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRepo(); err != nil {
		return nil, err
	}
	var done []FileChange
	err := platform.WithFileLock(s.lockPath(), func() error {
		if err := s.checkNestedRepos(paths); err != nil {
			return err
		}
		var toCheckout []string
		for _, p := range paths {
			if _, exists := s.readBlob(commit, p); exists {
				toCheckout = append(toCheckout, p)
				done = append(done, FileChange{Status: "restore", Path: p})
			} else {
				_ = os.Remove(filepath.Join(s.Workdir, filepath.FromSlash(p)))
				done = append(done, FileChange{Status: "D", Path: p})
			}
		}
		if len(toCheckout) > 0 {
			args := append([]string{"checkout", commit, "--"}, toCheckout...)
			if _, err := s.runGit(true, args...); err != nil {
				return err
			}
		}
		return nil
	})
	return done, err
}

func (s *Snapshots) readBlob(commit, relPath string) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutS)
	defer cancel()
	args := s.gitArgs(false, "show", commit+":"+relPath)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = s.Workdir
	cmd.Env = s.gitEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return out, true
}

func (s *Snapshots) merge3Way(cur, base, target []byte) ([]byte, bool, error) {
	tmpDir, err := os.MkdirTemp("", "fh-merge-*")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(tmpDir)
	fCur := filepath.Join(tmpDir, "cur")
	fBase := filepath.Join(tmpDir, "base")
	fTarget := filepath.Join(tmpDir, "target")
	_ = os.WriteFile(fCur, cur, 0o600)
	_ = os.WriteFile(fBase, base, 0o600)
	_ = os.WriteFile(fTarget, target, 0o600)

	cmd := exec.Command("git", "merge-file", "-p", fCur, fBase, fTarget)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err = cmd.Run()
	if err == nil {
		return stdout.Bytes(), false, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() > 0 {
		return nil, true, nil
	}
	return nil, false, err
}

func (s *Snapshots) checkOverlap(slice []Entry) error {
	if len(slice) == 0 {
		return nil
	}
	firstT := slice[0].Time
	lastT := slice[len(slice)-1].EndTime
	if lastT == 0 {
		lastT = float64(time.Now().Unix())
	}
	myID := filepath.Base(s.SessionDir)
	for _, sess := range session.AllSessions() {
		id, _ := sess["id"].(string)
		if id == "" || id == myID {
			continue
		}
		scwd, _ := sess["cwd"].(string)
		if scwd != s.Workdir {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(session.SessionsDir(), id, "snapshots.json"))
		if err != nil {
			continue
		}
		var other []Entry
		if json.Unmarshal(raw, &other) != nil {
			continue
		}
		for _, oe := range other {
			oeEnd := oe.EndTime
			if oeEnd == 0 {
				oeEnd = oe.Time
			}
			if oe.Time <= lastT && oeEnd >= firstT && oe.End != "" {
				return &SnapshotError{Message: fmt.Sprintf("another session (%s) modified files during this period", id)}
			}
		}
	}
	return nil
}

func (s *Snapshots) checkNestedRepos(paths []string) error {
	for _, rel := range paths {
		parts := strings.Split(filepath.ToSlash(rel), "/")
		cur := s.Workdir
		for i := 0; i < len(parts)-1; i++ {
			cur = filepath.Join(cur, parts[i])
			if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
				return &SnapshotError{Message: fmt.Sprintf("refusing to modify nested git repository at %s", cur)}
			}
		}
	}
	return nil
}
