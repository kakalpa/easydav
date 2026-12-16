package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultRepo       = "kakalpa/easydav"
	DefaultAPIBaseURL = "https://api.github.com"
)

// Status describes the latest update check result.
type Status struct {
	CurrentVersion  string     `json:"current_version"`
	LatestVersion   string     `json:"latest_version,omitempty"`
	UpdateAvailable bool       `json:"update_available"`
	ReleaseURL      string     `json:"release_url,omitempty"`
	ReleaseNotes    string     `json:"release_notes,omitempty"`
	PublishedAt     string     `json:"published_at,omitempty"`
	AssetName       string     `json:"asset_name,omitempty"`
	AssetSize       int64      `json:"asset_size,omitempty"`
	DownloadURL     string     `json:"-"`
	ChecksumURL     string     `json:"-"`
	CheckedAt       *time.Time `json:"checked_at,omitempty"`
	Updating        bool       `json:"updating"`
	LastError       string     `json:"last_error,omitempty"`
}

// ApplyResult describes the outcome of applying an update.
type ApplyResult struct {
	Updated     bool   `json:"updated"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	ExecPath    string `json:"exec_path"`
	NeedsReload bool   `json:"needs_reload"`
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	PublishedAt string    `json:"published_at"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Manager handles checking GitHub Releases and securely replacing the current binary.
type Manager struct {
	mu             sync.RWMutex
	currentVersion string
	repo           string
	apiBaseURL     string
	goos           string
	goarch         string
	execPath       string
	httpClient     *http.Client
	status         Status
}

// NewManager creates an updater configured for the host platform and default GitHub repo.
func NewManager(currentVersion string) *Manager {
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	return &Manager{
		currentVersion: currentVersion,
		repo:           DefaultRepo,
		apiBaseURL:     DefaultAPIBaseURL,
		goos:           runtime.GOOS,
		goarch:         runtime.GOARCH,
		execPath:       exe,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		status: Status{
			CurrentVersion: currentVersion,
		},
	}
}

// NewManagerForTest creates a customized updater for offline unit testing.
func NewManagerForTest(currentVersion, repo, apiBaseURL, goos, goarch, execPath string, client *http.Client) *Manager {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &Manager{
		currentVersion: currentVersion,
		repo:           repo,
		apiBaseURL:     strings.TrimRight(apiBaseURL, "/"),
		goos:           goos,
		goarch:         goarch,
		execPath:       execPath,
		httpClient:     client,
		status: Status{
			CurrentVersion: currentVersion,
		},
	}
}

// CleanupOldBinary removes any leftover .old binary created during a Windows self-update.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	_ = os.Remove(exe + ".old")
}

// ExpectedAssetName returns the GitHub Release filename for the target OS and arch.
func ExpectedAssetName(goos, goarch string) string {
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	return fmt.Sprintf("easydav-%s-%s%s", goos, goarch, ext)
}

// Status returns the last cached update status.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// Check queries GitHub Releases for the latest version and updates the cached status.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	url := fmt.Sprintf("%s/repos/%s/releases/latest", m.apiBaseURL, m.repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return m.recordError(err), err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "EasyDAV/"+m.currentVersion)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return m.recordError(fmt.Errorf("could not reach GitHub: %w", err)), err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		err = errors.New("no published releases found yet")
		return m.recordError(err), err
	}
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
		return m.recordError(err), err
	}

	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return m.recordError(fmt.Errorf("parse release info: %w", err)), err
	}

	expected := ExpectedAssetName(m.goos, m.goarch)
	var downloadURL, checksumURL string
	var assetSize int64
	for _, a := range rel.Assets {
		switch a.Name {
		case expected:
			downloadURL = a.BrowserDownloadURL
			assetSize = a.Size
		case "checksums.txt":
			checksumURL = a.BrowserDownloadURL
		}
	}

	now := time.Now().UTC()
	latestClean := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	avail := IsNewerVersion(m.currentVersion, latestClean) && downloadURL != ""

	st := Status{
		CurrentVersion:  m.currentVersion,
		LatestVersion:   latestClean,
		UpdateAvailable: avail,
		ReleaseURL:      rel.HTMLURL,
		ReleaseNotes:    strings.TrimSpace(rel.Body),
		PublishedAt:     rel.PublishedAt,
		AssetName:       expected,
		AssetSize:       assetSize,
		DownloadURL:     downloadURL,
		ChecksumURL:     checksumURL,
		CheckedAt:       &now,
		Updating:        false,
	}
	if IsNewerVersion(m.currentVersion, latestClean) && downloadURL == "" {
		st.LastError = fmt.Sprintf("Release %s does not include a binary for %s/%s (%s)", rel.TagName, m.goos, m.goarch, expected)
	}

	m.mu.Lock()
	m.status = st
	m.mu.Unlock()
	return st, nil
}

func (m *Manager) recordError(err error) Status {
	now := time.Now().UTC()
	m.mu.Lock()
	m.status.CurrentVersion = m.currentVersion
	m.status.CheckedAt = &now
	m.status.LastError = err.Error()
	m.status.Updating = false
	st := m.status
	m.mu.Unlock()
	return st
}

