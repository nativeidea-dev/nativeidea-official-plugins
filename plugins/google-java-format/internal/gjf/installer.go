package gjf

import (
	"archive/zip"
	"bufio"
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
	// PinnedDefaultVersion is the latest verified official google-java-format release
	// targeted by the managed JAR installer.
	PinnedDefaultVersion = "2.0.0"

	// DefaultReleasesURL is the official GitHub API endpoint for the pinned release.
	DefaultReleasesURL = "https://api.github.com/repos/google/google-java-format/releases/tags/v" + PinnedDefaultVersion

	// ExpectedJARMainClass is the Main-Class required in META-INF/MANIFEST.MF of a valid
	// google-java-format all-deps JAR.
	ExpectedJARMainClass = "com.google.googlejavaformat.java.Main"

	// MaxReleaseJSONBytes bounds GitHub release metadata responses (2 MiB).
	MaxReleaseJSONBytes = 2 << 20

	// MaxJARBytes bounds downloaded google-java-format JAR size (64 MiB).
	MaxJARBytes = 64 << 20

	// MaxManifestBytes bounds META-INF/MANIFEST.MF reads inside downloaded JARs (256 KiB).
	MaxManifestBytes = 256 << 10

	maxHTTPRedirects = 10
	managedSubdir    = "jars"
)

// DefaultAllowedHosts restricts managed installer requests and redirects to official
// GitHub release hosts only.
var DefaultAllowedHosts = []string{
	"api.github.com",
	"github.com",
	"objects.githubusercontent.com",
	"release-assets.githubusercontent.com",
}

// PinnedReleaseSHA256 maps official google-java-format versions to the exact SHA-256
// hex digests of their google-java-format-<version>-all-deps.jar GitHub release assets.
var PinnedReleaseSHA256 = map[string]string{
	"2.0.0":  "c78feb48c549fa7114b7ea11db3b456808f7b371ffe84e6643a44dd2f9588639",
	"1.37.0": "834b2a0c38cb774953322a84b5ca3f2f40dd3156650b3cd44d3b744345962f7a",
	"1.36.1": "25b400f003089d23cc5320cdaf1a16cabee19b8aa3434d0ff021b3d9f42154b4",
	"1.36.0": "23696de05dd20d85c1449c8de9f2419030799508f5356570e979f7f96e59d8d6",
	"1.35.0": "bfb7f9ead6cd328389bc2da53860443bc0e805dfd08cc889bfdf43b26cb2a6e8",
	"1.34.1": "79e1cb5c8bd698c572c0ae504d07816129b8fc06204fb49550bec83bd5ea0aa8",
	"1.34.0": "4bbfc8c0c27a12ec78db4a572504cf78369bddaced50e199c4f99f056fc32d41",
	"1.33.0": "697707af07c7753f29cba415c6a76b7882702ff464f807da98b28069b8751910",
}

var (
	// ErrInsecureURL is returned when an installer request or redirect targets a non-HTTPS
	// URL or a host outside the strict domain allowlist.
	ErrInsecureURL = errors.New("installer requires HTTPS URLs on allowlisted GitHub domains only")

	// ErrInvalidJAR is returned when the downloaded artifact fails ZIP/JAR or Main-Class validation.
	ErrInvalidJAR = errors.New("downloaded file is not a valid google-java-format JAR archive")

	// ErrSHA256Mismatch is returned when the downloaded JAR digest does not match the expected SHA-256.
	ErrSHA256Mismatch = errors.New("downloaded JAR SHA-256 digest mismatch")

	// ErrUnverifiedRelease is returned when a release version has no pinned SHA-256 digest.
	ErrUnverifiedRelease = errors.New("refusing to install unverified google-java-format release without a pinned SHA-256")

	// ErrUnsafeManagedDir is returned when the managed data directory is missing, relative, or escapes via symlink.
	ErrUnsafeManagedDir = errors.New("unsafe or unconfigured managed plugin data directory")

	managedJARNameRe = regexp.MustCompile(`^google-java-format-([0-9]+(?:\.[0-9]+)*)-all-deps\.jar$`)
	zipMagicHeader   = []byte{'P', 'K', 0x03, 0x04}
)

