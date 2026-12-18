package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"nowt/internal/platform"
)

const DefaultReleaseRepo = "CameronEllum/nowt"

var updateCheckURL = "https://api.github.com/repos/" + DefaultReleaseRepo + "/releases/latest"

const updateCheckTTL = 6 * time.Hour

// UpdateInfo describes whether a newer Nowt release is available.
type UpdateInfo struct {
	Current   string
	Latest    string
	URL       string
	Available bool
}

// UpdateResult reports the outcome of a CLI or TUI self-update check/install.
type UpdateResult struct {
	Current  string
	Latest   string
	Asset    string
	ExecPath string
	Updated  bool
	URL      string
}

// SelfUpdateOptions configures SelfUpdate execution (optional fields are for testing).
type SelfUpdateOptions struct {
	Current  string
	Check    bool
	Force    bool
	ExecPath string
	GOOS     string
	GOARCH   string
}

type updateCache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
	URL       string    `json:"url"`
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type latestRelease struct {
	TagName string         `json:"tag_name"`
	HTMLURL string         `json:"html_url"`
	Assets  []releaseAsset `json:"assets"`
}

// NormalizeVersion strips surrounding whitespace and any leading v/V prefix.
func NormalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	return strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
}

func parseSemver(v string) (major, minor, patch int, ok bool) {
	v = NormalizeVersion(v)
	if v == "" {
		return 0, 0, 0, false
	}
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	var nums [3]int
	for i, part := range parts {
		if part == "" {
			return 0, 0, 0, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

// IsNewerVersion returns true when both versions parse as semver and latest > current.
func IsNewerVersion(current, latest string) bool {
	cMaj, cMin, cPat, okC := parseSemver(current)
	lMaj, lMin, lPat, okL := parseSemver(latest)
	if !okC || !okL {
		return false
	}
	if lMaj != cMaj {
		return lMaj > cMaj
	}
	if lMin != cMin {
		return lMin > cMin
	}
	return lPat > cPat
}

// ReleaseAssetName maps GOOS/GOARCH to the published GitHub release binary asset name.
func ReleaseAssetName(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "nowt-linux-amd64", nil
	case "windows/amd64":
		return "nowt-windows-amd64.exe", nil
	default:
		return "", fmt.Errorf("pre-built self-update binaries are not published for %s/%s (see https://github.com/%s/releases)", goos, goarch, DefaultReleaseRepo)
	}
}

func contextWithBoundedTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func defaultReleaseURL() string {
	return "https://github.com/" + DefaultReleaseRepo + "/releases/latest"
}

func fetchLatestRelease(ctx context.Context, current string) (*latestRelease, error) {
	reqCtx, cancel := contextWithBoundedTimeout(ctx, 10*time.Second)
	defer cancel()

	uaVer := NormalizeVersion(current)
	if uaVer == "" {
		uaVer = "dev"
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, updateCheckURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "nowt/"+uaVer)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update check returned HTTP %d", resp.StatusCode)
	}

	var rel latestRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rel.HTMLURL) == "" {
		rel.HTMLURL = defaultReleaseURL()
	}

	if latest := NormalizeVersion(rel.TagName); latest != "" {
		cachePath := filepath.Join(platform.NowtHome(), "update_check.json")
		if encoded, err := json.Marshal(updateCache{
			CheckedAt: time.Now().UTC(),
			Latest:    latest,
			URL:       rel.HTMLURL,
		}); err == nil {
			_ = os.WriteFile(cachePath, encoded, 0o600)
		}
	}
	return &rel, nil
}

// CheckForUpdate checks GitHub Releases (with a 6h local cache) for a newer Nowt release.
func CheckForUpdate(ctx context.Context, current string) (*UpdateInfo, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("NOWT_NO_UPDATE_CHECK"))) {
	case "1", "true", "yes":
		return nil, nil
	}
	if _, _, _, ok := parseSemver(current); !ok {
		return nil, nil
	}

	curNorm := NormalizeVersion(current)
	cachePath := filepath.Join(platform.NowtHome(), "update_check.json")
	if raw, err := os.ReadFile(cachePath); err == nil {
		var cached updateCache
		if json.Unmarshal(raw, &cached) == nil && cached.Latest != "" && time.Since(cached.CheckedAt) < updateCheckTTL {
			latestNorm := NormalizeVersion(cached.Latest)
			url := cached.URL
			if url == "" {
				url = defaultReleaseURL()
			}
			return &UpdateInfo{
				Current:   curNorm,
				Latest:    latestNorm,
				URL:       url,
				Available: IsNewerVersion(curNorm, latestNorm),
			}, nil
		}
	}

	reqCtx, cancel := contextWithBoundedTimeout(ctx, 3*time.Second)
	defer cancel()

	rel, err := fetchLatestRelease(reqCtx, curNorm)
	if err != nil {
		return nil, err
	}
	latest := NormalizeVersion(rel.TagName)
	if latest == "" {
		return nil, nil
	}
	return &UpdateInfo{
		Current:   curNorm,
		Latest:    latest,
		URL:       rel.HTMLURL,
		Available: IsNewerVersion(curNorm, latest),
	}, nil
}

