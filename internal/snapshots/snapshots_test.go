package snapshots

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotsUndoAndConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FREEHAND_HOME", home)
	sessDir := filepath.Join(home, "sessions", "s1")
	workDir := t.TempDir()
	_ = os.MkdirAll(sessDir, 0o700)

	f := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(f, []byte("line1\nline2\nline3\nline4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sn := NewSnapshots(sessDir, workDir)
	if sn.Disabled != "" {
		t.Skipf("git not available or snapshots disabled: %s", sn.Disabled)
	}

	c1, err := sn.Checkpoint("turn 1")
	if err != nil || c1 == "" {
		t.Fatalf("Checkpoint failed: c1=%q err=%v", c1, err)
	}
	// Agent modifies line1
	if err := os.WriteFile(f, []byte("agent1\nline2\nline3\nline4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diffRes, err := sn.Diff(c1, "", 10000, "")
	if err != nil || len(diffRes.Files) != 1 {
		t.Fatalf("Diff failed: res=%+v err=%v", diffRes, err)
	}
	sn.Finish(c1, diffRes.To)

	// User modifies non-overlapping line4 externally
	if err := os.WriteFile(f, []byte("agent1\nline2\nline3\nuser4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, done, err := sn.Undo(true)
	if err != nil {
		t.Fatalf("Undo failed: %v", err)
	}
	if len(done) != 1 || done[0].Status != "kept" {
		t.Fatalf("expected 3-way kept merge, got %+v", done)
	}
	got, _ := os.ReadFile(f)
	if !strings.Contains(string(got), "line1") || !strings.Contains(string(got), "user4") {
		t.Fatalf("unexpected merged file:\n%s", string(got))
	}

	// Now test overlapping conflict + forced overwrite + RestorePaths
	c2, err := sn.Checkpoint("turn 2")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(f, []byte("agent-line1\nline2\nline3\nuser4\n"), 0o644)
	d2, _ := sn.Diff(c2, "", 0, "")
	sn.Finish(c2, d2.To)

	_ = os.WriteFile(f, []byte("conflict-line1\nline2\nline3\nuser4\n"), 0o644)
	if _, err := sn.RestoreTo(c2, true, false); err == nil {
		t.Fatal("expected SnapshotConflict")
	}
	if _, err := sn.RestoreTo(c2, true, true); err != nil {
		t.Fatalf("forced RestoreTo failed: %v", err)
	}
	if sn.Overwritten == nil || len(sn.Overwritten.Paths) != 1 {
		t.Fatalf("expected Overwritten record, got %+v", sn.Overwritten)
	}
	if _, err := sn.RestorePaths(sn.Overwritten.Commit, sn.Overwritten.Paths); err != nil {
		t.Fatalf("RestorePaths failed: %v", err)
	}
	restoredUser, _ := os.ReadFile(f)
	if !strings.HasPrefix(string(restoredUser), "conflict-line1") {
		t.Fatalf("expected conflict-line1 restored, got %s", string(restoredUser))
	}
}
