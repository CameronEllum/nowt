package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		cur, lat string
		want     bool
	}{
		{"0.2.2", "0.2.3", true},
		{"0.2.3", "0.10.0", true},
		{"v0.2.3", "0.2.3", false},
		{"0.2.4", "0.2.3", false},
		{"dev", "0.2.3", false},
	}
	for _, tc := range cases {
		if got := IsNewerVersion(tc.cur, tc.lat); got != tc.want {
			t.Errorf("IsNewerVersion(%q, %q) = %v, want %v", tc.cur, tc.lat, got, tc.want)
		}
	}
}

func TestCheckForUpdateCachesAndRespectsOptOut(t *testing.T) {
	nowtHome := t.TempDir()
	t.Setenv("NOWT_HOME", nowtHome)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"tag_name": "v0.3.0",
			"html_url": "https://github.com/CameronEllum/nowt/releases/tag/v0.3.0",
		})
	}))
	defer srv.Close()

	origURL := updateCheckURL
	updateCheckURL = srv.URL
	t.Cleanup(func() { updateCheckURL = origURL })

	info, err := CheckForUpdate(context.Background(), "0.2.3")
	if err != nil {
		t.Fatalf("first CheckForUpdate failed: %v", err)
	}
	if info == nil || !info.Available || info.Latest != "0.3.0" || info.Current != "0.2.3" {
		t.Fatalf("unexpected UpdateInfo: %+v", info)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP call, got %d", hits.Load())
	}
	if _, err := os.Stat(filepath.Join(nowtHome, "update_check.json")); err != nil {
		t.Fatalf("expected update_check.json written: %v", err)
	}

	// Second call within TTL hits the local cache instead of the server.
	info2, err := CheckForUpdate(context.Background(), "0.2.3")
	if err != nil {
		t.Fatalf("cached CheckForUpdate failed: %v", err)
	}
	if info2 == nil || !info2.Available || info2.Latest != "0.3.0" {
		t.Fatalf("unexpected cached UpdateInfo: %+v", info2)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cached call not to hit server, got %d hits", hits.Load())
	}

	// Opt-out env var suppresses check even if cache is absent.
	t.Setenv("NOWT_HOME", t.TempDir())
	t.Setenv("NOWT_NO_UPDATE_CHECK", "1")
	info3, err := CheckForUpdate(context.Background(), "0.2.3")
	if err != nil || info3 != nil {
		t.Fatalf("expected nil, nil when NOWT_NO_UPDATE_CHECK=1, got %+v err=%v", info3, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected opt-out not to hit server, got %d hits", hits.Load())
	}
}

func TestSelfUpdateDownloadsVerifiesAndSwaps(t *testing.T) {
	t.Setenv("NOWT_HOME", t.TempDir())

	newBin := []byte("#!/bin/sh\necho nowt-0.3.0\n")
	sum := sha256.Sum256(newBin)
	goodChecksum := hex.EncodeToString(sum[:]) + "  nowt-linux-amd64\n"
	badChecksum := hex.EncodeToString(bytes.Repeat([]byte{0xab}, 32)) + "  nowt-linux-amd64\n"

	var useBadChecksum atomic.Bool
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.3.0",
				"html_url": srvURL + "/release",
				"assets": []map[string]string{
					{"name": "nowt-linux-amd64", "browser_download_url": srvURL + "/nowt-linux-amd64"},
					{"name": "checksums.txt", "browser_download_url": srvURL + "/checksums.txt"},
				},
			})
		case "/checksums.txt":
			if useBadChecksum.Load() {
				_, _ = fmt.Fprint(w, badChecksum)
			} else {
				_, _ = fmt.Fprint(w, goodChecksum)
			}
		case "/nowt-linux-amd64":
			_, _ = w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	origURL := updateCheckURL
	updateCheckURL = srv.URL + "/latest"
	t.Cleanup(func() { updateCheckURL = origURL })

	targetPath := filepath.Join(t.TempDir(), "nowt")
	oldBin := []byte("old-binary-0.2.3")
	if err := os.WriteFile(targetPath, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// Check-only mode reports update without touching target binary.
	resCheck, err := SelfUpdate(context.Background(), SelfUpdateOptions{
		Current:  "0.2.3",
		Check:    true,
		ExecPath: targetPath,
		GOOS:     "linux",
		GOARCH:   "amd64",
	})
	if err != nil {
		t.Fatalf("SelfUpdate Check failed: %v", err)
	}
	if resCheck.Updated || resCheck.Latest != "0.3.0" {
		t.Fatalf("unexpected check result: %+v", resCheck)
	}
	gotBefore, _ := os.ReadFile(targetPath)
	if !bytes.Equal(gotBefore, oldBin) {
		t.Fatalf("check mode modified target binary: %q", gotBefore)
	}

	// Corrupted checksum must abort and preserve original binary.
	useBadChecksum.Store(true)
	if _, err := SelfUpdate(context.Background(), SelfUpdateOptions{
		Current:  "0.2.3",
		ExecPath: targetPath,
		GOOS:     "linux",
		GOARCH:   "amd64",
	}); err == nil {
		t.Fatalf("expected checksum mismatch error")
	}
	gotAfterBad, _ := os.ReadFile(targetPath)
	if !bytes.Equal(gotAfterBad, oldBin) {
		t.Fatalf("checksum mismatch modified target binary: %q", gotAfterBad)
	}

	// Valid checksum verifies and atomically replaces the target binary.
	useBadChecksum.Store(false)
	res, err := SelfUpdate(context.Background(), SelfUpdateOptions{
		Current:  "0.2.3",
		ExecPath: targetPath,
		GOOS:     "linux",
		GOARCH:   "amd64",
	})
	if err != nil {
		t.Fatalf("SelfUpdate install failed: %v", err)
	}
	if !res.Updated || res.Latest != "0.3.0" || res.ExecPath != targetPath {
		t.Fatalf("unexpected update result: %+v", res)
	}
	gotNew, _ := os.ReadFile(targetPath)
	if !bytes.Equal(gotNew, newBin) {
		t.Fatalf("expected swapped binary %q, got %q", newBin, gotNew)
	}
}

