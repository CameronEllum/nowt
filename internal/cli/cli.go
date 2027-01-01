package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"nowt/internal/acp"
	"nowt/internal/auth"
	"nowt/internal/export"
	"nowt/internal/mcp"
	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/stats"
	"golang.org/x/term"
)

// Pluggable entrypoints populated by main (web server/daemon in M4, Bubble Tea TUI in M5).
var (
	RunWebFunc         func(args []string) int
	RunInteractiveFunc func(opts RunOptions) int
)

// RunOptions holds parsed top-level CLI options.
type RunOptions struct {
	PrintTask    string
	HasPrint     bool
	JSONOutput   bool
	Continue     bool
	// ContinueExplicit is set when -c/--continue was named: only then is a missing session an error.
	ContinueExplicit bool
	Resume           string
	HasResume    bool
	Fork         bool
	Model        string
	Effort       string
	Provider     string
	APIBase      string
	APIKeyEnv    string
	Shell        string
	Backend      string
	OpenCodeURL  string
	FirstMessage string
}

var subcommands = map[string]bool{
	"login": true, "logout": true, "status": true, "auth": true,
	"models": true, "sessions": true, "trace": true, "skills": true,
	"config": true,
	"mcp": true, "acp": true, "web": true, "stats": true,
	"doctor": true, "gc": true, "update": true, "rebuild": true, "check": true,
}

// Main dispatches CLI arguments and returns the process exit code.
func Main(args []string) int {
	for _, a := range args {
		if a == "--version" {
			fmt.Printf("nowt %s\n", fhruntime.Version)
			return 0
		}
		if a == "-h" || a == "--help" {
			// Let subcommand help pass through if a subcommand precedes it.
			break
		}
	}

	opts, subcmd, subArgs, showHelp, err := parseTopLevel(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if showHelp && subcmd == "" {
		printHelp()
		return 0
	}

	// Config validation before dispatch (skipped for `web`, `config`, and `update` so recovery/inspection remains reachable).
	if subcmd != "web" && subcmd != "config" && subcmd != "update" {
		if _, err := session.ReadSettings(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}

	if subcmd != "" {
		return dispatchSubcommand(subcmd, subArgs, opts)
	}

	if opts.HasPrint && opts.FirstMessage != "" {
		fmt.Fprintln(os.Stderr, "error: cannot combine a positional prompt with -p/--print")
		return 2
	}

	if opts.HasPrint {
		return RunHeadless(opts)
	}

	if RunInteractiveFunc == nil {
		fmt.Fprintln(os.Stderr, "Interactive TUI is not wired in this build. Use -p/--print for headless mode.")
		return 2
	}
	return RunInteractiveFunc(opts)
}

func parseTopLevel(args []string) (opts RunOptions, subcmd string, subArgs []string, showHelp bool, err error) {
	opts.Continue = true
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if a == "-h" || a == "--help" {
			showHelp = true
			i++
			continue
		}
		if subcommands[a] {
			subcmd = a
			subArgs = args[i+1:]
			return opts, subcmd, subArgs, showHelp, nil
		}
		switch a {
		case "-p", "--print":
			opts.HasPrint = true
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("%s requires a task argument", a)
			}
			opts.PrintTask = args[i+1]
			i += 2
		case "--json":
			opts.JSONOutput = true
			i++
		case "-c", "--continue":
			opts.Continue = true
			opts.ContinueExplicit = true
			i++
		case "--no-continue":
			opts.Continue = false
			i++
		case "--resume":
			opts.HasResume = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !subcommands[args[i+1]] {
				opts.Resume = args[i+1]
				i += 2
			} else {
				i++
			}
		case "--fork", "--fork-session":
			opts.Fork = true
			i++
		case "--model":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--model requires a value")
			}
			opts.Model = args[i+1]
			i += 2
		case "--effort":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--effort requires a value")
			}
			opts.Effort = args[i+1]
			i += 2
		case "--provider":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--provider requires a value")
			}
			opts.Provider = args[i+1]
			i += 2
		case "--api-base":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--api-base requires a value")
			}
			opts.APIBase = args[i+1]
			i += 2
		case "--api-key-env":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--api-key-env requires a value")
			}
			opts.APIKeyEnv = args[i+1]
			i += 2
		case "--shell":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--shell requires a value")
			}
			opts.Shell = args[i+1]
			i += 2
		case "--backend":
			if i+1 >= len(args) {
				return opts, "", nil, false, fmt.Errorf("--backend requires a value (native|opencode)")
			}
			opts.Backend = strings.ToLower(strings.TrimSpace(args[i+1]))
			if opts.Backend != "native" && opts.Backend != "opencode" {
				return opts, "", nil, false, fmt.Errorf("unknown backend %q (expected native or opencode)", args[i+1])
			}
			i += 2
		case "--opencode":
			opts.Backend = "opencode"
			if i+1 < len(args) && (strings.HasPrefix(args[i+1], "http://") || strings.HasPrefix(args[i+1], "https://")) {
				opts.OpenCodeURL = args[i+1]
				i += 2
			} else {
				i++
			}
		default:
			if strings.HasPrefix(a, "-") {
				return opts, "", nil, false, fmt.Errorf("unknown flag: %s", a)
			}
			if opts.FirstMessage == "" {
				opts.FirstMessage = a
			}
			i++
		}
	}
	if i < len(args) && opts.FirstMessage == "" {
		opts.FirstMessage = strings.Join(args[i:], " ")
	}
	if opts.Shell != "" {
		if _, sErr := platform.ResolveShell(opts.Shell); sErr != nil {
			return opts, "", nil, false, sErr
		}
	}
	if opts.Provider == fhruntime.ProviderChat && opts.APIBase == "" && opts.Model == "" {
		return opts, "", nil, false, fmt.Errorf("openai-chat requires --api-base and --model")
	}
	return opts, "", nil, showHelp, nil
}

