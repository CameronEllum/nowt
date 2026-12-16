package cli

import (
	"fmt"
	"os/exec"
	"path/filepath"

	"freehand/internal/platform"
	"freehand/internal/session"
)

func cmdDoctor() int {
	okAll := true
	check := func(name string, ok bool, hard bool, detail string) {
		mark := "ok"
		if !ok {
			if hard {
				mark = "FAIL"
				okAll = false
			} else {
				mark = "!"
			}
		}
		fmt.Printf("[%-4s] %-16s %s\n", mark, name, detail)
	}

	s := session.LoadSettings()
	shellMode := "auto"
	if sm, _ := s["shell"].(string); sm != "" {
		shellMode = sm
	}
	sp, err := platform.ResolveShell(shellMode)
	if err != nil {
		check("shell", false, true, err.Error())
	} else {
		check("shell", true, true, fmt.Sprintf("%s (%s)", sp.Name, sp.Executable))
	}

	cfg := session.NewConfig(".", true, nil)
	if prob := session.CredentialsProblem(cfg); prob != "" {
		check("credentials", false, true, prob)
	} else {
		check("credentials", true, true, "configured")
	}

	authPath := filepath.Join(platform.FreehandHome(), "auth.json")
	okAuth, detailAuth := platform.CheckPrivateFile(authPath)
	check("auth.json", okAuth, true, detailAuth)

	webPath := filepath.Join(platform.FreehandHome(), "web.json")
	okWeb, detailWeb := platform.CheckPrivateFile(webPath)
	check("web.json", okWeb, true, detailWeb)

	if gp, err := exec.LookPath("git"); err != nil {
		check("git", false, false, "not found (undo snapshots disabled)")
	} else {
		check("git", true, false, gp)
	}

	if !okAll {
		return 1
	}
	return 0
}
