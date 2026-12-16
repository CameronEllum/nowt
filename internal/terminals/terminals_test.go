package terminals

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTerminalLifecycle(t *testing.T) {
	cwd := t.TempDir()
	term, err := Start(cwd, "test-owner", "test-shell")
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer term.Close()

	if !term.Running() {
		t.Fatalf("expected terminal to be running")
	}

	if err := term.Resize(24, 80); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}

	nl := "\n"
	if runtime.GOOS == "windows" {
		nl = "\r\n"
	}
	if err := term.Write("echo FREEHAND_TERM_OK" + nl); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	var collected strings.Builder
	cursor := 0
	for time.Now().Before(deadline) {
		snap := term.Read(cursor)
		if out, _ := snap["output"].(string); out != "" {
			collected.WriteString(out)
		}
		if cur, ok := snap["cursor"].(int); ok {
			cursor = cur
		}
		if strings.Contains(collected.String(), "FREEHAND_TERM_OK") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if !strings.Contains(collected.String(), "FREEHAND_TERM_OK") {
		t.Fatalf("expected output to contain FREEHAND_TERM_OK, got %q", collected.String())
	}

	term.Close()
}
