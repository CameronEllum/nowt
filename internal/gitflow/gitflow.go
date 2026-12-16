package gitflow

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"freehand/internal/platform"
)

type GitFlowError struct {
	Status  int
	Message string
}

func (e *GitFlowError) Error() string { return e.Message }

var (
	prCacheMu sync.Mutex
	prCache   = map[string]prCacheEntry{}
)

type prCacheEntry struct {
	expires time.Time
	data    map[string]any
}

func runGit(cwd string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "credential.interactive=false"}, args...)...)
	cmd.Dir = cwd
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", &GitFlowError{Status: 409, Message: msg}
	}
	return stdout.String(), nil
}

// InRelatedWorktree checks whether path resides inside another registered live worktree of cwd's git repo.
func InRelatedWorktree(cwd, path string) bool {
	if cwd == "" || path == "" {
		return false
	}
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "worktree", "list", "--porcelain", "-z")
	cmd.Dir = cwd
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1")
	out, err := cmd.Output()
	if err != nil || !bytes.HasSuffix(out, []byte("\x00\x00")) {
		return false
	}
	absPath, _ := filepath.EvalSymlinks(path)
	if absPath == "" {
		absPath = path
	}
	for _, blk := range strings.Split(string(out), "\x00\x00") {
		var wt string
		bare := false
		for _, field := range strings.Split(blk, "\x00") {
			if strings.HasPrefix(field, "worktree ") {
				wt = strings.TrimPrefix(field, "worktree ")
			} else if field == "bare" || field == "prunable" {
				bare = true
			}
		}
		if wt == "" || bare {
			continue
		}
		wtRes, _ := filepath.EvalSymlinks(wt)
		if wtRes == "" {
			wtRes = wt
		}
		rel, rErr := filepath.Rel(wtRes, absPath)
		if rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func Summary(cwd string, includePR bool) (map[string]any, error) {
	rootOut, err := runGit(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, &GitFlowError{Status: 409, Message: "Not a git repository."}
	}
	root := strings.TrimSpace(rootOut)
	branchOut, _ := runGit(root, "branch", "--show-current")
	branch := strings.TrimSpace(branchOut)

	statusOut, _ := runGit(root, "status", "--porcelain=v1", "-z")
	var changed []string
	for _, rec := range strings.Split(statusOut, "\x00") {
		if len(rec) > 3 {
			changed = append(changed, rec[3:])
		}
	}
	totalChanges := len(changed)
	if len(changed) > 20 {
		changed = changed[:20]
	}

	upstream := ""
	ahead, behind := 0, 0
	if uOut, err := runGit(root, "rev-parse", "--abbrev-ref", "@{upstream}"); err == nil {
		upstream = strings.TrimSpace(uOut)
		if abOut, err := runGit(root, "rev-list", "--left-right", "--count", "HEAD...@{upstream}"); err == nil {
			_, _ = fmt.Sscanf(strings.TrimSpace(abOut), "%d %d", &ahead, &behind)
		}
	}

	remotesOut, _ := runGit(root, "remote")
	remotes := strings.Fields(remotesOut)
	remote := ""
	if len(remotes) > 0 {
		remote = remotes[0]
		for _, r := range remotes {
			if r == "origin" {
				remote = "origin"
				break
			}
		}
	}

	webURL := ""
	if remote != "" {
		if rURL, err := runGit(root, "remote", "get-url", remote); err == nil {
			webURL = remoteToWebURL(strings.TrimSpace(rURL))
		}
	}

	branchesOut, _ := runGit(root, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	branches := nonEmptyLines(branchesOut)

	defBranch := "main"
	if refOut, err := runGit(root, "symbolic-ref", "--short", "refs/remotes/"+remote+"/HEAD"); err == nil {
		defBranch = strings.TrimPrefix(strings.TrimSpace(refOut), remote+"/")
	}

	commonOut, _ := runGit(root, "rev-parse", "--git-common-dir")
	commonDir := strings.TrimSpace(commonOut)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(root, commonDir)
	}
	mainRoot := filepath.Dir(commonDir)
	isWorktree := filepath.Clean(mainRoot) != filepath.Clean(root)

	_, ghErr := exec.LookPath("gh")
	hasGH := ghErr == nil

	var prInfo map[string]any
	if includePR && hasGH && branch != "" {
		prInfo = cachedPRView(root, branch)
	}

	action := quickAction(totalChanges, ahead, behind, remote != "", upstream != "", prInfo != nil)

	return map[string]any{
		"root":     root,
		"branch":   branch,
		"changes":  totalChanges,
		"changed":  changed,
		"upstream": upstream,
		"ahead":    ahead,
		"behind":   behind,
		"remote":   remote,
		"default":  defBranch,
		"web":      webURL,
		"worktree": isWorktree,
		"main":     mainRoot,
		"gh":       hasGH,
		"branches": branches,
		"pr":       prInfo,
		"action":   action,
	}, nil
}

func quickAction(changes, ahead, behind int, hasRemote, hasUpstream bool, hasPR bool) string {
	switch {
	case behind > 0 && changes == 0:
		return "pull"
	case changes > 0 && hasRemote && !hasPR:
		return "commit-push-pr"
	case changes > 0 && hasRemote:
		return "commit-push"
	case changes > 0:
		return "commit"
	case (ahead > 0 || !hasUpstream) && hasRemote && !hasPR:
		return "push-pr"
	case ahead > 0 && hasRemote:
		return "push"
	case hasPR:
		return "view-pr"
	case hasRemote:
		return "pr"
	default:
		return ""
	}
}

func cachedPRView(root, branch string) map[string]any {
	key := root + "::" + branch
	prCacheMu.Lock()
	if ent, ok := prCache[key]; ok && time.Now().Before(ent.expires) {
		prCacheMu.Unlock()
		return ent.data
	}
	prCacheMu.Unlock()

	cmd := exec.Command("gh", "pr", "view", "--json", "number,title,url,state")
	cmd.Dir = root
	out, err := cmd.Output()
	var data map[string]any
	if err == nil {
		_ = json.Unmarshal(out, &data)
	}
	prCacheMu.Lock()
	prCache[key] = prCacheEntry{expires: time.Now().Add(60 * time.Second), data: data}
	prCacheMu.Unlock()
	return data
}

func CommitAll(root, message string) (string, error) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return "", &GitFlowError{Status: 400, Message: "Write a commit message."}
	}
	if len(msg) > 10000 {
		msg = msg[:10000]
	}
	if _, err := runGit(root, "add", "--all"); err != nil {
		return "", err
	}
	return runGit(root, "commit", "-m", msg)
}

