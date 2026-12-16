package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"freehand/internal/connections"
	fhruntime "freehand/internal/runtime"
	"freehand/internal/session"
)

func cmdCheck(args []string) int {
	var service, prov, apiBase, keyEnv, model string
	effort := "low"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--provider":
			if i+1 < len(args) {
				prov = args[i+1]
				i++
			}
		case "--api-base":
			if i+1 < len(args) {
				apiBase = args[i+1]
				i++
			}
		case "--api-key-env":
			if i+1 < len(args) {
				keyEnv = args[i+1]
				i++
			}
		case "--model":
			if i+1 < len(args) {
				model = args[i+1]
				i++
			}
		case "--effort":
			if i+1 < len(args) {
				effort = args[i+1]
				i++
			}
		default:
			if !strings.HasPrefix(args[i], "-") && service == "" {
				service = args[i]
			}
		}
	}

	ov := map[string]any{"reasoning_effort": effort}
	if service != "" {
		preset, err := session.ServiceSettings(service, "", "", "", "")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		for k, v := range preset {
			ov[k] = v
		}
	}
	if prov != "" {
		ov["provider"] = prov
	}
	if apiBase != "" {
		ov["api_base"] = apiBase
	}
	if keyEnv != "" {
		ov["api_key_env"] = keyEnv
	}
	if model != "" {
		ov["model"] = model
	}

	tmpWork, err := os.MkdirTemp("", "fh-check-*")
	if err != nil {
		return 1
	}
	defer os.RemoveAll(tmpWork)

	cfg := session.NewConfig(tmpWork, false, ov)
	if prob := session.CredentialsProblem(cfg); prob != "" {
		fmt.Fprintln(os.Stderr, prob)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. Model list check
	if list, err := connections.DiscoverModels(ctx, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "model list check failed: %v\n", err)
		return 1
	} else {
		fmt.Printf("[ok] model list (%d models)\n", len(list))
	}

	// 2. End-to-end streaming + shell execution check
	sessDir, err := session.Create(session.CreateOptions{
		CWD:         tmpWork,
		Interactive: false,
		Project:     false,
		Overrides:   ov,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(sessDir)

	ag := fhruntime.NewAgent(sessDir)
	ag.LogToStderr = false
	if _, err := ag.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	status, summary, err := ag.Submit(ctx, "Run a quick echo check using your shell tool and reply with 'ok'.", nil, true, nil)
	if err != nil || (status != "replied" && status != "done") {
		fmt.Fprintf(os.Stderr, "live turn check failed: status=%s err=%v %s\n", status, err, summary)
		return 1
	}
	fmt.Printf("[ok] live turn (%s)\n", strings.TrimSpace(summary))
	return 0
}
