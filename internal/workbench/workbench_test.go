package workbench

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"freehand/internal/control"
	"freehand/internal/session"
)

type fakeHub struct{ cwd string }

func (f fakeHub) CWD() string                                        { return f.cwd }
func (f fakeHub) Build() string                                      { return "test" }
func (f fakeHub) Busy() bool                                         { return false }
func (f fakeHub) Controller(sid string) (*control.Controller, error) { return nil, nil }
func (f fakeHub) ControllerIfLoaded(sid string) *control.Controller  { return nil }
func (f fakeHub) ListedSessions() []map[string]any                   { return nil }
func (f fakeHub) Projects(cwd string, limit int) []map[string]any    { return nil }
func (f fakeHub) Row(s map[string]any) map[string]any                { return map[string]any{} }
func (f fakeHub) Credentials() []map[string]any                      { return nil }
func (f fakeHub) ListProject(raw string, listed bool) (string, error) {
	return raw, nil
}

func TestWorkbenchCleanupNoDeadlockAndGitRefValidation(t *testing.T) {
	t.Setenv("FREEHAND_HOME", t.TempDir())
	wsID := "ws-cleanup-test"
	wsDir := filepath.Join(session.WorkspacesDir(), wsID)
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wb := New(fakeHub{cwd: t.TempDir()})
	defer wb.Close()

	done := make(chan error, 1)
	go func() {
		_, err := wb.Post("cleanup", map[string]any{"id": wsID, "confirm": wsID})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cleanup failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("cleanup deadlocked on w.mu")
	}
	if _, err := os.Stat(wsDir); !os.IsNotExist(err) {
		t.Fatalf("expected cleaned workspace %s removed", wsDir)
	}

	if err := validateGitBranchRef(t.TempDir(), "--option"); err == nil {
		t.Fatalf("expected leading-dash ref to fail validation")
	}
	if err := validateGitBranchRef(t.TempDir(), "bad..ref"); err == nil {
		t.Fatalf("expected invalid git ref to fail validation")
	}
}