// Apply downloads the latest release binary, verifies its SHA-256 checksum, and replaces the current executable.
func (m *Manager) Apply(ctx context.Context) (ApplyResult, error) {
	m.mu.Lock()
	if m.status.Updating {
		m.mu.Unlock()
		return ApplyResult{}, errors.New("an update is already in progress")
	}
	m.status.Updating = true
	m.status.LastError = ""
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.status.Updating = false
		m.mu.Unlock()
	}()

	st, err := m.Check(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	if !st.UpdateAvailable {
		return ApplyResult{
			Updated:     false,
			FromVersion: m.currentVersion,
			ToVersion:   st.LatestVersion,
			ExecPath:    m.execPath,
		}, nil
	}
	if st.DownloadURL == "" {
		return ApplyResult{}, fmt.Errorf("no downloadable binary found for %s/%s", m.goos, m.goarch)
	}
	if m.execPath == "" {
		return ApplyResult{}, errors.New("could not determine current executable path")
	}

	// Download checksums.txt first if available (mandatory when present in release).
	var expectedHash string
	if st.ChecksumURL != "" {
		checksums, err := m.downloadText(ctx, st.ChecksumURL)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("download checksums.txt: %w", err)
		}
		expectedHash, err = ParseChecksum(checksums, st.AssetName)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("verify checksum entry: %w", err)
		}
	}

	// Download new binary to a temp file in the same directory for atomic rename.
	dir := filepath.Dir(m.execPath)
	tmpFile, err := os.CreateTemp(dir, ".easydav-update-*")
	if err != nil {
		return ApplyResult{}, fmt.Errorf("create temp file in %s (check folder write permissions): %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	actualHash, err := m.downloadBinary(ctx, st.DownloadURL, tmpFile)
	closeErr := tmpFile.Close()
	if err != nil {
		return ApplyResult{}, fmt.Errorf("download update: %w", err)
	}
	if closeErr != nil {
		return ApplyResult{}, fmt.Errorf("close downloaded binary: %w", closeErr)
	}

	if expectedHash != "" && !strings.EqualFold(actualHash, expectedHash) {
		return ApplyResult{}, fmt.Errorf("SHA-256 checksum mismatch for %s (expected %s, got %s)", st.AssetName, expectedHash, actualHash)
	}

	if err := os.Chmod(tmpPath, 0o755); err != nil && m.goos != "windows" {
		return ApplyResult{}, fmt.Errorf("mark binary executable: %w", err)
	}

	if err := replaceBinary(m.goos, m.execPath, tmpPath); err != nil {
		return ApplyResult{}, err
	}
	cleanupTmp = false

	m.mu.Lock()
	m.status.UpdateAvailable = false
	m.status.LastError = ""
	m.mu.Unlock()

	return ApplyResult{
		Updated:     true,
		FromVersion: m.currentVersion,
		ToVersion:   st.LatestVersion,
		ExecPath:    m.execPath,
		NeedsReload: true,
	}, nil
}

func replaceBinary(goos, targetPath, newPath string) error {
	if goos == "windows" {
		backupPath := targetPath + ".old"
		_ = os.Remove(backupPath)
		if _, err := os.Stat(targetPath); err == nil {
			if err := os.Rename(targetPath, backupPath); err != nil {
				return fmt.Errorf("move current Windows executable aside: %w", err)
			}
		}
		if err := os.Rename(newPath, targetPath); err != nil {
			// Roll back if moving the new binary fails.
			_ = os.Rename(backupPath, targetPath)
			return fmt.Errorf("install updated executable: %w", err)
		}
		return nil
	}

	if err := os.Rename(newPath, targetPath); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	return nil
}

func (m *Manager) downloadText(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "EasyDAV/"+m.currentVersion)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (m *Manager) downloadBinary(ctx context.Context, url string, dst io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "EasyDAV/"+m.currentVersion)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, hasher), resp.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// ParseChecksum extracts the expected SHA-256 hex digest for filename from a sha256sum-formatted file.
func ParseChecksum(content, filename string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := fields[0]
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(name)
		if name == filename {
			if len(hash) != 64 {
				return "", fmt.Errorf("invalid SHA-256 length for %s", filename)
			}
			return strings.ToLower(hash), nil
		}
	}
	return "", fmt.Errorf("checksum for %s not found in checksums.txt", filename)
}

// IsNewerVersion returns true when candidate represents a strictly newer semver than current.
func IsNewerVersion(current, candidate string) bool {
	cNums, cPre, cOK := parseSemver(current)
	lNums, lPre, lOK := parseSemver(candidate)
	if !lOK {
		return false
	}
	if !cOK {
		// Non-semver dev/ci builds do not auto-trigger false updates unless versions are valid semver.
		return false
	}
	for i := 0; i < 3; i++ {
		if lNums[i] != cNums[i] {
			return lNums[i] > cNums[i]
		}
	}
	// Same major.minor.patch: stable release (empty prerelease) > prerelease.
	if cPre != "" && lPre == "" {
		return true
	}
	if cPre == "" && lPre != "" {
		return false
	}
	return lPre > cPre
}

func parseSemver(v string) ([3]int, string, bool) {
	var nums [3]int
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	if v == "" {
		return nums, "", false
	}
	// Strip build metadata (+...)
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	var pre string
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return nums, "", false
	}
	for i := 0; i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, pre, true
}
