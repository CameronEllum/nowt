package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"

	"nowt/internal/hooks"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/session"
	"nowt/internal/usercommands"
)

const JSONSchemaVersion = 1

// RunHeadless executes `nowt -p TASK [--json]` and returns exit code 0, 1, 2, or 130.
func RunHeadless(opts RunOptions) int {
	task := opts.PrintTask
	if task == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		task = string(b)
	}
	if strings.TrimSpace(task) == "" {
		fmt.Fprintln(os.Stderr, "error: task cannot be empty")
		return 2
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	var sessDir string
	resumed := false
	if opts.HasResume {
		if opts.Resume != "" {
			sessDir, err = session.FindByPrefix(opts.Resume)
			if err != nil {
				emitJSONError(opts.JSONOutput, "", err.Error())
				return 2
			}
		} else {
			sessDir = session.LatestForCWD(cwd, false)
			if sessDir == "" {
				emitJSONError(opts.JSONOutput, "", "no previous session found in this directory")
				return 2
			}
		}
		resumed = true
	} else if opts.Continue {
		sessDir = session.LatestForCWD(cwd, false)
		if sessDir == "" && opts.ContinueExplicit {
			emitJSONError(opts.JSONOutput, "", "no previous session found in this directory")
			return 2
		}
		resumed = sessDir != ""
	}

	if resumed && (opts.APIBase != "" || opts.APIKeyEnv != "") {
		fmt.Fprintln(os.Stderr, "warning: --api-base and --api-key-env are ignored when resuming a session")
	}

	if !resumed {
		var createErr error
		sessDir, createErr = session.Create(session.CreateOptions{
			CWD:         cwd,
			Interactive: false,
			Project:     false, // headless defaults to untrusted
			Overrides:   opts.Overrides(),
		})
		if createErr != nil {
			emitJSONError(opts.JSONOutput, "", createErr.Error())
			return 2
		}
		if session.HasUntrustedProjectFiles(cwd) {
			fmt.Fprintln(os.Stderr, "note: untrusted directory in headless mode; project AGENTS.md and project skills were not loaded")
		}
	}

	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = !opts.JSONOutput
	hooks.Attach(ag, sessDir, cwd)
	if _, err := ag.Start(); err != nil {
		emitJSONError(opts.JSONOutput, sessDirIfResumed(resumed, sessDir), err.Error())
		return 2
	}

	// Apply per-run overrides on resume
	if resumed {
		if opts.Model != "" {
			ag.Cfg["model"] = opts.Model
		}
		if opts.Effort != "" {
			ag.Cfg["reasoning_effort"] = opts.Effort
		}
		if opts.Shell != "" {
			ag.Cfg["shell"] = opts.Shell
		}
	}

	if prob := session.CredentialsProblem(ag.Cfg); prob != "" {
		emitJSONError(opts.JSONOutput, sessDirIfResumed(resumed, sessDir), prob)
		return 2
	}

	// Expand message-expanding slash commands (/init, /review, skills, custom commands)
	if expanded := usercommands.Expand(cwd, task, false, nil); expanded != "" {
		task = expanded
	}

	var outMu sync.Mutex
	emitJSON := func(ev map[string]any) {
		if !opts.JSONOutput {
			return
		}
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		outMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		outMu.Unlock()
	}

	if opts.JSONOutput {
		emitJSON(map[string]any{
			"type":    "session",
			"schema":  JSONSchemaVersion,
			"id":      filepath.Base(sessDir),
			"path":    sessDir,
			"version": fhruntime.Version,
			"resumed": resumed,
		})
	}

	ag.Observer = func(kind string, data map[string]any) {
		if opts.JSONOutput {
			switch kind {
			case "model_call":
				emitJSON(map[string]any{"type": "model_call", "turn": data["turn"]})
			case "stream":
				ev, _ := data["event"].(string)
				d, _ := data["data"].(map[string]any)
				if ev == "response.output_text.delta" {
					emitJSON(map[string]any{"type": "text", "delta": d["delta"]})
				} else if ev == "response.reasoning_summary_text.delta" {
					emitJSON(map[string]any{"type": "reasoning", "delta": d["delta"]})
				}
			case "tool_start":
				emitJSON(map[string]any{"type": "tool_start", "name": data["name"], "args": data["args"]})
			case "tool_end":
				emitJSON(map[string]any{"type": "tool_end", "name": data["name"], "result": data["result"]})
			case "transcript_edit":
				ev := map[string]any{"type": "context_edit"}
				for k, v := range data {
					ev[k] = v
				}
				emitJSON(ev)
			case "retry", "transport_fallback", "compaction_start", "compaction", "compaction_failed":
				ev := map[string]any{"type": kind}
				for k, v := range data {
					ev[k] = v
				}
				emitJSON(ev)
			}
			return
		}

		// Plain headless activity goes to stderr
		switch kind {
		case "tool_start":
			args, _ := data["args"].(map[string]any)
			cmd, _ := args["command"].(string)
			fmt.Fprintf(os.Stderr, "$ %s\n", strings.SplitN(strings.TrimSpace(cmd), "\n", 2)[0])
		case "retry":
			fmt.Fprintf(os.Stderr, "[retry] %v\n", data["reason"])
		}
	}

	if !resumed {
		task = session.ContextBlock(cwd, false, nil, ag.Shell) + task
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	go func() {
		<-ctx.Done()
		ag.Cancel()
	}()

	status, summary, err := ag.Submit(ctx, task, nil, true, nil)
	hooks.RunEvent("post_turn", map[string]any{
		"session":   filepath.Base(sessDir),
		"cwd":       cwd,
		"status":    status,
		"elapsed_s": 0.0,
	}, cwd, false)
	hooks.RunEvent("on_session_end", map[string]any{"session": filepath.Base(sessDir), "cwd": cwd}, cwd, false)
	if errors.Is(err, fhruntime.ErrCancelled) || status == "interrupted" {
		if opts.JSONOutput {
			emitResultJSON(emitJSON, "interrupted", summary, sessDir, ag)
		} else {
			PrintSession(os.Stderr, sessDir)
		}
		return 130
	}

	rc := 0
	if status == "error" || status == "stopped_usage_limit" {
		rc = 1
	}

	if opts.JSONOutput {
		resStatus := status
		if resStatus == "replied" {
			resStatus = "done"
		}
		emitResultJSON(emitJSON, resStatus, summary, sessDir, ag)
	} else {
		if rc == 0 {
			fmt.Println(summary)
		} else {
			fmt.Fprintln(os.Stderr, summary)
		}
		PrintSession(os.Stderr, sessDir)
	}
	return rc
}

// PrintSession reports the session that was in use so it can be resumed after the process exits.
func PrintSession(w io.Writer, sessDir string) {
	if strings.TrimSpace(sessDir) == "" {
		return
	}
	fmt.Fprintf(w, "Session: %s (%s)\n", filepath.Base(sessDir), sessDir)
}

func emitResultJSON(emit func(map[string]any), status, summary, sessDir string, ag *fhruntime.Agent) {
	emit(map[string]any{
		"type":    "result",
		"status":  status,
		"summary": summary,
		"session": sessDir,
		"model":   fhruntime.CfgString(ag.Cfg, "model", ""),
		"usage": map[string]any{
			"model_calls":        ag.Meta["model_calls"],
			"tool_calls":         ag.Meta["tool_calls"],
			"input_tokens":       ag.Meta["input_tokens"],
			"cached_tokens":      ag.Meta["cached_tokens"],
			"cache_write_tokens": ag.Meta["cache_write_tokens"],
			"output_tokens":      ag.Meta["output_tokens"],
			"cost_usd":           ag.Meta["cost_usd"],
		},
	})
}

func emitJSONError(asJSON bool, sessDir, msg string) {
	if asJSON {
		ev := map[string]any{"type": "result", "status": "error", "summary": msg}
		if sessDir != "" {
			ev["session"] = sessDir
		}
		b, _ := json.Marshal(ev)
		_, _ = os.Stdout.Write(append(b, '\n'))
	} else {
		fmt.Fprintln(os.Stderr, msg)
	}
}

func sessDirIfResumed(resumed bool, sessDir string) string {
	if resumed {
		return sessDir
	}
	return ""
}
