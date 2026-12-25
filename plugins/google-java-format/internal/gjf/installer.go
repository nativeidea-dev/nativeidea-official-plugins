package gjf

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultReleasesLatestURL is the official GitHub API endpoint for google-java-format releases.
	DefaultReleasesLatestURL = "https://api.github.com/repos/google/google-java-format/releases/latest"

	// MaxReleaseJSONBytes bounds GitHub release metadata responses (2 MiB).
	MaxReleaseJSONBytes = 2 << 20

	// MaxJARBytes bounds downloaded google-java-format JAR size (64 MiB).
	MaxJARBytes = 64 << 20

	maxHTTPRedirects = 10
	managedSubdir    = "jars"
)

var (
	// ErrInsecureURL is returned when an installer request or redirect targets a non-HTTPS URL.
	ErrInsecureURL = errors.New("installer requires HTTPS URLs only")

	// ErrInvalidJAR is returned when the downloaded artifact fails ZIP/JAR validation.
	ErrInvalidJAR = errors.New("downloaded file is not a valid JAR/ZIP archive")

	// ErrSHA256Mismatch is returned when an expected SHA-256 digest does not match.
	ErrSHA256Mismatch = errors.New("downloaded JAR SHA-256 digest mismatch")

	managedJARNameRe = regexp.MustCompile(`^google-java-format-([0-9]+(?:\.[0-9]+)*)-all-deps\.jar$`)
	zipMagicHeader   = []byte{'P', 'K', 0x03, 0x04}
)

// InstalledJAR describes a managed google-java-format all-deps JAR on disk.
type InstalledJAR struct {
	Version string
	Path    string
	SHA256  string
	Size    int64
}

// InstallOptions configures an InstallLatest operation.
type InstallOptions struct {
	ExpectedSHA256 string
}

// Installer downloads and atomically installs managed google-java-format JARs
// into the plugin's own managed data directory.
type Installer struct {
	ManagedDir string
	ReleaseURL string
	HTTPClient *http.Client
}

// NewInstaller returns an Installer targeting managedDir with strict HTTPS-only HTTP settings.
func NewInstaller(managedDir string) *Installer {
	return &Installer{
		ManagedDir: managedDir,
		ReleaseURL: DefaultReleasesLatestURL,
		HTTPClient: NewSecureHTTPClient(60*time.Second, nil),
	}
}

// NewSecureHTTPClient constructs an *http.Client enforcing HTTPS-only requests
// and HTTPS-only redirects (up to maxHTTPRedirects).
func NewSecureHTTPClient(timeout time.Duration, transport http.RoundTripper) *http.Client {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPRedirects {
				return fmt.Errorf("stopped after %d redirects", maxHTTPRedirects)
			}
			if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("%w: redirect to %q blocked", ErrInsecureURL, req.URL)
			}
			return nil
		},
	}
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// ManagedJARDir returns the directory under managedDir storing downloaded JARs.
func ManagedJARDir(managedDir string) string {
	clean := strings.TrimSpace(managedDir)
	if clean == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(clean), managedSubdir)
}

// FindLatestManagedJAR returns the highest-versioned valid managed JAR in managedDir.
func FindLatestManagedJAR(managedDir string) (InstalledJAR, bool) {
	dir := ManagedJARDir(managedDir)
	if dir == "" {
		return InstalledJAR{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return InstalledJAR{}, false
	}
	var found []InstalledJAR
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := managedJARNameRe.FindStringSubmatch(e.Name())
		if len(m) != 2 {
			continue
		}
		fullPath := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() < 4 {
			continue
		}
		found = append(found, InstalledJAR{
			Version: m[1],
			Path:    fullPath,
			Size:    info.Size(),
		})
	}
	if len(found) == 0 {
		return InstalledJAR{}, false
	}
	sort.Slice(found, func(i, j int) bool {
		return compareDottedVersions(found[i].Version, found[j].Version) > 0
	})
	return found[0], true
}

// InstallLatest fetches the latest google-java-format release metadata over HTTPS,
// downloads google-java-format-<ver>-all-deps.jar into a temporary file, validates
// its size, optional SHA-256 digest, ZIP/JAR header and archive structure, and
// atomically renames it into ManagedJARDir(ManagedDir).
func (inst *Installer) InstallLatest(ctx context.Context, opts InstallOptions) (InstalledJAR, error) {
	if inst == nil || strings.TrimSpace(inst.ManagedDir) == "" {
		return InstalledJAR{}, errors.New("managed plugin data directory is not configured")
	}
	releaseURL := strings.TrimSpace(inst.ReleaseURL)
	if releaseURL == "" {
		releaseURL = DefaultReleasesLatestURL
	}
	if err := requireHTTPS(releaseURL); err != nil {
		return InstalledJAR{}, err
	}

	client := inst.HTTPClient
	if client == nil {
		client = NewSecureHTTPClient(60*time.Second, nil)
	}

	rel, err := inst.fetchRelease(ctx, client, releaseURL)
	if err != nil {
		return InstalledJAR{}, err
	}

	asset, version, err := selectAllDepsAsset(rel)
	if err != nil {
		return InstalledJAR{}, err
	}
	if err := requireHTTPS(asset.BrowserDownloadURL); err != nil {
		return InstalledJAR{}, err
	}
	if asset.Size > MaxJARBytes {
		return InstalledJAR{}, fmt.Errorf("release asset %s (%d bytes) exceeds %d byte limit", asset.Name, asset.Size, MaxJARBytes)
	}

	jarDir := ManagedJARDir(inst.ManagedDir)
	if err := os.MkdirAll(jarDir, 0o700); err != nil {
		return InstalledJAR{}, fmt.Errorf("create managed JAR directory: %w", err)
	}

	return inst.downloadAndInstall(ctx, client, jarDir, asset.Name, version, asset.BrowserDownloadURL, opts.ExpectedSHA256)
}

