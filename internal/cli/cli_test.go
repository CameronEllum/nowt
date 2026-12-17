package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIVersionAuthPluginsDoctorAndHeadlessJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)
	t.Setenv("CLI_TEST_KEY", "sk-cli-test")

	if rc := Main([]string{"--version"}); rc != 0 {
		t.Fatalf("--version returned %d", rc)
	}
	if rc := Main([]string{"auth", "plugins"}); rc != 0 {
		t.Fatalf("auth plugins returned %d", rc)
	}
	t.Setenv("OPENAI_API_KEY", "sk-doctor-test")
	if rc := Main([]string{"doctor"}); rc != 0 {
		t.Fatalf("doctor returned %d", rc)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"model":  "gpt-6.1-sol",
			"output": []any{map[string]any{
				"type":    "message",
				"role":    "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "headless ok"}},
			}},
			"usage": map[string]any{"input_tokens": 11, "output_tokens": 3},
		})
	}))
	defer srv.Close()

	// Write config with stream=false to keep fake server minimal
	_ = os.WriteFile(home+"/config.json", []byte(`{"stream":false}`), 0o600)

	origStdout := os.Stdout
	rPipe, wPipe, _ := os.Pipe()
	os.Stdout = wPipe

	rc := Main([]string{
		"-p", "hello",
		"--json",
		"--api-base", srv.URL,
		"--api-key-env", "CLI_TEST_KEY",
	})

	_ = wPipe.Close()
	os.Stdout = origStdout
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(rPipe)
	_ = rPipe.Close()

	if rc != 0 {
		t.Fatalf("headless -p --json failed rc=%d output=%s", rc, buf.String())
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected >=3 NDJSON lines, got:\n%s", buf.String())
	}
	if !strings.Contains(lines[0], `"type":"session"`) || !strings.Contains(lines[0], `"schema":1`) {
		t.Fatalf("unexpected session line: %s", lines[0])
	}
	last := lines[len(lines)-1]
	if !strings.Contains(last, `"type":"result"`) || !strings.Contains(last, `"status":"done"`) {
		t.Fatalf("unexpected result line: %s", last)
	}

	// Verify config.yaml + live models --refresh -> models.yaml + --yaml / --provider filters
	_ = os.WriteFile(home+"/config.yaml", []byte("provider: openai-chat\napi_base: https://opencode.ai/zen/go/v1\napi_key_env: CLI_TEST_KEY\nmodel: deepseek-v4.1-flash\n"), 0o600)
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"opencode-go": {
				"id": "opencode-go",
				"name": "OpenCode Go",
				"api": "https://opencode.ai/zen/go/v1",
				"env": ["OPENCODE_API_KEY"],
				"models": {
					"deepseek-v4.1-flash": {
						"id": "deepseek-v4.1-flash",
						"name": "DeepSeek V4.1 Flash",
						"reasoning": true,
						"limit": {"context": 128000}
					}
				}
			}
		}`))
	}))
	defer catSrv.Close()

	if rc := Main([]string{"models", "--refresh", "--catalog-url", catSrv.URL}); rc != 0 {
		t.Fatalf("models --refresh failed: %d", rc)
	}
	if _, err := os.Stat(home + "/models.yaml"); err != nil {
		t.Fatalf("expected models.yaml to exist: %v", err)
	}
	if rc := Main([]string{"models", "--provider", "opencode-go", "--yaml"}); rc != 0 {
		t.Fatalf("models --yaml failed: %d", rc)
	}
}

func TestContinueIsDefaultAndCanBeDisabled(t *testing.T) {
	opts, _, _, _, err := parseTopLevel([]string{})
	if err != nil || !opts.Continue || opts.ContinueExplicit {
		t.Fatalf("bare invocation should continue by default without being explicit: %+v err=%v", opts, err)
	}
	opts, _, _, _, err = parseTopLevel([]string{"-c"})
	if err != nil || !opts.Continue || !opts.ContinueExplicit {
		t.Fatalf("-c should be explicit continue: %+v err=%v", opts, err)
	}
	opts, _, _, _, err = parseTopLevel([]string{"--no-continue"})
	if err != nil || opts.Continue {
		t.Fatalf("--no-continue should start a new session: %+v err=%v", opts, err)
	}
	opts, _, _, _, err = parseTopLevel([]string{"--no-continue", "-p", "task"})
	if err != nil || opts.Continue || !opts.HasPrint || opts.PrintTask != "task" {
		t.Fatalf("--no-continue should combine with -p: %+v err=%v", opts, err)
	}
}

func TestPrintSession(t *testing.T) {
	var buf bytes.Buffer
	PrintSession(&buf, "/home/u/.nowt/sessions/20261216-101500-abcd")
	want := "Session: 20261216-101500-abcd (/home/u/.nowt/sessions/20261216-101500-abcd)\n"
	if buf.String() != want {
		t.Fatalf("PrintSession = %q, want %q", buf.String(), want)
	}
	buf.Reset()
	PrintSession(&buf, "  ")
	if buf.Len() != 0 {
		t.Fatalf("PrintSession with an empty dir should print nothing, got %q", buf.String())
	}
}

func TestCmdConfigPathAndShow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("NOWT_HOME", home)

	var buf bytes.Buffer
	if rc := writeConfigOutput(&buf, "path"); rc != 0 {
		t.Fatalf("writeConfigOutput(path) returned %d", rc)
	}
	wantPath := filepath.Join(home, "config.yaml")
	if strings.TrimSpace(buf.String()) != wantPath {
		t.Fatalf("config path = %q, want %q", strings.TrimSpace(buf.String()), wantPath)
	}

	// Before file exists, show prints path comment + default YAML.
	buf.Reset()
	if rc := writeConfigOutput(&buf, ""); rc != 0 {
		t.Fatalf("writeConfigOutput(default) returned %d", rc)
	}
	if !strings.Contains(buf.String(), wantPath) || !strings.Contains(buf.String(), "max_line_width:") {
		t.Fatalf("unexpected default config output:\n%s", buf.String())
	}

	// When config.yaml exists, show prints its path and contents.
	_ = os.WriteFile(wantPath, []byte("max_line_width: 100\nnotify_sound: true\n"), 0o600)
	buf.Reset()
	if rc := writeConfigOutput(&buf, ""); rc != 0 {
		t.Fatalf("writeConfigOutput(file) returned %d", rc)
	}
	if !strings.Contains(buf.String(), "# "+wantPath) || !strings.Contains(buf.String(), "max_line_width: 100") {
		t.Fatalf("unexpected file config output:\n%s", buf.String())
	}
}
