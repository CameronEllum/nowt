package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"freehand/internal/platform"
	"gopkg.in/yaml.v3"
)

const DefaultModelsDevURL = "https://models.dev/api.json"

// ModelEntry describes one model under a provider in models.yaml.
type ModelEntry struct {
	ID            string   `yaml:"id" json:"id"`
	Name          string   `yaml:"name,omitempty" json:"name,omitempty"`
	ProviderID    string   `yaml:"provider_id,omitempty" json:"provider_id,omitempty"`
	ProviderName  string   `yaml:"provider_name,omitempty" json:"provider_name,omitempty"`
	ContextWindow int      `yaml:"context_window,omitempty" json:"context_window,omitempty"`
	MaxOutput     int      `yaml:"max_output,omitempty" json:"max_output,omitempty"`
	CostInput     float64  `yaml:"cost_input,omitempty" json:"cost_input,omitempty"`
	CostOutput    float64  `yaml:"cost_output,omitempty" json:"cost_output,omitempty"`
	CostCached    float64  `yaml:"cost_cached,omitempty" json:"cost_cached,omitempty"`
	Reasoning     bool     `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	Vision        bool     `yaml:"vision,omitempty" json:"vision,omitempty"`
	ToolCall      bool     `yaml:"tool_call,omitempty" json:"tool_call,omitempty"`
	Efforts       []string `yaml:"efforts,omitempty" json:"efforts,omitempty"`
	Source        string   `yaml:"source,omitempty" json:"source,omitempty"`
}

// ProviderCatalog groups models under one provider entry in models.yaml.
type ProviderCatalog struct {
	ID       string       `yaml:"id" json:"id"`
	Name     string       `yaml:"name" json:"name"`
	API      string       `yaml:"api,omitempty" json:"api,omitempty"`
	Protocol string       `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	Env      []string     `yaml:"env,omitempty" json:"env,omitempty"`
	Models   []ModelEntry `yaml:"models" json:"models"`
}