func (inst *Installer) fetchRelease(ctx context.Context, client *http.Client, releaseURL string) (githubRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseURL, nil)
	if err != nil {
		return githubRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "nativeidea-google-java-format")

	resp, err := client.Do(req)
	if err != nil {
		return githubRelease{}, fmt.Errorf("fetch google-java-format release metadata: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return githubRelease{}, fmt.Errorf("release metadata request returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxReleaseJSONBytes+1))
	if err != nil {
		return githubRelease{}, fmt.Errorf("read release metadata: %w", err)
	}
	if len(raw) > MaxReleaseJSONBytes {
		return githubRelease{}, fmt.Errorf("release metadata exceeded %d byte limit", MaxReleaseJSONBytes)
	}

	var rel githubRelease
	if err := json.Unmarshal(raw, &rel); err != nil {
		return githubRelease{}, fmt.Errorf("parse release metadata: %w", err)
	}
	return rel, nil
}

func selectAllDepsAsset(rel githubRelease) (githubAsset, string, error) {
	for _, a := range rel.Assets {
		name := strings.TrimSpace(a.Name)
		if filepath.Base(name) != name {
			continue
		}
		m := managedJARNameRe.FindStringSubmatch(name)
		if len(m) == 2 && strings.TrimSpace(a.BrowserDownloadURL) != "" {
			return a, m[1], nil
		}
	}
	return githubAsset{}, "", fmt.Errorf("release %q does not contain a google-java-format-<version>-all-deps.jar asset", rel.TagName)
}

func (inst *Installer) downloadAndInstall(
	ctx context.Context,
	client *http.Client,
	jarDir, assetName, version, downloadURL, expectedSHA256 string,
) (InstalledJAR, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return InstalledJAR{}, err
	}
	req.Header.Set("User-Agent", "nativeidea-google-java-format")

	resp, err := client.Do(req)
	if err != nil {
		return InstalledJAR{}, fmt.Errorf("download %s: %w", assetName, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return InstalledJAR{}, fmt.Errorf("download %s returned HTTP %d", assetName, resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(jarDir, ".tmp-gjf-*.jar")
	if err != nil {
		return InstalledJAR{}, fmt.Errorf("create temp JAR file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, MaxJARBytes+1)
	written, err := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	if err != nil {
		return InstalledJAR{}, fmt.Errorf("write %s: %w", assetName, err)
	}
	if written == 0 {
		return InstalledJAR{}, fmt.Errorf("%w: empty download", ErrInvalidJAR)
	}
	if written > MaxJARBytes {
		return InstalledJAR{}, fmt.Errorf("downloaded JAR exceeded %d byte limit", MaxJARBytes)
	}

	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	if want := strings.ToLower(strings.TrimSpace(expectedSHA256)); want != "" && gotSHA != want {
		return InstalledJAR{}, fmt.Errorf("%w: got %s, want %s", ErrSHA256Mismatch, gotSHA, want)
	}

	// Verify ZIP/JAR magic bytes and central directory integrity before replacing target.
	if err := validateJARFile(tmpFile, written); err != nil {
		return InstalledJAR{}, err
	}

	if err := tmpFile.Sync(); err != nil {
		return InstalledJAR{}, fmt.Errorf("sync temp JAR: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return InstalledJAR{}, fmt.Errorf("close temp JAR: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return InstalledJAR{}, fmt.Errorf("chmod temp JAR: %w", err)
	}

	finalPath := filepath.Join(jarDir, assetName)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return InstalledJAR{}, fmt.Errorf("install managed JAR %s: %w", assetName, err)
	}
	cleanupTmp = false

	return InstalledJAR{
		Version: version,
		Path:    finalPath,
		SHA256:  gotSHA,
		Size:    written,
	}, nil
}

func validateJARFile(f *os.File, size int64) error {
	if size < int64(len(zipMagicHeader)) {
		return fmt.Errorf("%w: file too small (%d bytes)", ErrInvalidJAR, size)
	}
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		return fmt.Errorf("%w: read header: %v", ErrInvalidJAR, err)
	}
	if string(magic[:]) != string(zipMagicHeader) {
		return fmt.Errorf("%w: missing ZIP/JAR magic header", ErrInvalidJAR)
	}
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJAR, err)
	}
	if len(zr.File) == 0 {
		return fmt.Errorf("%w: archive contains no entries", ErrInvalidJAR)
	}
	return nil
}

func requireHTTPS(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%w: invalid URL %q", ErrInsecureURL, rawURL)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: scheme %q is not allowed", ErrInsecureURL, u.Scheme)
	}
	return nil
}

func compareDottedVersions(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}