func TestRebuildSelfRenamesAndBuilds(t *testing.T) {
	// Fake module root with go.mod; stub the build step so no toolchain is needed.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module nowt\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := runGoBuild
	t.Cleanup(func() { runGoBuild = orig })
	var gotModuleRoot, gotOut string
	var gotEnv []string
	runGoBuild = func(ctx context.Context, moduleRoot, outPath, ldflags string, env []string) ([]byte, error) {
		gotModuleRoot = moduleRoot
		gotOut = outPath
		gotEnv = env
		if err := os.WriteFile(outPath, []byte("NEWBIN"), 0o755); err != nil {
			return nil, err
		}
		return nil, nil
	}

	exeDir := t.TempDir()
	exe := filepath.Join(exeDir, "nowt")
	if goruntime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := RebuildSelf(context.Background(), SelfUpdateOptions{ExecPath: exe})
	if err != nil {
		t.Fatalf("RebuildSelf failed: %v", err)
	}
	_ = gotEnv
	if res.NewPath != exe || gotOut != exe {
		t.Fatalf("expected new binary at %s, got res=%s out=%s", exe, res.NewPath, gotOut)
	}
	if filepath.Dir(res.BackupPath) != exeDir || !strings.HasPrefix(filepath.Base(res.BackupPath), "nowt-") {
		t.Fatalf("expected backup alongside the exe as nowt-<stamp>, got %s", res.BackupPath)
	}
	old, _ := os.ReadFile(res.BackupPath)
	if string(old) != "OLD" {
		t.Fatalf("expected old binary contents in backup, got %q", old)
	}
	built, _ := os.ReadFile(exe)
	if string(built) != "NEWBIN" {
		t.Fatalf("expected freshly built contents at %s, got %q", exe, built)
	}
	if !strings.HasSuffix(gotModuleRoot, "") || gotModuleRoot == "" {
		t.Fatalf("expected module root passed to build, got %q", gotModuleRoot)
	}

	// A failed build must restore the original binary from the backup.
	exe2Dir := t.TempDir()
	exe2 := filepath.Join(exe2Dir, "nowt")
	if goruntime.GOOS == "windows" {
		exe2 += ".exe"
	}
	if err := os.WriteFile(exe2, []byte("OLD2"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGoBuild = func(ctx context.Context, moduleRoot, outPath, ldflags string, env []string) ([]byte, error) {
		return []byte("compile error"), fmt.Errorf("exit status 1")
	}
	if _, err := RebuildSelf(context.Background(), SelfUpdateOptions{ExecPath: exe2}); err == nil {
		t.Fatalf("expected error when build fails")
	}
	restored, _ := os.ReadFile(exe2)
	if string(restored) != "OLD2" {
		t.Fatalf("expected original binary restored after failed build, got %q", restored)
	}
}