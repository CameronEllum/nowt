package session

import (
	"os"
	"path/filepath"
	"testing"

	"freehand/internal/platform"
)

func TestSessionCreateForkTrustAndContextBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FREEHAND_HOME", home)
	work := t.TempDir()

	if err := SetTrust(work, true); err != nil {
		t.Fatal(err)
	}
	tr := Trust(work)
	if tr == nil || !*tr {
		t.Fatalf("expected trusted folder, got %v", tr)
	}

	_ = os.WriteFile(filepath.Join(work, "AGENTS.md"), []byte("Be concise.\n"), 0o644)
	skDir := filepath.Join(work, ".freehand", "skills", "demo")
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