func parseChecksum(checksumsText, assetName string) (string, bool) {
	for _, line := range strings.Split(checksumsText, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if filepath.Base(name) == assetName || name == assetName {
			return sum, true
		}
	}
	return "", false
}

func downloadBytes(ctx context.Context, url, userAgent string, timeout time.Duration) ([]byte, error) {
	reqCtx, cancel := contextWithBoundedTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s returned HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func resolveExecutablePath(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return override, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

// SelfUpdate checks for the latest GitHub release, verifies checksums.txt, and atomically replaces the binary.
func SelfUpdate(ctx context.Context, opts SelfUpdateOptions) (*UpdateResult, error) {
	current := opts.Current
	if strings.TrimSpace(current) == "" {
		current = Version
	}
	goos := opts.GOOS
	if goos == "" {
		goos = goruntime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = goruntime.GOARCH
	}

	assetName, err := ReleaseAssetName(goos, goarch)
	if err != nil {
		return nil, err
	}

	rel, err := fetchLatestRelease(ctx, current)
	if err != nil {
		return nil, err
	}
	curNorm := NormalizeVersion(current)
	latestNorm := NormalizeVersion(rel.TagName)
	if latestNorm == "" {
		return nil, fmt.Errorf("latest release returned empty tag_name")
	}

	_, _, _, curValid := parseSemver(curNorm)
	newer := IsNewerVersion(curNorm, latestNorm)
	if opts.Check || (!opts.Force && curValid && !newer) {
		return &UpdateResult{
			Current: curNorm,
			Latest:  latestNorm,
			Asset:   assetName,
			Updated: false,
			URL:     rel.HTMLURL,
		}, nil
	}

	var assetURL, checksumURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			assetURL = a.BrowserDownloadURL
		case "checksums.txt":
			checksumURL = a.BrowserDownloadURL
		}
	}
	if assetURL == "" {
		return nil, fmt.Errorf("release v%s is missing asset %s", latestNorm, assetName)
	}
	if checksumURL == "" {
		return nil, fmt.Errorf("release v%s is missing checksums.txt", latestNorm)
	}

	ua := "nowt/" + curNorm
	if curNorm == "" {
		ua = "nowt/dev"
	}
	checksumRaw, err := downloadBytes(ctx, checksumURL, ua, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedSHA, ok := parseChecksum(string(checksumRaw), assetName)
	if !ok {
		return nil, fmt.Errorf("checksums.txt does not list SHA-256 for %s", assetName)
	}

	execPath, err := resolveExecutablePath(opts.ExecPath)
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}

	dir := filepath.Dir(execPath)
	tmpFile, err := os.CreateTemp(dir, ".nowt-update-*")
	if err != nil {
		if os.IsPermission(err) {
			return nil, fmt.Errorf("cannot write to %s (%w); run `sudo nowt update` or install nowt in ~/.local/bin", dir, err)
		}
		return nil, fmt.Errorf("create staging binary in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	reqCtx, cancel := contextWithBoundedTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ua)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", assetName, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s returned HTTP %d", assetName, resp.StatusCode)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body); err != nil {
		return nil, fmt.Errorf("write %s: %w", assetName, err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, fmt.Errorf("close staging binary: %w", err)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if actualSHA != expectedSHA {
		return nil, fmt.Errorf("checksum mismatch for %s: got %s, want %s", assetName, actualSHA, expectedSHA)
	}

	if err := os.Chmod(tmpPath, 0o755); err != nil && goruntime.GOOS != "windows" {
		return nil, fmt.Errorf("chmod staging binary: %w", err)
	}

	if goruntime.GOOS == "windows" {
		oldPath := execPath + ".old"
		_ = os.Remove(oldPath)
		hadOld := false
		if _, statErr := os.Stat(execPath); statErr == nil {
			if err := os.Rename(execPath, oldPath); err != nil {
				return nil, fmt.Errorf("replace %s: %w", execPath, err)
			}
			hadOld = true
		}
		if err := os.Rename(tmpPath, execPath); err != nil {
			if hadOld {
				_ = os.Rename(oldPath, execPath)
			}
			return nil, fmt.Errorf("install new binary to %s: %w", execPath, err)
		}
		renamed = true
		_ = os.Remove(oldPath)
	} else {
		if err := os.Rename(tmpPath, execPath); err != nil {
			if os.IsPermission(err) {
				return nil, fmt.Errorf("cannot replace %s (%w); run `sudo nowt update` or install nowt in ~/.local/bin", execPath, err)
			}
			return nil, fmt.Errorf("install new binary to %s: %w", execPath, err)
		}
		renamed = true
	}

	return &UpdateResult{
		Current:  curNorm,
		Latest:   latestNorm,
		Asset:    assetName,
		ExecPath: execPath,
		Updated:  true,
		URL:      rel.HTMLURL,
	}, nil
}
