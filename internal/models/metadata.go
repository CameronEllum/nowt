package models

import (
	"net/url"
	"sort"
	"strings"
)

var (
	Levels         = []string{"none", "low", "medium", "high", "xhigh", "max"}
	DefaultEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	levelSet       = map[string]bool{"none": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
)

type HostProvider struct {
	Suffix  string
	Service string
}

var HostProviders = []HostProvider{
	{"api.openai.com", "openai"},
	{"chatgpt.com", "openai"},
	{"api.anthropic.com", "anthropic"},
	{"generativelanguage.googleapis.com", "google"},
	{"api.x.ai", "xai"},
	{"api.groq.com", "groq"},
	{"api.mistral.ai", "mistral"},
	{"amazonaws.com", "amazon-bedrock"},
	{"openai.azure.com", "azure"},
	{"services.ai.azure.com", "azure-cognitive-services"},
	{"services.ai.azure.com", "azure"},
	{"aiplatform.googleapis.com", "google-vertex"},
	{"aiplatform.googleapis.com", "google-vertex-anthropic"},
}

// ModelInfo describes capabilities and pricing for a model ID.
type ModelInfo struct {
	DisplayName     string   `json:"display_name,omitempty"`
	ContextWindow   int      `json:"context_window,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	InputModalities []string `json:"input_modalities,omitempty"`
	Reasoning       *bool    `json:"reasoning,omitempty"`
	Visibility      string   `json:"visibility,omitempty"`
	Pricing         *Pricing `json:"pricing,omitempty"`
}

// Pricing holds per-1M-token USD rates from a catalog entry.
type Pricing struct {
	Input       float64 `json:"input,omitempty"`
	CachedInput float64 `json:"cached_input,omitempty"`
	CacheWrite  float64 `json:"cache_write,omitempty"`
	Output      float64 `json:"output,omitempty"`
}

// CatalogModels returns all models loaded from $FREEHAND_HOME/models.yaml (or empty if not fetched yet).
func Bundled() map[string]ModelInfo {
	cat, err := LoadCatalog(CatalogPath())
	if err != nil || cat == nil {
		return map[string]ModelInfo{}
	}
	out := map[string]ModelInfo{}
	for _, p := range cat.Providers {
		if p == nil {
			continue
		}
		for _, m := range p.Models {
			reasoning := m.Reasoning
			var mods []string
			if m.Vision {
				mods = append(mods, "image")
			}
			out[m.ID] = CleanInfo(ModelInfo{
				DisplayName:     m.Name,
				ContextWindow:   m.ContextWindow,
				MaxOutputTokens: m.MaxOutput,
				InputModalities: mods,
				Reasoning:       &reasoning,
				Pricing: &Pricing{
					Input:       m.CostInput,
					CachedInput: m.CostCached,
					Output:      m.CostOutput,
				},
			})
		}
	}
	return out
}

// BundledEfforts returns per-service effort maps derived from models.yaml when present.
func BundledEfforts() map[string]map[string]string {
	cat, err := LoadCatalog(CatalogPath())
	if err != nil || cat == nil {
		return map[string]map[string]string{}
	}
	raw := map[string]map[string]string{}
	for pid, p := range cat.Providers {
		if p == nil {
			continue
		}
		mMap := map[string]string{}
		for _, m := range p.Models {
			if len(m.Efforts) > 0 {
				mMap[m.ID] = strings.Join(m.Efforts, ",")
			}
		}
		if len(mMap) > 0 {
			raw[pid] = mMap
		}
	}
	return CleanEfforts(raw)
}

// Lookup returns metadata for model ID from $FREEHAND_HOME/models.yaml.
func Lookup(model string) ModelInfo {
	cat, err := LoadCatalog(CatalogPath())
	if err != nil || cat == nil {
		return ModelInfo{}
	}
	_, m := FindModel(cat, "", model)
	if m == nil {
		return ModelInfo{}
	}
	reasoning := m.Reasoning
	var mods []string
	if m.Vision {
		mods = append(mods, "image")
	}
	return CleanInfo(ModelInfo{
		DisplayName:     m.Name,
		ContextWindow:   m.ContextWindow,
		MaxOutputTokens: m.MaxOutput,
		InputModalities: mods,
		Reasoning:       &reasoning,
		Pricing: &Pricing{
			Input:       m.CostInput,
			CachedInput: m.CostCached,
			Output:      m.CostOutput,
		},
	})
}

// CleanInfo sanitizes capability bounds.
func CleanInfo(v ModelInfo) ModelInfo {
	var out ModelInfo
	out.DisplayName = v.DisplayName
	if v.ContextWindow > 0 && v.ContextWindow <= 100_000_000 {
		out.ContextWindow = v.ContextWindow
	}
	if v.MaxOutputTokens > 0 && v.MaxOutputTokens <= 100_000_000 {
		out.MaxOutputTokens = v.MaxOutputTokens
	}
	if len(v.InputModalities) > 0 {
		seen := map[string]bool{}
		for _, m := range v.InputModalities {
			if m != "" && !seen[m] {
				seen[m] = true
				out.InputModalities = append(out.InputModalities, m)
			}
		}
		sort.Strings(out.InputModalities)
	}
	out.Reasoning = v.Reasoning
	out.Visibility = v.Visibility
	out.Pricing = v.Pricing
	return out
}

// CleanEfforts validates effort strings against Levels.
func CleanEfforts(raw map[string]map[string]string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for svc, models := range raw {
		if svc == "" || models == nil {
			continue
		}
		cleaned := map[string]string{}
		for m, lvls := range models {
			if m == "" {
				continue
			}
			valid := true
			for _, f := range strings.Fields(lvls) {
				if !levelSet[f] {
					valid = false
					break
				}
			}
			if valid {
				cleaned[m] = lvls
			}
		}
		if len(cleaned) > 0 {
			out[svc] = cleaned
		}
	}
	return out
}

// Efforts looks up published reasoning effort levels for model at apiBase across tables.
// Returns (levels, true) if found (empty slice means cannot be set), or (nil, false) when unknown.
func Efforts(tables []map[string]map[string]string, apiBase, model string) ([]string, bool) {
	u, _ := url.Parse(apiBase)
	host := strings.ToLower(u.Hostname())
	if host == "" || model == "" {
		return nil, false
	}
	var services []string
	for _, hp := range HostProviders {
		if host == hp.Suffix || strings.HasSuffix(host, "."+hp.Suffix) {
			services = append(services, hp.Service)
		}
	}
	services = append(services, host)

	plain := strings.SplitN(model, "@", 2)[0]
	parts := strings.Split(plain, "/")
	bare := parts[len(parts)-1]
	candidates := uniqueStrings([]string{model, plain, bare, plain + "@default"})

	for _, table := range tables {
		if table == nil {
			continue
		}
		for _, svc := range services {
			found := table[svc]
			if found == nil {
				continue
			}
			for _, name := range candidates {
				if lvls, ok := found[name]; ok {
					return strings.Fields(lvls), true
				}
			}
		}
	}
	return nil, false
}

// FitEffort snaps effort to the nearest supported level in offered (preferring higher on a tie, never silently turning off thinking).
func FitEffort(effort string, offered []string) string {
	if len(offered) == 0 {
		return effort
	}
	for _, o := range offered {
		if o == effort {
			return effort
		}
	}
	rank := map[string]int{"none": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}
	target, ok := rank[effort]
	if !ok {
		return offered[len(offered)-1]
	}
	best := offered[0]
	bestDist := 999
	for _, o := range offered {
		if o == "none" && effort != "none" && len(offered) > 1 {
			continue
		}
		r, ok := rank[o]
		if !ok {
			continue
		}
		d := r - target
		if d < 0 {
			d = -d
		}
		if d < bestDist || (d == bestDist && r > rank[best]) {
			best = o
			bestDist = d
		}
	}
	return best
}

// BuildFromCatalog parses a models.dev api.json structure into ModelInfo and per-service effort tables.
func BuildFromCatalog(catalog map[string]any) (map[string]ModelInfo, map[string]map[string]string) {
	groups := map[string][]ModelInfo{}
	efforts := map[string]map[string]string{}

	for provName, rawProv := range catalog {
		prov, ok := rawProv.(map[string]any)
		if !ok {
			continue
		}
		modelsMap, ok := prov["models"].(map[string]any)
		if !ok {
			continue
		}
		apiStr, _ := prov["api"].(string)
		svc := provName
		if apiStr != "" {
			if u, err := url.Parse(apiStr); err == nil && u.Hostname() != "" {
				svc = strings.ToLower(u.Hostname())
			}
		}
		for mName, rawInfo := range modelsMap {
			info, ok := rawInfo.(map[string]any)
			if !ok || mName == "" {
				continue
			}
			var mi ModelInfo
			if dn, _ := info["name"].(string); dn != "" {
				mi.DisplayName = dn
			}
			if lim, ok := info["limit"].(map[string]any); ok {
				if cw, ok := lim["context"].(float64); ok && cw > 0 {
					mi.ContextWindow = int(cw)
				}
				if mo, ok := lim["output"].(float64); ok && mo > 0 {
					mi.MaxOutputTokens = int(mo)
				}
			}
			if mod, ok := info["modalities"].(map[string]any); ok {
				if inp, ok := mod["input"].([]any); ok {
					for _, x := range inp {
						if s, ok := x.(string); ok && s != "" {
							mi.InputModalities = append(mi.InputModalities, s)
						}
					}
				}
			}
			if r, ok := info["reasoning"].(bool); ok {
				mi.Reasoning = &r
			}
			if cost, ok := info["cost"].(map[string]any); ok {
				var pr Pricing
				pr.Input, _ = cost["input"].(float64)
				pr.CachedInput, _ = cost["cache_read"].(float64)
				pr.CacheWrite, _ = cost["cache_write"].(float64)
				pr.Output, _ = cost["output"].(float64)
				if pr.Input > 0 || pr.Output > 0 {
					mi.Pricing = &pr
				}
			}
			cleaned := CleanInfo(mi)
			if cleaned.ContextWindow > 0 || cleaned.MaxOutputTokens > 0 || len(cleaned.InputModalities) > 0 || cleaned.Reasoning != nil || cleaned.Pricing != nil {
				groups[mName] = append(groups[mName], cleaned)
			}

			if lvls, ok := parseEffortOptions(info["reasoning_options"]); ok {
				if efforts[svc] == nil {
					efforts[svc] = map[string]string{}
				}
				if prev, exists := efforts[svc][mName]; exists {
					efforts[svc][mName] = intersectLevels(prev, lvls)
				} else {
					efforts[svc][mName] = lvls
				}
			}
		}
	}

	// Add bare aliases when they do not shadow an exact ID.
	aliases := map[string][]ModelInfo{}
	for name, entries := range groups {
		parts := strings.Split(name, "/")
		bare := parts[len(parts)-1]
		if bare != "" && len(groups[bare]) == 0 {
			aliases[bare] = append(aliases[bare], entries...)
		}
	}
	for k, v := range aliases {
		groups[k] = v
	}

	merged := make(map[string]ModelInfo, len(groups))
	for name, entries := range groups {
		var m ModelInfo
		var modSet map[string]bool
		allReason := true
		hasReason := false
		for idx, e := range entries {
			if m.DisplayName == "" {
				m.DisplayName = e.DisplayName
			}
			if e.ContextWindow > 0 && (m.ContextWindow == 0 || e.ContextWindow < m.ContextWindow) {
				m.ContextWindow = e.ContextWindow
			}
			if e.MaxOutputTokens > 0 && (m.MaxOutputTokens == 0 || e.MaxOutputTokens < m.MaxOutputTokens) {
				m.MaxOutputTokens = e.MaxOutputTokens
			}
			if len(e.InputModalities) > 0 {
				if modSet == nil && idx == 0 {
					modSet = map[string]bool{}
					for _, x := range e.InputModalities {
						modSet[x] = true
					}
				} else if modSet != nil {
					cur := map[string]bool{}
					for _, x := range e.InputModalities {
						if modSet[x] {
							cur[x] = true
						}
					}
					modSet = cur
				}
			}
			if e.Reasoning != nil {
				hasReason = true
				if !*e.Reasoning {
					allReason = false
				}
			}
			if m.Pricing == nil && e.Pricing != nil {
				m.Pricing = e.Pricing
			}
		}
		for k := range modSet {
			m.InputModalities = append(m.InputModalities, k)
		}
		if hasReason {
			m.Reasoning = &allReason
		}
		merged[name] = CleanInfo(m)
	}
	return merged, CleanEfforts(efforts)
}

func parseEffortOptions(raw any) (string, bool) {
	arr, ok := raw.([]any)
	if !ok {
		return "", false
	}
	if len(arr) == 0 {
		return "", true
	}
	lvls := map[string]bool{}
	toggle := false
	known := false
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch m["type"] {
		case "effort":
			if vals, ok := m["values"].([]any); ok {
				known = true
				for _, v := range vals {
					if s, ok := v.(string); ok && levelSet[s] {
						lvls[s] = true
					}
				}
			}
		case "toggle":
			known = true
			toggle = true
		}
	}
	if !known {
		return "", false
	}
	if toggle {
		lvls["none"] = true
		if len(lvls) == 1 {
			lvls["high"] = true
		}
	}
	var ordered []string
	for _, l := range Levels {
		if lvls[l] {
			ordered = append(ordered, l)
		}
	}
	return strings.Join(ordered, " "), true
}

func intersectLevels(a, b string) string {
	bSet := map[string]bool{}
	for _, f := range strings.Fields(b) {
		bSet[f] = true
	}
	var out []string
	for _, f := range strings.Fields(a) {
		if bSet[f] {
			out = append(out, f)
		}
	}
	return strings.Join(out, " ")
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
