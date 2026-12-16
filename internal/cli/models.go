package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"freehand/internal/auth"
	"freehand/internal/connections"
	"freehand/internal/models"
	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
	"gopkg.in/yaml.v3"
)

func cmdModels(args []string) int {
	var provFilter string
	var refresh bool
	var connectedOnly bool
	var outJSON, outYAML bool
	catalogURL := models.DefaultModelsDevURL

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			printModelsHelp()
			return 0
		case "--provider", "-p":
			if i+1 < len(args) {
				provFilter = strings.TrimSpace(args[i+1])
				i++
			}
		case "--refresh", "--sync":
			refresh = true
		case "--connected":
			connectedOnly = true
		case "--json":
			outJSON = true
		case "--yaml":
			outYAML = true
		case "--catalog-url":
			if i+1 < len(args) {
				catalogURL = args[i+1]
				i++
			}
		}
	}

	cwd, _ := os.Getwd()
	cfg := session.NewConfig(cwd, true, nil)

	var cat *models.Catalog
	var err error
	if refresh {
		s := session.LoadSettings()
		if customURL, _ := s["model_catalog_url"].(string); customURL != "" && catalogURL == models.DefaultModelsDevURL {
			catalogURL = customURL
		}
		cat, err = models.FetchModelsDev(context.Background(), catalogURL)
		if err != nil {
			cat, _ = models.LoadCatalog(models.CatalogPath())
			if cat == nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		if live, dErr := connections.DiscoverModels(context.Background(), cfg); dErr == nil && len(live) > 0 {
			var ids []string
			for _, item := range live {
				if slug := item["slug"]; slug != "" {
					ids = append(ids, slug)
				}
			}
			pid, pname := inferCLIProviderMeta(cfg)
			var envs []string
			if e := fhruntime.CfgString(cfg, "api_key_env", ""); e != "" {
				envs = []string{e}
			}
			models.MergeLiveModels(cat, pid, pname, fhruntime.CfgString(cfg, "api_base", ""), fhruntime.CfgString(cfg, "provider", ""), envs, ids)
			cat.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if sErr := models.SaveCatalog(models.CatalogPath(), cat); sErr != nil {
			fmt.Fprintln(os.Stderr, sErr)
			return 1
		}
	} else {
		cat, _ = models.LoadCatalog(models.CatalogPath())
		if cat == nil {
			cat = models.NewCatalog()
		}
		// Best-effort live discovery for active endpoint when catalog is still empty.
		if len(cat.Providers) == 0 {
			if live, dErr := connections.DiscoverModels(context.Background(), cfg); dErr == nil && len(live) > 0 {
				var ids []string
				for _, item := range live {
					if slug := item["slug"]; slug != "" {
						ids = append(ids, slug)
					}
				}
				pid, pname := inferCLIProviderMeta(cfg)
				var envs []string
				if e := fhruntime.CfgString(cfg, "api_key_env", ""); e != "" {
					envs = []string{e}
				}
				models.MergeLiveModels(cat, pid, pname, fhruntime.CfgString(cfg, "api_base", ""), fhruntime.CfgString(cfg, "provider", ""), envs, ids)
			}
		}
	}

	store := auth.NewStore("")
	connSet := cliConnectedProviders(cfg, store)

	filtered := &models.Catalog{
		Version:   cat.Version,
		UpdatedAt: cat.UpdatedAt,
		Source:    cat.Source,
		Providers: map[string]*models.ProviderCatalog{},
	}
	var list []*models.ProviderCatalog
	for pid, pc := range cat.Providers {
		if pc == nil || len(pc.Models) == 0 {
			continue
		}
		if provFilter != "" && !strings.EqualFold(pid, provFilter) && !strings.Contains(strings.ToLower(pc.Name), strings.ToLower(provFilter)) {
			continue
		}
		isConn := isProviderConnected(pc, connSet, store)
		if connectedOnly && !isConn {
			continue
		}
		filtered.Providers[pid] = pc
		list = append(list, pc)
	}

	sort.Slice(list, func(i, j int) bool {
		ci := isProviderConnected(list[i], connSet, store)
		cj := isProviderConnected(list[j], connSet, store)
		if ci != cj {
			return ci
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})

	if outJSON {
		b, _ := json.MarshalIndent(filtered, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	if outYAML {
		enc := yaml.NewEncoder(os.Stdout)
		enc.SetIndent(2)
		_ = enc.Encode(filtered)
		_ = enc.Close()
		return 0
	}

	if len(list) == 0 {
		fmt.Printf("No models found in %s. Run `freehand models --refresh` to fetch models.dev and connected providers.\n", models.CatalogPath())
		return 0
	}

	for _, pc := range list {
		status := ""
		if isProviderConnected(pc, connSet, store) {
			status = " [connected]"
		}
		fmt.Printf("\n%s (%s)%s\n", pc.Name, pc.ID, status)
		for _, m := range pc.Models {
			name := m.Name
			if name == "" {
				name = m.ID
			}
			ctxStr := "-"
			if m.ContextWindow > 0 {
				if m.ContextWindow >= 1_000_000 {
					ctxStr = fmt.Sprintf("%.1fM", float64(m.ContextWindow)/1_000_000)
				} else {
					ctxStr = fmt.Sprintf("%dK", m.ContextWindow/1000)
				}
			}
			costStr := ""
			if m.CostInput > 0 || m.CostOutput > 0 {
				costStr = fmt.Sprintf("$%.2f/$%.2f", m.CostInput, m.CostOutput)
			}
			var tags string
			if m.Reasoning {
				tags += "R"
			}
			if m.Vision {
				tags += "V"
			}
			fmt.Printf("  %-32s %-28s %6s  %-13s %s\n", name, m.ID, ctxStr, costStr, tags)
		}
	}
	return 0
}

func printModelsHelp() {
	fmt.Println(`Usage: freehand models [options]

List available models grouped by provider with display names, context limits,
pricing, and capabilities from models.yaml and live endpoints.

Options:
  --refresh, --sync      Fetch models.dev & active endpoint and save to models.yaml
  --connected            Only show providers with configured credentials/OAuth
  --provider, -p <id>    Filter by provider ID or name
  --json                 Output JSON
  --yaml                 Output YAML
  --catalog-url <url>    Override models.dev API URL`)
}

func cliConnectedProviders(cfg map[string]any, store *auth.Store) map[string]bool {
	out := map[string]bool{}
	keys := store.APIKeys()
	hasEnv := func(env string) bool {
		return env != "" && (keys[env] != "" || os.Getenv(env) != "")
	}
	for id, spec := range session.Services {
		if hasEnv(spec.APIKeyEnv) {
			out[id] = true
		}
	}
	if store.HasChatGPTLogin() {
		out["openai"] = true
	}
	for _, st := range auth.DefaultRegistry().Statuses(store) {
		if st.SignedIn {
			out[st.Info.Name] = true
			for _, p := range st.Info.Providers {
				out[p] = true
			}
		}
	}
	if hasEnv(fhruntime.CfgString(cfg, "api_key_env", "")) {
		pid, _ := inferCLIProviderMeta(cfg)
		out[pid] = true
	}
	return out
}

func isProviderConnected(pc *models.ProviderCatalog, conn map[string]bool, store *auth.Store) bool {
	if conn[pc.ID] || conn[pc.Protocol] {
		return true
	}
	keys := store.APIKeys()
	for _, env := range pc.Env {
		if keys[env] != "" || os.Getenv(env) != "" {
			return true
		}
	}
	return false
}

func inferCLIProviderMeta(cfg map[string]any) (string, string) {
	proto := fhruntime.CfgString(cfg, "provider", fhruntime.ProviderChat)
	base := strings.ToLower(fhruntime.CfgString(cfg, "api_base", ""))
	envVar := fhruntime.CfgString(cfg, "api_key_env", "")
	switch {
	case strings.Contains(base, "opencode.ai/zen/go") || envVar == "OPENCODE_API_KEY":
		return "opencode-go", "OpenCode Go"
	case strings.Contains(base, "openrouter.ai"):
		return "openrouter", "OpenRouter"
	case strings.Contains(base, "api.deepseek.com"):
		return "deepseek", "DeepSeek"
	case strings.Contains(base, "api.anthropic.com"):
		return "anthropic", "Anthropic"
	case strings.Contains(base, "githubcopilot.com"):
		return "github-copilot", "GitHub Copilot"
	case proto == fhruntime.ProviderResponses:
		return "openai", "OpenAI"
	case proto == fhruntime.ProviderAnthropic:
		return "anthropic", "Anthropic"
	case proto == fhruntime.ProviderCopilot:
		return "github-copilot", "GitHub Copilot"
	default:
		if envVar != "" {
			return strings.ToLower(strings.TrimSuffix(envVar, "_API_KEY")), envVar
		}
		return proto, proto
	}
}
