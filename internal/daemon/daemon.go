package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nowt/internal/platform"
	fhruntime "nowt/internal/runtime"
	"nowt/internal/server"
)

const StartTimeout = 45 * time.Second

func IdleDuration() time.Duration {
	if raw := os.Getenv("NOWT_WEB_IDLE_S"); raw != "" {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 0 {
			return time.Duration(f * float64(time.Second))
		}
	}
	return 600 * time.Second
}

func StatePath() string {
	return filepath.Join(platform.NowtHome(), "web.json")
}

func BuildID() string {
	if b := os.Getenv("NOWT_WEB_BUILD"); b != "" {
		return b
	}
	exe, err := os.Executable()
	if err != nil {
		return fhruntime.Version
	}
	f, err := os.Open(exe)
	if err != nil {
		return fhruntime.Version
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type State struct {
	URL     string  `json:"url"`
	Token   string  `json:"token"`
	PID     int     `json:"pid"`
	Build   string  `json:"build"`
	Version string  `json:"version"`
	Started float64 `json:"started"`
}

func ReadState() *State {
	raw, err := os.ReadFile(StatePath())
	if err != nil {
		return nil
	}
	var st State
	if json.Unmarshal(raw, &st) != nil || st.URL == "" || st.Token == "" {
		return nil
	}
	return &st
}

func Ping(st *State) map[string]any {
	if st == nil {
		return nil
	}
	base, _, _ := strings.Cut(st.URL, "/?")
	req, err := http.NewRequest(http.MethodGet, base+"/api/ping", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+st.Token)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var m map[string]any
	if json.NewDecoder(resp.Body).Decode(&m) != nil {
		return nil
	}
	return m
}

func Ensure(cwd string) (map[string]any, error) {
	build := BuildID()
	st := ReadState()
	if ans := Ping(st); ans != nil {
		base, _, _ := strings.Cut(st.URL, "/?")
		if ans["build"] == build {
			return map[string]any{"url": base, "token": st.Token, "version": fhruntime.Version, "reused": true, "stale": false}, nil
		}
		if ans["busy"] == true {
			return map[string]any{"url": base, "token": st.Token, "version": ans["version"], "reused": true, "stale": true}, nil
		}
		req, _ := http.NewRequest(http.MethodPost, base+"/api/shutdown", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+st.Token)
		req.Header.Set("Content-Type", "application/json")
		_, _ = (&http.Client{Timeout: 3 * time.Second}).Do(req)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && Ping(st) != nil {
			time.Sleep(100 * time.Millisecond)
		}
	}

	home := platform.NowtHome()
	logPath := filepath.Join(home, "web.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 5_000_000 {
		_ = os.Rename(logPath, filepath.Join(home, "web.log.1"))
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "web", "--daemon")
	cmd.Dir = cwd
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	platform.PrepareDetached(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(StartTimeout)
	for time.Now().Before(deadline) {
		st2 := ReadState()
		if st2 != nil && st2.Build == build && Ping(st2) != nil {
			return map[string]any{"url": st2.URL, "token": st2.Token, "version": fhruntime.Version, "reused": false, "stale": false}, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, fmt.Errorf("background server did not start; see %s", logPath)
}

func ServeBackground(cwd string) int {
	srv, err := server.NewServer(cwd, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	build := BuildID()
	srv.Hub.SetBuild(build)
	st := State{
		URL:     srv.URL,
		Token:   srv.Hub.Token,
		PID:     os.Getpid(),
		Build:   build,
		Version: fhruntime.Version,
		Started: float64(time.Now().UnixMilli()) / 1000.0,
	}
	raw, _ := json.Marshal(st)
	_ = platform.AtomicWriteFile(StatePath(), raw, 0o600)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	srv.Hub.OnShutdown = cancel
	go func() {
		idle := IdleDuration()
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if srv.Hub.IdleFor() >= idle {
					cancel()
					return
				}
			}
		}
	}()

	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()

	_ = srv.Serve()
	if cur := ReadState(); cur != nil && cur.PID == os.Getpid() {
		_ = os.Remove(StatePath())
	}
	return 0
}

// RunWebCLI implements `nowt web`.
func RunWebCLI(args []string) int {
	port := 0
	background := false
	isDaemon := false
	asJSON := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port":
			if i+1 < len(args) {
				port, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "--no-open":
			// Accepted for compatibility; no browser UI is served.
		case "--background":
			background = true
		case "--daemon":
			isDaemon = true
		case "--json":
			asJSON = true
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	if isDaemon {
		return ServeBackground(cwd)
	}
	if background {
		res, err := Ensure(cwd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if asJSON {
			b, _ := json.Marshal(res)
			fmt.Println(string(b))
		} else {
			fmt.Printf("%s (token: %s)\n", res["url"], res["token"])
		}
		return 0
	}

	srv, err := server.NewServer(cwd, port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"url": srv.URL, "token": srv.Hub.Token})
		fmt.Println(string(b))
	} else {
		fmt.Printf("Nowt Web API: %s (token: %s)\n", srv.URL, srv.Hub.Token)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	_ = srv.Serve()
	return 0
}