func Push(root string) (string, error) {
	if _, err := runGit(root, "rev-parse", "--abbrev-ref", "@{upstream}"); err == nil {
		return runGit(root, "push")
	}
	branchOut, err := runGit(root, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(branchOut)
	if branch == "" {
		return "", &GitFlowError{Status: 409, Message: "Switch to a branch before pushing."}
	}
	remotesOut, _ := runGit(root, "remote")
	remotes := strings.Fields(remotesOut)
	if len(remotes) == 0 {
		return "", &GitFlowError{Status: 409, Message: "No remote configured."}
	}
	remote := remotes[0]
	for _, r := range remotes {
		if r == "origin" {
			remote = "origin"
			break
		}
	}
	return runGit(root, "push", "--set-upstream", "--", remote, branch)
}

func CreatePR(root, title, body string) (map[string]any, error) {
	_, _ = Push(root)
	if _, err := exec.LookPath("gh"); err == nil {
		args := []string{"pr", "create", "--fill"}
		if strings.TrimSpace(title) != "" {
			args = []string{"pr", "create", "--title", title, "--body", body}
		}
		cmd := exec.Command("gh", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err == nil {
			url := strings.TrimSpace(string(out))
			return map[string]any{"url": url}, nil
		}
	}
	sum, err := Summary(root, false)
	if err != nil {
		return nil, err
	}
	web, _ := sum["web"].(string)
	def, _ := sum["default"].(string)
	br, _ := sum["branch"].(string)
	if web == "" {
		return nil, &GitFlowError{Status: 409, Message: "Could not determine repository web URL."}
	}
	return map[string]any{"url": fmt.Sprintf("%s/compare/%s...%s?expand=1", web, def, br)}, nil
}

func NewWorktree(projectRoot, branch, base string) (string, error) {
	if _, err := runGit(projectRoot, "check-ref-format", "--branch", branch); err != nil {
		return "", &GitFlowError{Status: 400, Message: "Invalid branch name."}
	}
	if _, err := runGit(projectRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return "", &GitFlowError{Status: 409, Message: fmt.Sprintf("Branch %q already exists.", branch)}
	}
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	safe := regexp.MustCompile(`[^A-Za-z0-9_.-]`).ReplaceAllString(branch, "-")
	if len(safe) > 60 {
		safe = safe[:60]
	}
	target := filepath.Join(platform.FreehandHome(), "worktrees", filepath.Base(projectRoot), safe+"-"+hex.EncodeToString(rnd[:]))
	_ = platform.EnsurePrivateDir(filepath.Dir(target))
	args := []string{"worktree", "add", "-b", branch, target}
	if base != "" {
		args = append(args, base)
	}
	if _, err := runGit(projectRoot, args...); err != nil {
		return "", err
	}
	return target, nil
}

func MergeBack(worktreeRoot string) (map[string]any, error) {
	sum, err := Summary(worktreeRoot, false)
	if err != nil {
		return nil, err
	}
	if sum["worktree"] != true {
		return nil, &GitFlowError{Status: 409, Message: "Not a linked worktree."}
	}
	mainRoot, _ := sum["main"].(string)
	branch, _ := sum["branch"].(string)
	if s1, _ := runGit(worktreeRoot, "status", "--porcelain", "-uno"); strings.TrimSpace(s1) != "" {
		return nil, &GitFlowError{Status: 409, Message: "Commit or discard tracked changes in the worktree first."}
	}
	if s2, _ := runGit(mainRoot, "status", "--porcelain", "-uno"); strings.TrimSpace(s2) != "" {
		return nil, &GitFlowError{Status: 409, Message: "Main repository has uncommitted tracked changes."}
	}
	out, err := runGit(mainRoot, "merge", "--no-ff", "--no-edit", branch)
	if err != nil {
		_, _ = runGit(mainRoot, "merge", "--abort")
		return nil, &GitFlowError{Status: 409, Message: "Merge conflict; aborted cleanly. " + err.Error()}
	}
	return map[string]any{"output": out, "branch": branch, "main": mainRoot}, nil
}

func remoteToWebURL(raw string) string {
	raw = strings.TrimSuffix(raw, ".git")
	if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
		return raw
	}
	if strings.Contains(raw, "@") && strings.Contains(raw, ":") {
		parts := strings.SplitN(strings.SplitN(raw, "@", 2)[1], ":", 2)
		if len(parts) == 2 {
			return "https://" + parts[0] + "/" + strings.TrimPrefix(parts[1], "/")
		}
	}
	return ""
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			out = append(out, ln)
		}
	}
	return out
}