// LookupPinnedSHA256 returns the pinned official SHA-256 hex digest for version.
func LookupPinnedSHA256(version string) (string, bool) {
	v, ok := PinnedReleaseSHA256[strings.TrimSpace(version)]
	return v, ok
}

// InstalledJAR describes a managed google-java-format all-deps JAR on disk.
type InstalledJAR struct {
	Version string
	Path    string
	SHA256  string
	Size    int64
}

// InstallOptions configures an InstallLatest operation.
type InstallOptions struct {
	// ExpectedSHA256 optionally overrides the pinned SHA-256 table for an exact version.
	// When empty, InstallLatest strictly requires the release version to exist in
	// Installer.TrustedSHA256 (or PinnedReleaseSHA256).
	ExpectedSHA256 string
}

// Installer downloads and atomically installs managed google-java-format JARs
// into the plugin's own managed data directory.
type Installer struct {
	ManagedDir    string
	ReleaseURL    string
	HTTPClient    *http.Client
	AllowedHosts  []string          // defaults to DefaultAllowedHosts when empty
	TrustedSHA256 map[string]string // defaults to PinnedReleaseSHA256 when nil
}

// NewInstaller returns an Installer targeting managedDir with strict HTTPS-only,
// domain-allowlisted HTTP settings and pinned official SHA-256 verification.
func NewInstaller(managedDir string) *Installer {
	return &Installer{
		ManagedDir:   managedDir,
		ReleaseURL:   DefaultReleasesURL,
		HTTPClient:   NewSecureHTTPClient(60*time.Second, nil),
		AllowedHosts: append([]string(nil), DefaultAllowedHosts...),
	}
}

