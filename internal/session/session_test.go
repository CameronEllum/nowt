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
