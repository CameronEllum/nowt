package session

import (
	"os"
	"path/filepath"
	"testing"

	"nowt/internal/platform"
)

func TestSessionCreateForkTrustAndContextBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)
	work := t.TempDir()

	if err := SetTrust(work, true); err != nil {
		t.Fatal(err)
	}
	tr := Trust(work)
	if tr == nil || !*tr {
		t.Fatalf("expected trusted folder, got %v", tr)
	}

	_ = os.WriteFile(filepath.Join(work, "AGENTS.md"), []byte("Be concise.\n"), 0o644)
	skDir := filepath.Join(work, ".nowt", "skills", "demo")
	_ = os.MkdirAll(skDir, 0o755)
	_ = os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: demo\ndescription: Demo skill\n---\nSteps.\n"), 0o644)

	sp, _ := platform.ResolveShell("auto")
	cb := ContextBlock(work, true, []string{"files"}, sp)
	if cb == "" || !containsAll(cb, "<environment>", "Be concise.", "demo:", "files") {
		t.Fatalf("unexpected context block:\n%s", cb)
	}

	d, err := Create(CreateOptions{CWD: work, Interactive: true, Project: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetTitle(d, "My Session"); err != nil {
		t.Fatal(err)
	}
	info := Info(d)
	if info == nil || info["title"] != "My Session" {
		t.Fatalf("unexpected session info: %+v", info)
	}
	if err := Trash(d); err != nil {
		t.Fatalf("Trash failed: %v", err)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("expected original session dir moved to trash")
	}
}

func TestGlobalAgentsSkillsDirectiveAndActiveTUILock(t *testing.T) {
	userHome := t.TempDir()
	nowtHome := filepath.Join(userHome, ".nowt")
	t.Setenv("USERPROFILE", userHome)
	t.Setenv("HOME", userHome)
	t.Setenv("NOWT_HOME", nowtHome)

	// Global ~/.agents/skills discovery, with ~/.nowt/skills precedence on matching names.
	globalAgentsSkill := filepath.Join(userHome, ".agents", "skills", "shared-skill")
	_ = os.MkdirAll(globalAgentsSkill, 0o755)
	_ = os.WriteFile(filepath.Join(globalAgentsSkill, "SKILL.md"), []byte("---\nname: shared-skill\ndescription: From .agents\n---\nSteps.\n"), 0o644)

	agentsOnly := filepath.Join(userHome, ".agents", "skills", "ec2-deploy")
	_ = os.MkdirAll(agentsOnly, 0o755)
	_ = os.WriteFile(filepath.Join(agentsOnly, "SKILL.md"), []byte("---\nname: ec2-deploy\ndescription: Deploy to EC2\n---\nSteps.\n"), 0o644)

	nowtOverride := filepath.Join(nowtHome, "skills", "shared-skill")
	_ = os.MkdirAll(nowtOverride, 0o755)
	_ = os.WriteFile(filepath.Join(nowtOverride, "SKILL.md"), []byte("---\nname: shared-skill\ndescription: From .nowt\n---\nSteps.\n"), 0o644)

	work := t.TempDir()
	sp, _ := platform.ResolveShell("auto")
	cb := ContextBlock(work, false, nil, sp)
	if !containsAll(cb, "When a task matches a skill below, read its SKILL.md first and follow its instructions:", "ec2-deploy: Deploy to EC2", "shared-skill: From .nowt") {
		t.Fatalf("expected ~/.agents/skills + override + auto-use directive in context block:\n%s", cb)
	}

	// Verify IsActive reports active TUI panes via tui.lock.
	d, err := Create(CreateOptions{CWD: work, Interactive: true, Project: false})
	if err != nil {
		t.Fatal(err)
	}
	if IsActive(d) {
		t.Fatalf("expected unlocked session to report IsActive=false")
	}
	lk, err := platform.LockFile(TUILockPath(d), false, true)
	if err != nil {
		t.Fatalf("LockFile(tui.lock) failed: %v", err)
	}
	if !IsActive(d) {
		t.Fatalf("expected locked session to report IsActive=true")
	}
	_ = lk.Unlock()
	if IsActive(d) {
		t.Fatalf("expected unlocked session after Unlock to report IsActive=false")
	}
}

func TestShortSessionIDsAndFlexibleFind(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())
	work := t.TempDir()

	// Create deterministic session folders covering word, 2-char suffix, and ambiguity checks.
	makeSess := func(id, title, journalPrompt string) string {
		dir := filepath.Join(SessionsDir(), id)
		_ = os.MkdirAll(filepath.Join(dir, "log"), 0o700)
		_ = os.MkdirAll(filepath.Join(dir, ".state"), 0o700)
		_ = AtomicWriteJSON(filepath.Join(dir, "session.json"), map[string]any{
			"id": id, "cwd": work, "title": title,
		})
		if journalPrompt != "" {
			_ = os.WriteFile(filepath.Join(dir, "log", "journal.jsonl"), []byte(`{"kind":"user","text":"`+journalPrompt+`"}`+"\n"), 0o600)
		}
		return dir
	}

	sid := NewSessionID(SessionsDir())
	word, suf, ok := func() (string, string, bool) {
		for i := 0; i < len(sid); i++ {
			if sid[i] == '-' {
				return sid[:i], sid[i+1:], true
			}
		}
		return "", "", false
	}()
	if !ok || len(word) < 3 || len(suf) != 2 {
		t.Fatalf("expected <word>-<2chars> short ID, got %q", sid)
	}

	d1 := makeSess("moor-9x", "Fix EC2 deploy", "")
	d2 := makeSess("crag-7k", "", "Investigate memory leak in worker")
	makeSess("beck-9x", "Another task", "")

	// Exact, prefix, word-only, and title matches resolve unambiguously.
	for _, q := range []string{"moor-9x", "moor", "crag", "7k", "EC2 deploy"} {
		got, err := FindByPrefix(q)
		if err != nil {
			t.Fatalf("FindByPrefix(%q) failed: %v", q, err)
		}
		want := d1
		if q == "crag" || q == "7k" {
			want = d2
		}
		if got != want {
			t.Fatalf("FindByPrefix(%q) = %q, want %q", q, got, want)
		}
	}

	// Shared 2-char suffix ("9x" on moor-9x and beck-9x) reports ambiguity clearly.
	if _, err := FindByPrefix("9x"); err == nil || !containsAll(err.Error(), "ambiguous", "moor-9x", "beck-9x") {
		t.Fatalf("expected ambiguous error listing moor-9x and beck-9x, got %v", err)
	}

	// Preview falls back to first journal user prompt when title is empty.
	info := Info(d2)
	if prev, _ := info["preview"].(string); prev != "Investigate memory leak in worker" {
		t.Fatalf("expected first-prompt preview, got %q", prev)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestCanonicalExePathResolvesRebuildBackup(t *testing.T) {
	dir := t.TempDir()
	canon := filepath.Join(dir, "nowt.exe")
	if err := os.WriteFile(canon, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "nowt-20260101-120000.exe")
	if err := os.WriteFile(backup, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := canonicalExePath(backup); got != canon {
		t.Fatalf("expected backup path to resolve to %q, got %q", canon, got)
	}
	// A normal exe path is left alone (returns "").
	if got := canonicalExePath(canon); got != "" {
		t.Fatalf("expected canonical path to return empty, got %q", got)
	}
	// A timestamped name whose canonical sibling is missing returns "".
	orphan := filepath.Join(dir, "nowt-20260101-120000.bak.exe")
	_ = os.Remove(canon)
	if got := canonicalExePath(orphan); got != "" {
		t.Fatalf("expected missing canonical to return empty, got %q", got)
	}
}