// Catalog is the root structure saved to $FREEHAND_HOME/models.yaml.
type Catalog struct {
	Version   int                         `yaml:"version" json:"version"`
	UpdatedAt string                      `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
	Source    string                      `yaml:"source,omitempty" json:"source,omitempty"`
	Providers map[string]*ProviderCatalog `yaml:"providers" json:"providers"`
}

// CatalogPath returns the location of the YAML model catalog ($FREEHAND_HOME/models.yaml).
func CatalogPath() string {
	return filepath.Join(platform.FreehandHome(), "models.yaml")
}

// NewCatalog initializes an empty Catalog.
func NewCatalog() *Catalog {
	return &Catalog{
		Version:   1,
		Providers: map[string]*ProviderCatalog{},
	}
}

// LoadCatalog reads models.yaml from path (returning an empty Catalog if missing).
func LoadCatalog(path string) (*Catalog, error) {
	if path == "" {
		path = CatalogPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return NewCatalog(), nil
		}
		return nil, err
	}
	cat := NewCatalog()
	if strings.TrimSpace(string(raw)) == "" {
		return cat, nil
	}
	if err := yaml.Unmarshal(raw, cat); err != nil {
		return nil, err
	}
	if cat.Providers == nil {
		cat.Providers = map[string]*ProviderCatalog{}
	}
	for pid, p := range cat.Providers {
		if p == nil {
			delete(cat.Providers, pid)
			continue
		}
		if p.ID == "" {
			p.ID = pid
		}
		for i := range p.Models {
			if p.Models[i].ProviderID == "" {
				p.Models[i].ProviderID = p.ID
			}
			if p.Models[i].ProviderName == "" {
				p.Models[i].ProviderName = p.Name
			}
		}
	}
	return cat, nil
}

// SaveCatalog atomically encodes cat as 2-space indented YAML to path.
func SaveCatalog(path string, cat *Catalog) error {
	if path == "" {
		path = CatalogPath()
	}
	if cat == nil {
		cat = NewCatalog()
	}
	if cat.Version == 0 {
		cat.Version = 1
	}
	if cat.Providers == nil {
		cat.Providers = map[string]*ProviderCatalog{}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cat); err != nil {
		return err
	}
	_ = enc.Close()
	return platform.AtomicWriteFile(path, buf.Bytes(), 0o600)
}

// IsFresh reports whether cat has providers and UpdatedAt is within maxAge.
func IsFresh(cat *Catalog, maxAge time.Duration) bool {
	if cat == nil || len(cat.Providers) == 0 || cat.UpdatedAt == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, cat.UpdatedAt)
	if err != nil {
		return false
	}
	return time.Since(ts) < maxAge
}

// FetchModelsDev downloads and normalizes https://models.dev/api.json (or custom URL).
func FetchModelsDev(ctx context.Context, apiURL string) (*Catalog, error) {
	if strings.TrimSpace(apiURL) == "" {
		apiURL = DefaultModelsDevURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "freehand-harness/0.1.5")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("models.dev HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rawProviders map[string]modelsDevProvider
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32*1024*1024)).Decode(&rawProviders); err != nil {
		return nil, fmt.Errorf("decode models.dev catalog: %w", err)
	}

	cat := NewCatalog()
	cat.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cat.Source = apiURL

	for pid, rp := range rawProviders {
		if len(rp.Models) == 0 {
			continue
		}
		name := rp.Name
		if name == "" {
			name = pid
		}
		proto := inferProtocol(pid, rp.NPM, rp.API)
		pc := &ProviderCatalog{
			ID:       pid,
			Name:     name,
			API:      rp.API,
			Protocol: proto,
			Env:      append([]string(nil), rp.Env...),
			Models:   make([]ModelEntry, 0, len(rp.Models)),
		}
		for mid, rm := range rp.Models {
			mName := rm.Name
			if mName == "" {
				mName = mid
			}
			vision := rm.Attachment
			if !vision {
				for _, mod := range rm.Modalities.Input {
					if strings.EqualFold(mod, "image") {
						vision = true
						break
					}
				}
			}
			pc.Models = append(pc.Models, ModelEntry{
				ID:            mid,
				Name:          mName,
				ProviderID:    pid,
				ProviderName:  name,
				ContextWindow: rm.Limit.Context,
				MaxOutput:     rm.Limit.Output,
				CostInput:     rm.Cost.Input,
				CostOutput:    rm.Cost.Output,
				CostCached:    rm.Cost.CacheRead,
				Reasoning:     rm.Reasoning,
				Vision:        vision,
				ToolCall:      rm.ToolCall,
				Source:        "models.dev",
			})
		}
		sort.Slice(pc.Models, func(i, j int) bool {
			return pc.Models[i].Name < pc.Models[j].Name
		})
		cat.Providers[pid] = pc
	}
	return cat, nil
}

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Name   string                    `json:"name"`
	API    string                    `json:"api"`
	NPM    string                    `json:"npm"`
	Env    []string                  `json:"env"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Reasoning  bool   `json:"reasoning"`
	Attachment bool   `json:"attachment"`
	ToolCall   bool   `json:"tool_call"`
	Modalities struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Cost struct {
		Input     float64 `json:"input"`
		Output    float64 `json:"output"`
		CacheRead float64 `json:"cache_read"`
	} `json:"cost"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
}

func inferProtocol(pid, npm, api string) string {
	low := strings.ToLower(pid)
	lowNPM := strings.ToLower(npm)
	switch {
	case low == "github-copilot" || strings.Contains(low, "copilot"):
		return "copilot"
	case low == "anthropic" || low == "google-vertex-anthropic" || strings.Contains(lowNPM, "anthropic"):
		return "anthropic"
	case low == "openai" || low == "chatgpt" || strings.Contains(api, "openai.azure.com"):
		return "openai-responses"
	default:
		return "openai-chat"
	}
}

// MergeLiveModels adds or updates a provider's model IDs discovered live via /v1/models
// while preserving any richer display names and metadata already present in cat.
func MergeLiveModels(cat *Catalog, provID, provName, apiBase, protocol string, envVars []string, modelIDs []string) {
	if cat == nil || provID == "" {
		return
	}
	if cat.Providers == nil {
		cat.Providers = map[string]*ProviderCatalog{}
	}
	pc, ok := cat.Providers[provID]
	if !ok {
		if provName == "" {
			provName = provID
		}
		pc = &ProviderCatalog{
			ID:       provID,
			Name:     provName,
			API:      apiBase,
			Protocol: protocol,
			Env:      append([]string(nil), envVars...),
		}
		cat.Providers[provID] = pc
	} else {
		if provName != "" && pc.Name == "" {
			pc.Name = provName
		}
		if apiBase != "" {
			pc.API = apiBase
		}
		if protocol != "" {
			pc.Protocol = protocol
		}
		if len(envVars) > 0 && len(pc.Env) == 0 {
			pc.Env = append([]string(nil), envVars...)
		}
	}

	existing := make(map[string]int, len(pc.Models))
	for i, m := range pc.Models {
		existing[m.ID] = i
	}
	for _, mid := range modelIDs {
		mid = strings.TrimSpace(mid)
		if mid == "" {
			continue
		}
		if _, found := existing[mid]; found {
			continue
		}
		existing[mid] = len(pc.Models)
		pc.Models = append(pc.Models, ModelEntry{
			ID:           mid,
			Name:         FriendlyModelName(mid),
			ProviderID:   pc.ID,
			ProviderName: pc.Name,
			Source:       "live",
		})
	}
}

// FindModel looks up (providerID, modelID) inside cat, or searches across providers if providerID is "".
func FindModel(cat *Catalog, providerID, modelID string) (*ProviderCatalog, *ModelEntry) {
	if cat == nil || modelID == "" {
		return nil, nil
	}
	if providerID != "" {
		if pc, ok := cat.Providers[providerID]; ok && pc != nil {
			for i := range pc.Models {
				if pc.Models[i].ID == modelID {
					return pc, &pc.Models[i]
				}
			}
		}
	}
	keys := make([]string, 0, len(cat.Providers))
	for k := range cat.Providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pc := cat.Providers[k]
		if pc == nil {
			continue
		}
		for i := range pc.Models {
			if pc.Models[i].ID == modelID {
				return pc, &pc.Models[i]
			}
		}
	}
	return nil, nil
}

// FriendlyModelName turns a raw ID like "deepseek-v4.1-flash" into "DeepSeek V4.1 Flash"
// when models.dev metadata is not available.
func FriendlyModelName(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	// Strip provider prefix if present (e.g. "moonshotai/kimi-k3.1-pro")
	if _, after, ok := strings.Cut(id, "/"); ok && after != "" {
		id = after
	}
	repl := map[string]string{
		"gpt":      "GPT",
		"deepseek": "DeepSeek",
		"kimi":     "Kimi",
		"glm":      "GLM",
		"minimax":  "MiniMax",
		"claude":   "Claude",
		"gemini":   "Gemini",
		"qwen":     "Qwen",
		"grok":     "Grok",
		"llama":    "Llama",
		"o1":       "o1",
		"o3":       "o3",
		"o4":       "o4",
		"pro":      "Pro",
		"flash":    "Flash",
		"mini":     "Mini",
		"nano":     "Nano",
		"max":      "Max",
		"ultra":    "Ultra",
		"opus":     "Opus",
		"sonnet":   "Sonnet",
		"haiku":    "Haiku",
	}
	parts := strings.Split(id, "-")
	for i, pt := range parts {
		low := strings.ToLower(pt)
		if nice, ok := repl[low]; ok {
			parts[i] = nice
		} else if strings.HasPrefix(low, "v") && len(low) > 1 {
			parts[i] = "V" + low[1:]
		} else if len(pt) > 0 {
			parts[i] = strings.ToUpper(pt[:1]) + pt[1:]
		}
	}
	return strings.Join(parts, " ")
}