// NewSecureHTTPClient constructs an *http.Client enforcing HTTPS-only requests,
// domain allowlist validation on redirects, redirect depth limits, and stripping
// sensitive headers (Authorization, Cookie, Proxy-Authorization) on cross-host redirects.
func NewSecureHTTPClient(timeout time.Duration, transport http.RoundTripper, allowedHosts ...string) *http.Client {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	hosts := allowedHosts
	if len(hosts) == 0 {
		hosts = DefaultAllowedHosts
	}
	hostsCopy := append([]string(nil), hosts...)
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPRedirects {
				return fmt.Errorf("stopped after %d redirects", maxHTTPRedirects)
			}
			if req.URL == nil {
				return fmt.Errorf("%w: empty redirect URL", ErrInsecureURL)
			}
			if err := CheckAllowedHTTPSURL(req.URL.String(), hostsCopy); err != nil {
				return fmt.Errorf("%w: redirect to %q blocked", err, req.URL)
			}
			if len(via) > 0 && via[len(via)-1] != nil && via[len(via)-1].URL != nil {
				prevHost := via[len(via)-1].URL.Host
				if !strings.EqualFold(prevHost, req.URL.Host) {
					req.Header.Del("Authorization")
					req.Header.Del("Cookie")
					req.Header.Del("Proxy-Authorization")
				}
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

// ValidateManagedDir ensures managedDir is a non-empty, absolute, non-symlink
// directory and validates that its jars/ subdirectory does not escape via symlinks.
func ValidateManagedDir(managedDir string) (string, error) {
	trimmed := strings.TrimSpace(managedDir)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty path", ErrUnsafeManagedDir)
	}
	cleanBase := filepath.Clean(trimmed)
	if !filepath.IsAbs(cleanBase) {
		return "", fmt.Errorf("%w: path %q must be absolute", ErrUnsafeManagedDir, managedDir)
	}

	// Reject direct symlink on managedDir itself if it already exists.
	if st, err := os.Lstat(cleanBase); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %q is a symlink", ErrUnsafeManagedDir, cleanBase)
		}
		if !st.IsDir() {
			return "", fmt.Errorf("%w: %q is not a directory", ErrUnsafeManagedDir, cleanBase)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: stat %q: %v", ErrUnsafeManagedDir, cleanBase, err)
	}

	if err := os.MkdirAll(cleanBase, 0o700); err != nil {
		return "", fmt.Errorf("%w: create %q: %v", ErrUnsafeManagedDir, cleanBase, err)
	}
	realBase, err := filepath.EvalSymlinks(cleanBase)
	if err != nil {
		return "", fmt.Errorf("%w: resolve %q: %v", ErrUnsafeManagedDir, cleanBase, err)
	}

	jarDir := filepath.Join(cleanBase, managedSubdir)
	if st, err := os.Lstat(jarDir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %q is a symlink", ErrUnsafeManagedDir, jarDir)
		}
		if !st.IsDir() {
			return "", fmt.Errorf("%w: %q is not a directory", ErrUnsafeManagedDir, jarDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: stat %q: %v", ErrUnsafeManagedDir, jarDir, err)
	}

	if err := os.MkdirAll(jarDir, 0o700); err != nil {
		return "", fmt.Errorf("%w: create %q: %v", ErrUnsafeManagedDir, jarDir, err)
	}
	realJarDir, err := filepath.EvalSymlinks(jarDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve %q: %v", ErrUnsafeManagedDir, jarDir, err)
	}

	rel, err := filepath.Rel(realBase, realJarDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q escapes %q via symlink", ErrUnsafeManagedDir, jarDir, cleanBase)
	}
	return realJarDir, nil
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
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		m := managedJARNameRe.FindStringSubmatch(e.Name())
		if len(m) != 2 {
			continue
		}
		fullPath := filepath.Join(dir, e.Name())
		info, err := os.Lstat(fullPath)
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

func (inst *Installer) allowedHosts() []string {
	if inst != nil && len(inst.AllowedHosts) > 0 {
		return inst.AllowedHosts
	}
	return DefaultAllowedHosts
}

func (inst *Installer) lookupExpectedSHA256(version, explicit string) (string, error) {
	if want := strings.ToLower(strings.TrimSpace(explicit)); want != "" {
		return want, nil
	}
	table := PinnedReleaseSHA256
	if inst != nil && inst.TrustedSHA256 != nil {
		table = inst.TrustedSHA256
	}
	if pinned, ok := table[strings.TrimSpace(version)]; ok && strings.TrimSpace(pinned) != "" {
		return strings.ToLower(strings.TrimSpace(pinned)), nil
	}
	return "", fmt.Errorf("%w: version %q is not in the pinned SHA-256 trust table (pinned default: %s)",
		ErrUnverifiedRelease, version, PinnedDefaultVersion)
}

// InstallLatest fetches the pinned/configured google-java-format release metadata over HTTPS,
// verifies its version against the pinned SHA-256 trust table (or opts.ExpectedSHA256),
// downloads google-java-format-<ver>-all-deps.jar into a temporary file, validates its size,
// SHA-256 digest, ZIP/JAR header, archive structure, and META-INF/MANIFEST.MF Main-Class,
// and atomically renames it with 0600 permissions into the validated managed JAR directory.
func (inst *Installer) InstallLatest(ctx context.Context, opts InstallOptions) (InstalledJAR, error) {
	if inst == nil {
		return InstalledJAR{}, ErrUnsafeManagedDir
	}
	jarDir, err := ValidateManagedDir(inst.ManagedDir)
	if err != nil {
		return InstalledJAR{}, err
	}

	hosts := inst.allowedHosts()
	releaseURL := strings.TrimSpace(inst.ReleaseURL)
	if releaseURL == "" {
		releaseURL = DefaultReleasesURL
	}
	if err := CheckAllowedHTTPSURL(releaseURL, hosts); err != nil {
		return InstalledJAR{}, err
	}

	client := inst.HTTPClient
	if client == nil {
		client = NewSecureHTTPClient(60*time.Second, nil, hosts...)
	}

	rel, err := inst.fetchRelease(ctx, client, releaseURL)
	if err != nil {
		return InstalledJAR{}, err
	}

	asset, version, err := selectAllDepsAsset(rel)
	if err != nil {
		return InstalledJAR{}, err
	}
	if err := CheckAllowedHTTPSURL(asset.BrowserDownloadURL, hosts); err != nil {
		return InstalledJAR{}, err
	}
	if asset.Size > MaxJARBytes {
		return InstalledJAR{}, fmt.Errorf("release asset %s (%d bytes) exceeds %d byte limit", asset.Name, asset.Size, MaxJARBytes)
	}

	expectedSHA, err := inst.lookupExpectedSHA256(version, opts.ExpectedSHA256)
	if err != nil {
		return InstalledJAR{}, err
	}

	return inst.downloadAndInstall(ctx, client, jarDir, asset.Name, version, asset.BrowserDownloadURL, expectedSHA)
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
	if want := strings.ToLower(strings.TrimSpace(expectedSHA256)); want == "" || gotSHA != want {
		return InstalledJAR{}, fmt.Errorf("%w: got %s, want %s", ErrSHA256Mismatch, gotSHA, want)
	}

	// Verify ZIP/JAR magic bytes, central directory, and META-INF/MANIFEST.MF Main-Class.
	if err := validateJARFile(tmpFile, written); err != nil {
		return InstalledJAR{}, err
	}

	if err := tmpFile.Sync(); err != nil {
		return InstalledJAR{}, fmt.Errorf("sync temp JAR: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return InstalledJAR{}, fmt.Errorf("close temp JAR: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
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

	var manifestFile *zip.File
	for _, zf := range zr.File {
		if strings.EqualFold(zf.Name, "META-INF/MANIFEST.MF") {
			manifestFile = zf
			break
		}
	}
	if manifestFile == nil {
		return fmt.Errorf("%w: missing META-INF/MANIFEST.MF", ErrInvalidJAR)
	}

	rc, err := manifestFile.Open()
	if err != nil {
		return fmt.Errorf("%w: open META-INF/MANIFEST.MF: %v", ErrInvalidJAR, err)
	}
	defer rc.Close()

	rawManifest, err := io.ReadAll(io.LimitReader(rc, MaxManifestBytes+1))
	if err != nil {
		return fmt.Errorf("%w: read META-INF/MANIFEST.MF: %v", ErrInvalidJAR, err)
	}
	if len(rawManifest) > MaxManifestBytes {
		return fmt.Errorf("%w: META-INF/MANIFEST.MF exceeds size limit", ErrInvalidJAR)
	}

	mainClass := parseManifestMainClass(string(rawManifest))
	if mainClass != ExpectedJARMainClass {
		return fmt.Errorf("%w: Main-Class %q != %q", ErrInvalidJAR, mainClass, ExpectedJARMainClass)
	}
	return nil
}

// parseManifestMainClass extracts Main-Class from a JAR META-INF/MANIFEST.MF,
// properly unfolding RFC-style single-space continuation lines (CRLF or LF).
func parseManifestMainClass(manifest string) string {
	scanner := bufio.NewScanner(strings.NewReader(manifest))
	var currentKey, currentVal string
	flush := func() string {
		if strings.EqualFold(currentKey, "Main-Class") {
			return strings.TrimSpace(currentVal)
		}
		return ""
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if found := flush(); found != "" {
				return found
			}
			// Main section ends at first blank line.
			break
		}
		if strings.HasPrefix(line, " ") {
			if currentKey != "" {
				currentVal += line[1:]
			}
			continue
		}
		if found := flush(); found != "" {
			return found
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			currentKey, currentVal = "", ""
			continue
		}
		currentKey = strings.TrimSpace(k)
		currentVal = strings.TrimLeft(v, " ")
	}
	return flush()
}

// CheckAllowedHTTPSURL verifies rawURL uses https:// and targets a hostname in allowedHosts.
func CheckAllowedHTTPSURL(rawURL string, allowedHosts []string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%w: invalid URL %q", ErrInsecureURL, rawURL)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: scheme %q is not allowed", ErrInsecureURL, u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return fmt.Errorf("%w: missing host in %q", ErrInsecureURL, rawURL)
	}
	hosts := allowedHosts
	if len(hosts) == 0 {
		hosts = DefaultAllowedHosts
	}
	for _, allowed := range hosts {
		if strings.EqualFold(host, strings.TrimSpace(allowed)) {
			return nil
		}
	}
	return fmt.Errorf("%w: host %q is not in allowlist", ErrInsecureURL, host)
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
