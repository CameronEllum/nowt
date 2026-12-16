package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogYAMLAndFetchAndIcons(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FREEHAND_HOME", home)

	// Without models.yaml on disk, nothing is bundled
	if b := Bundled(); len(b) != 0 {
		t.Fatalf("expected empty catalog when models.yaml does not exist, got %d", len(b))
	}

	fakeDev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						"tool_call": true,
						"limit": {"context": 128000, "output": 16384},
						"cost": {"input": 0.14, "output": 0.28}
					}
				}
			}
		}`))
	}))
	defer fakeDev.Close()

	cat, err := FetchModelsDev(context.Background(), fakeDev.URL)
	if err != nil {
		t.Fatalf("FetchModelsDev failed: %v", err)
	}
	MergeLiveModels(cat, "opencode-go", "OpenCode Go", "https://opencode.ai/zen/go/v1", "openai-chat", []string{"OPENCODE_API_KEY"}, []string{"deepseek-v4.1-flash", "kimi-k3.1-pro"})

	catPath := CatalogPath()
	if !strings.HasSuffix(catPath, "models.yaml") {
		t.Fatalf("expected models.yaml path, got %q", catPath)
	}
	if err := SaveCatalog(catPath, cat); err != nil {
		t.Fatalf("SaveCatalog failed: %v", err)
	}
	raw, err := os.ReadFile(catPath)
	if err != nil || !strings.Contains(string(raw), "providers:") {
		t.Fatalf("expected YAML content in models.yaml, err=%v", err)
	}

	loaded, err := LoadCatalog(catPath)
	if err != nil {
		t.Fatalf("LoadCatalog failed: %v", err)
	}
	prov, entry := FindModel(loaded, "opencode-go", "deepseek-v4.1-flash")
	if prov == nil || entry == nil || entry.Name != "DeepSeek V4.1 Flash" || entry.ContextWindow != 128000 {
		t.Fatalf("unexpected FindModel result: prov=%+v entry=%+v", prov, entry)
	}
	if _, kimi := FindModel(loaded, "opencode-go", "kimi-k3.1-pro"); kimi == nil || kimi.Name != "Kimi K3.1 Pro" {
		t.Fatalf("expected live merged kimi entry with friendly name, got %+v", kimi)
	}
	if info := Lookup("deepseek-v4.1-flash"); info.DisplayName != "DeepSeek V4.1 Flash" || info.ContextWindow != 128000 {
		t.Fatalf("unexpected Lookup result from models.yaml: %+v", info)
	}

	if got := FitEffort("xhigh", []string{"low", "medium", "high"}); got != "high" {
		t.Fatalf("FitEffort mismatch: got %q", got)
	}
	if got := FitEffort("medium", []string{"none", "high"}); got != "high" {
		t.Fatalf("FitEffort should avoid silently picking none: got %q", got)
	}
	if ic := IconFor("claude-opus-5-5"); ic == "" {
		t.Fatal("expected icon for claude-opus-5-5")
	} else if svg := SVG(ic); len(svg) == 0 {
		t.Fatalf("expected SVG bytes for %q", ic)
	}
	_ = filepath.Base(catPath)
}