func (o RunOptions) Overrides() map[string]any {
	m := map[string]any{}
	if o.Model != "" {
		m["model"] = o.Model
	}
	if o.Effort != "" {
		m["reasoning_effort"] = o.Effort
	}
	if o.Provider != "" {
		m["provider"] = o.Provider
	}
	if o.APIBase != "" {
		m["api_base"] = o.APIBase
	}
	if o.APIKeyEnv != "" {
		m["api_key_env"] = o.APIKeyEnv
	}
	if o.Shell != "" {
		m["shell"] = o.Shell
	}
	return m
}

func dispatchSubcommand(cmd string, args []string, top RunOptions) int {
	switch cmd {
	case "login":
		return cmdLogin(args)
	case "logout":
		return cmdLogout(args)
	case "status":
		return cmdStatus()
	case "config":
		return cmdConfig(args)
	case "auth":
		return cmdAuth(args)
	case "models":
		return cmdModels(args)
	case "sessions":
		return cmdSessions(args)
	case "trace":
		return cmdTrace(args)
	case "skills":
		return cmdSkills()
	case "mcp":
		return cmdMCP(args)
	case "acp":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		srv := acp.NewServer(top.Overrides(), os.Stdin, os.Stdout)
		if err := srv.Run(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "web":
		if RunWebFunc == nil {
			fmt.Fprintln(os.Stderr, "Web server is not wired in this build.")
			return 1
		}
		return RunWebFunc(args)
	case "stats":
		return cmdStats(args)
	case "doctor":
		return cmdDoctor()
	case "gc":
		return cmdGC(args)
	case "update":
		return cmdUpdate(args)
	case "rebuild":
		return cmdRebuild(args)
	case "check":
		return cmdCheck(args)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		return 2
	}
}

func printHelp() {
	fmt.Print(`Nowt — Minimalist AI Coding Agent Harness (Go port, Linux + Windows)

Usage:
  nowt [options] [MESSAGE]
  nowt -p TASK [--json] [options]
  nowt <command> [args]

Commands:
  login [service|plugin]   Sign in with ChatGPT, an OAuth plugin, or save an API key
  logout [service|plugin]  Sign out and remove saved credentials
  status                   Show active OAuth logins and configured API keys
  config [path|edit]       Show global config path & YAML, or open in $EDITOR
  auth plugins             List built-in, declarative JSON, and executable OAuth plugins
  models [--sync]          List available models or sync models.dev catalog
  sessions [list|export|rm] Manage saved sessions
  trace [ID]               Inspect or verify lossless call traces
  skills                   List discovered skills in the current directory
  mcp [list|add|remove|tools|call] Interact with configured MCP servers
  acp                      Run ACP v1 JSON-RPC server over stdio
  web [--port N]           Start the Nowt Web API server
  stats [--days N]         Show token usage across Nowt, Codex, and Claude Code
  doctor                   Run offline environment and security checks
  gc [--days N] [--dry-run] Reclaim old trash, traces, outputs, and snapshots
  update [--check] [--force] Check for and install the latest Nowt release
  rebuild                  Rebuild nowt from the local source tree (renames the running exe)  
  check [service]          Run live end-to-end provider checks

Options:
  -p, --print TASK         Headless single-task mode ('-' reads stdin)
      --json               Emit NDJSON events in headless mode
  -c, --continue           Continue the most recent session here (default)
      --no-continue        Start a new session instead of continuing
      --resume [ID]        Resume session by ID prefix
      --fork               Fork the resumed session before opening
      --model NAME         Override model
      --effort LEVEL       Override reasoning effort (none|low|medium|high|xhigh|max)
      --provider NAME      Override provider (openai-responses|openai-codex|claude-code|anthropic|openai-chat|copilot)
      --api-base URL       Override API base URL
      --api-key-env VAR    Override API key environment variable
      --shell MODE         Shell tool: auto (bash on Linux, pwsh on Windows), bash, pwsh, powershell, cmd
      --backend NAME       Agent backend: native (default) or opencode
      --opencode [URL]     Use OpenCode v2 server backend (auto-discovers running service if URL omitted)
      --version            Print version
`)
}

func cmdLogin(args []string) int {
	service := "chatgpt"
	var keyEnv, region, resource, deployment, project string
	var makeDefault, newAcct, noBrowser, allowPlaintext bool
	port := auth.ChatGPTDefaultPort

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--key-env":
			if i+1 < len(args) {
				keyEnv = args[i+1]
				i++
			}
		case "--default":
			makeDefault = true
		case "--region":
			if i+1 < len(args) {
				region = args[i+1]
				i++
			}
		case "--resource":
			if i+1 < len(args) {
				resource = args[i+1]
				i++
			}
		case "--deployment":
			if i+1 < len(args) {
				deployment = args[i+1]
				i++
			}
		case "--project":
			if i+1 < len(args) {
				project = args[i+1]
				i++
			}
		case "--new-account":
			newAcct = true
		case "--port":
			if i+1 < len(args) {
				port, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "--no-browser":
			noBrowser = true
		case "--allow-plaintext":
			allowPlaintext = true
		default:
			if !strings.HasPrefix(args[i], "-") {
				service = args[i]
			}
		}
	}

	store := auth.NewStore("")
	reg := auth.DefaultRegistry()

	// Check if service matches a registered OAuth plugin (chatgpt, google, copilot, or user plugin).
	if keyEnv == "" {
		if plug, ok := reg.Get(service); ok && service != "openai" && service != "anthropic" {
			info := plug.Info()
			if info.Name == "copilot" && !allowPlaintext {
				fmt.Print("GitHub Copilot stores an OAuth token in plaintext under ~/.nowt/auth.json. Continue? [y/N]: ")
				ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				ans = strings.ToLower(strings.TrimSpace(ans))
				if ans != "y" && ans != "yes" {
					return 1
				}
				allowPlaintext = true
			}
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
			defer cancel()
			var readLineFn func(string) (string, error)
			if noBrowser || term.IsTerminal(int(os.Stdin.Fd())) {
				reader := bufio.NewReader(os.Stdin)
				readLineFn = func(prompt string) (string, error) {
					fmt.Fprint(os.Stderr, prompt)
					line, err := reader.ReadString('\n')
					return strings.TrimSpace(line), err
				}
			}
			cred, _, err := plug.Login(ctx, store, auth.LoginOptions{
				NewAccount:     newAcct,
				Port:           port,
				NoBrowser:      noBrowser,
				AllowPlaintext: allowPlaintext,
				ReadLine:       readLineFn,
				Notify:         func(msg string) { fmt.Println(msg) },
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if info.Name == "chatgpt" {
				if pu, _ := cred.Extra["plan_usage"].(bool); !pu {
					fmt.Fprintln(os.Stderr, "ChatGPT sign-in did not grant plan usage scope.")
					return 1
				}
			}
			if makeDefault && len(info.Providers) > 0 {
				_ = session.SetDefaultProvider(info.Providers[0], map[string]any{"auth": "oauth:" + info.Name})
			}
			fmt.Printf("Signed in with %s.\n", info.Label)
			return 0
		}
	}

	// API-key service login
	envName := keyEnv
	var preset map[string]any
	prov := fhruntime.ProviderResponses
	if envName == "" {
		spec, ok := session.Services[service]
		if !ok {
			fmt.Fprintf(os.Stderr, "Unknown service or OAuth plugin %q.\n", service)
			return 1
		}
		if spec.Auth == "google" {
			p, _ := session.ServiceSettings(service, region, resource, deployment, project)
			if makeDefault {
				_ = session.SetDefaultProvider(spec.Provider, p)
			}
			if prob := auth.GoogleProblem(); prob != "" {
				fmt.Fprintln(os.Stderr, prob)
				return 1
			}
			fmt.Printf("Google Cloud ADC configured for %s.\n", spec.Label)
			return 0
		}
		envName = spec.APIKeyEnv
		prov = spec.Provider
		var err error
		preset, err = session.ServiceSettings(service, region, resource, deployment, project)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	fmt.Fprintf(os.Stderr, "Enter API key for %s (%s): ", service, envName)
	var rawKey string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return 1
		}
		rawKey = string(b)
	} else {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		rawKey = line
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		fmt.Fprintln(os.Stderr, "Empty API key; nothing saved.")
		return 1
	}
	if _, err := store.SetAPIKey(envName, rawKey); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if makeDefault && preset != nil {
		_ = session.SetDefaultProvider(prov, preset)
	}
	fmt.Printf("Saved %s to %s.\n", envName, store.Path)
	return 0
}

func cmdLogout(args []string) int {
	service := "chatgpt"
	var keyEnv string
	for i := 0; i < len(args); i++ {
		if args[i] == "--key-env" && i+1 < len(args) {
			keyEnv = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			service = args[i]
		}
	}
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	if keyEnv != "" {
		_, _ = store.SetAPIKey(keyEnv, "")
		fmt.Printf("Removed %s.\n", keyEnv)
		return 0
	}
	if plug, ok := reg.Get(service); ok && service != "openai" && service != "anthropic" {
		_, err := plug.Logout(context.Background(), store)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("Signed out of %s.\n", plug.Info().Label)
		return 0
	}
	if spec, ok := session.Services[service]; ok && spec.APIKeyEnv != "" {
		_, _ = store.SetAPIKey(spec.APIKeyEnv, "")
		fmt.Printf("Removed saved key for %s (%s).\n", spec.Label, spec.APIKeyEnv)
		return 0
	}
	fmt.Fprintf(os.Stderr, "Unknown service %q.\n", service)
	return 1
}

func cmdStatus() int {
	store := auth.NewStore("")
	reg := auth.DefaultRegistry()
	anyCred := false

	fmt.Println("OAuth plugins:")
	for _, st := range reg.Statuses(store) {
		state := "not signed in"
		if st.SignedIn {
			anyCred = true
			state = "signed in"
			if st.Detail != "" {
				state += " (" + st.Detail + ")"
			}
		}
		fmt.Printf("  %-16s [%-11s %-12s] %s\n", st.Info.Name, st.Info.Source, st.Info.Flow, state)
	}

	saved := store.APIKeys()
	fmt.Println("API keys:")
	for _, spec := range session.Services {
		if spec.APIKeyEnv == "" {
			continue
		}
		if os.Getenv(spec.APIKeyEnv) != "" {
			anyCred = true
			fmt.Printf("  %-16s environment (%s)\n", spec.ID, spec.APIKeyEnv)
		} else if saved[spec.APIKeyEnv] != "" {
			anyCred = true
			fmt.Printf("  %-16s saved (%s)\n", spec.ID, spec.APIKeyEnv)
		}
	}
	if !anyCred {
		return 1
	}
	return 0
}

func cmdAuth(args []string) int {
	if len(args) == 0 || args[0] == "plugins" {
		store := auth.NewStore("")
		reg := auth.DefaultRegistry()
		statuses := reg.Statuses(store)
		for _, st := range statuses {
			statusStr := "signed out"
			if st.SignedIn {
				statusStr = "signed in"
				if st.Detail != "" {
					statusStr += ": " + st.Detail
				}
			}
			provs := strings.Join(st.Info.Providers, ",")
			if provs == "" {
				provs = "any"
			}
			fmt.Printf("%-18s source=%-11s flow=%-18s providers=%-22s [%s]\n",
				st.Info.Name, st.Info.Source, st.Info.Flow, provs, statusStr)
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "Unknown auth subcommand %q\n", args[0])
	return 2
}

func cmdSessions(args []string) int {
	action := "list"
	limit := 30
	all := false
	htmlOut := false
	yes := false
	var targetID, outPath string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "list", "export", "rm":
			action = args[i]
		case "--all":
			all = true
		case "--limit":
			if i+1 < len(args) {
				limit, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "-o", "--output":
			if i+1 < len(args) {
				outPath = args[i+1]
				i++
			}
		case "--html":
			htmlOut = true
		case "-y", "--yes":
			yes = true
		default:
			if !strings.HasPrefix(args[i], "-") && targetID == "" {
				targetID = args[i]
			}
		}
	}

	switch action {
	case "list":
		cwd, _ := os.Getwd()
		key := session.ProjectKey(cwd)
		count := 0
		for _, s := range session.AllSessions() {
			if !all {
				scwd, _ := s["cwd"].(string)
				if session.ProjectKey(scwd) != key && scwd != cwd {
					continue
				}
			}
			title, _ := s["title"].(string)
			fmt.Printf("%-22s  turns=%-3v  %s  %s\n", s["id"], s["turns"], s["cwd"], title)
			count++
			if count >= limit {
				break
			}
		}
		return 0
	case "export":
		dir, err := session.FindByPrefix(targetID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		var content string
		ext := "md"
		if htmlOut || strings.HasSuffix(strings.ToLower(outPath), ".html") {
			content = export.ExportHTML(dir)
			ext = "html"
		} else {
			content = export.ExportMarkdown(dir)
		}
		if outPath == "" {
			outPath = fmt.Sprintf("nowt-%s.%s", filepath.Base(dir), ext)
		}
		if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(outPath)
		return 0
	case "rm":
		dir, err := session.FindByPrefix(targetID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !yes {
			fmt.Printf("Permanently delete session %s? [y/N]: ", filepath.Base(dir))
			ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			ans = strings.ToLower(strings.TrimSpace(ans))
			if ans != "y" && ans != "yes" {
				return 1
			}
		}
		_ = platform.RemoveAll(dir)
		_ = platform.RemoveAll(fhruntime.TraceDir(dir))
		return 0
	}
	return 2
}

func cmdTrace(args []string) int {
	var id, outPath string
	reqN := 0
	verify := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--request":
			if i+1 < len(args) {
				reqN, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "--verify":
			verify = true
		case "-o", "--output":
			if i+1 < len(args) {
				outPath = args[i+1]
				i++
			}
		default:
			if !strings.HasPrefix(args[i], "-") && id == "" {
				id = args[i]
			}
		}
	}
	if id == "" {
		all := session.AllSessions()
		if len(all) == 0 {
			fmt.Fprintln(os.Stderr, "no sessions found")
			return 1
		}
		id, _ = all[0]["id"].(string)
	}
	dir, err := session.FindByPrefix(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	tr, err := fhruntime.OpenTraceReader(fhruntime.TraceDir(dir))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if reqN > 0 {
		body, _, err := tr.ReconstructRequest(reqN)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		b, _ := json.MarshalIndent(body, "", "  ")
		if outPath != "" {
			_ = os.WriteFile(outPath, b, 0o600)
		} else {
			fmt.Println(string(b))
		}
		return 0
	}
	if verify {
		count := 0
		for _, rec := range tr.Requests {
			if rec["kind"] == "request" {
				n := int(rec["n"].(float64))
				if _, _, err := tr.ReconstructRequest(n); err != nil {
					fmt.Fprintf(os.Stderr, "request %d failed verification: %v\n", n, err)
					return 1
				}
				count++
			}
		}
		fmt.Printf("Verified %d traced requests.\n", count)
		return 0
	}
	for _, rec := range tr.Requests {
		b, _ := json.Marshal(rec)
		fmt.Println(string(b))
	}
	return 0
}

func cmdSkills() int {
	cwd, _ := os.Getwd()
	trusted := session.Trust(cwd)
	proj := trusted != nil && *trusted
	skills := session.DiscoverSkills(cwd, proj)
	for _, sk := range skills {
		fmt.Printf("%-20s %s\n", sk.Name, sk.Description)
	}
	return 0
}

func cmdMCP(args []string) int {
	if len(args) == 0 || args[0] == "list" {
		servers := mcp.MergeSessionServers(session.LoadSettings())
		names := make([]string, 0, len(servers))
		for k := range servers {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("%-20s %s\n", n, mcp.Describe(servers[n]))
		}
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "add":
		return cmdMCPAdd(rest)
	case "remove":
		if len(rest) == 0 {
			return 2
		}
		name := rest[0]
		s := session.LoadSettings()
		cur := mcp.Servers(s)
		if _, ok := cur[name]; !ok {
			fmt.Fprintf(os.Stderr, "unknown MCP server %q\n", name)
			return 1
		}
		delete(cur, name)
		_ = session.SaveSetting("mcp_servers", cur)
		return 0
	case "_daemon":
		if len(rest) == 0 {
			return 2
		}
		servers := mcp.Servers(session.LoadSettings())
		spec, ok := servers[rest[0]]
		if !ok {
			return 2
		}
		if err := mcp.ServeDaemon(rest[0], spec); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "tools":
		return cmdMCPTools(rest)
	case "call":
		return cmdMCPCall(rest)
	default:
		return 2
	}
}

func cmdMCPAdd(args []string) int {
	var name, rawURL string
	var persistent bool
	headers := map[string]any{}
	env := map[string]any{}
	var cmdArgv []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			cmdArgv = args[i+1:]
			break
		}
		switch args[i] {
		case "--url":
			if i+1 < len(args) {
				rawURL = args[i+1]
				i++
			}
		case "--persistent":
			persistent = true
		case "--header":
			if i+1 < len(args) {
				if k, v, ok := strings.Cut(args[i+1], "="); ok {
					headers[k] = v
				}
				i++
			}
		case "--env":
			if i+1 < len(args) {
				if k, v, ok := strings.Cut(args[i+1], "="); ok {
					env[k] = v
				}
				i++
			}
		default:
			if !strings.HasPrefix(args[i], "-") && name == "" {
				name = args[i]
			}
		}
	}
	if !mcp.ServerNameRe.MatchString(name) {
		fmt.Fprintln(os.Stderr, "invalid MCP server name")
		return 2
	}
	if (rawURL == "" && len(cmdArgv) == 0) || (rawURL != "" && len(cmdArgv) > 0) {
		fmt.Fprintln(os.Stderr, "specify either --url or -- <command...>")
		return 2
	}
	spec := map[string]any{}
	if rawURL != "" {
		spec["url"] = rawURL
		if len(headers) > 0 {
			spec["headers"] = headers
		}
	} else {
		spec["command"] = cmdArgv[0]
		spec["args"] = cmdArgv[1:]
		if len(env) > 0 {
			spec["env"] = env
		}
		if persistent {
			spec["persistent"] = true
		}
	}
	s := session.LoadSettings()
	cur := mcp.Servers(s)
	cur[name] = spec
	_ = session.SaveSetting("mcp_servers", cur)
	return 0
}

func cmdMCPTools(args []string) int {
	if len(args) == 0 {
		return 2
	}
	var srvName, toolFilter string
	asJSON := false
	timeout := mcp.DefaultTimeout
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--timeout":
			if i+1 < len(args) {
				sec, _ := strconv.Atoi(args[i+1])
				if sec > 0 {
					timeout = time.Duration(sec) * time.Second
				}
				i++
			}
		default:
			if !strings.HasPrefix(args[i], "-") {
				if srvName == "" {
					srvName = args[i]
				} else if toolFilter == "" {
					toolFilter = args[i]
				}
			}
		}
	}
	servers := mcp.MergeSessionServers(session.LoadSettings())
	spec, ok := servers[srvName]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown MCP server %q\n", srvName)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c, err := mcp.OpenClient(ctx, srvName, spec, timeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer c.Close()
	tools, err := c.Tools(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asJSON {
		b, _ := json.MarshalIndent(tools, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	for _, t := range tools {
		tName, _ := t["name"].(string)
		if toolFilter != "" && tName != toolFilter {
			continue
		}
		desc, _ := t["description"].(string)
		if toolFilter != "" {
			b, _ := json.MarshalIndent(t, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		fmt.Printf("%-24s %s\n", tName, strings.SplitN(strings.TrimSpace(desc), "\n", 2)[0])
	}
	if toolFilter != "" {
		return 1
	}
	return 0
}

func cmdMCPCall(args []string) int {
	if len(args) < 2 {
		return 2
	}
	var srvName, toolName string
	rawArgs := "{}"
	timeout := mcp.DefaultTimeout
	pos := 0
	for i := 0; i < len(args); i++ {
		if args[i] == "--timeout" && i+1 < len(args) {
			sec, _ := strconv.Atoi(args[i+1])
			if sec > 0 {
				timeout = time.Duration(sec) * time.Second
			}
			i++
			continue
		}
		switch pos {
		case 0:
			srvName = args[i]
		case 1:
			toolName = args[i]
		case 2:
			rawArgs = args[i]
		}
		pos++
	}
	if rawArgs == "-" {
		b, _ := io.ReadAll(os.Stdin)
		rawArgs = string(b)
	}
	var parsedArgs map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &parsedArgs); err != nil {
		fmt.Fprintln(os.Stderr, "invalid JSON arguments:", err)
		return 2
	}
	servers := mcp.MergeSessionServers(session.LoadSettings())
	spec, ok := servers[srvName]
	if !ok {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c, err := mcp.OpenClient(ctx, srvName, spec, timeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer c.Close()
	res, err := c.Call(ctx, toolName, parsedArgs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(mcp.ResultText(res))
	if isErr, _ := res["isError"].(bool); isErr {
		return 1
	}
	return 0
}

func cmdStats(args []string) int {
	days := 7
	for i := 0; i < len(args); i++ {
		if args[i] == "--days" && i+1 < len(args) {
			days, _ = strconv.Atoi(args[i+1])
			i++
		}
	}
	rows := stats.Collect(days)
	fmt.Printf("%-12s %8s %8s %12s %12s %10s\n", "Harness", "Sessions", "Calls", "Input", "Output", "Cost")
	for _, r := range rows {
		fmt.Printf("%-12s %8d %8d %12d %12d %9.2f$\n",
			r.Harness, r.Sessions, r.Calls, r.InputTokens, r.OutputTokens, r.CostUSD)
	}
	return 0
}

// cmdRebuild rebuilds nowt from the local source tree and installs the result next to
// the running executable (on Windows the running exe is renamed to nowt-<date-time>.exe first).
func cmdRebuild(args []string) int {
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Println("Usage: nowt rebuild")
			fmt.Println("Rebuilds nowt from the current source tree. The running binary is renamed to nowt-<date-time>.exe (Windows) so the new build can take its place; restart nowt to use it.")
			return 0
		}
	}
	res, err := fhruntime.RebuildSelf(context.Background(), fhruntime.SelfUpdateOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "rebuild failed: %v\n", err)
		return 1
	}
	fmt.Printf("Built %s (previous binary kept at %s)\nRestart nowt to use the new build.\n", res.NewPath, res.BackupPath)
	return 0
}

func cmdUpdate(args []string) int {
	var checkOnly, force bool
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Println("Usage: nowt update [--check] [--force]")
			return 0
		case "--check":
			checkOnly = true
		case "--force":
			force = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag for update: %s\n", a)
			return 2
		}
	}

	res, err := fhruntime.SelfUpdate(context.Background(), fhruntime.SelfUpdateOptions{
		Check: checkOnly,
		Force: force,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "update failed: %v\n", err)
		return 1
	}

	if checkOnly {
		if fhruntime.IsNewerVersion(res.Current, res.Latest) {
			fmt.Printf("Update available: v%s -> v%s\nRun `nowt update` to install (%s).\n", res.Current, res.Latest, res.URL)
		} else {
			fmt.Printf("nowt v%s is up to date (latest: v%s).\n", res.Current, res.Latest)
		}
		return 0
	}

	if !res.Updated {
		fmt.Printf("nowt v%s is already up to date (latest: v%s).\n", res.Current, res.Latest)
		return 0
	}

	fmt.Printf("Updated nowt v%s -> v%s (%s)\nRestart nowt to use the new version.\n", res.Current, res.Latest, res.ExecPath)
	return 0
}

func resolveActiveConfigPath() string {
	p := session.SettingsPath()
	if _, err := os.Stat(p); err == nil {
		return p
	}
	lp := session.LegacySettingsPath()
	if _, err := os.Stat(lp); err == nil {
		return lp
	}
	return p
}

func cmdConfig(args []string) int {
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "", "show", "path":
		return writeConfigOutput(os.Stdout, sub)
	case "edit", "open":
		p := resolveActiveConfigPath()
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			b, err := fhruntime.MarshalYAML2(fhruntime.DefaultConfig())
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if err := platform.AtomicWriteFile(p, b, 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		argv := platform.ResolveTerminalEditor(p, false)
		if len(argv) == 0 {
			fmt.Fprintln(os.Stderr, "No terminal editor available. Config path:", p)
			return 1
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "-h", "--help", "help":
		fmt.Println("Usage: nowt config [path|edit]")
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown config subcommand %q\nUsage: nowt config [path|edit]\n", sub)
		return 2
	}
}

func writeConfigOutput(w io.Writer, mode string) int {
	p := resolveActiveConfigPath()
	if mode == "path" {
		_, _ = fmt.Fprintln(w, p)
		return 0
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			_, _ = fmt.Fprintf(w, "# %s (not created yet — using defaults)\n", p)
			b, merr := fhruntime.MarshalYAML2(fhruntime.DefaultConfig())
			if merr != nil {
				fmt.Fprintln(os.Stderr, merr)
				return 1
			}
			_, _ = w.Write(b)
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, _ = fmt.Fprintf(w, "# %s\n", p)
	_, _ = w.Write(raw)
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		_, _ = fmt.Fprintln(w)
	}
	return 0
}
