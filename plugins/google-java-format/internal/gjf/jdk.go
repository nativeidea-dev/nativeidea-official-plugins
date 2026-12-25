package gjf

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MinSupportedJDKMajor is the minimum JDK version accepted for running
	// google-java-format JARs (google-java-format 1.18+ requires JDK 11+,
	// and 1.25+ requires JDK 17+).
	MinSupportedJDKMajor = 11

	// AddExportsJDKMajor is the JDK major version starting from which JEP 396/403
	// strongly encapsulates jdk.compiler internals and requires --add-exports.
	AddExportsJDKMajor = 16

	// RecommendedJDKMajor is the JDK version recommended for the latest
	// google-java-format releases.
	RecommendedJDKMajor = 17
)

var (
	// ErrJavaNotFound is returned when no usable java runtime executable can be located.
	ErrJavaNotFound = errors.New("java executable not found; install JDK 17+ or configure Java Path in google-java-format settings")

	// ErrUnsupportedJDK is returned when the detected JDK major version is older than MinSupportedJDKMajor.
	ErrUnsupportedJDK = errors.New("unsupported JDK version")
)

// JDKAddExportsArgs are the exact JVM flags required by google-java-format on JDK 16+.
var JDKAddExportsArgs = []string{
	"--add-exports=jdk.compiler/com.sun.tools.javac.api=ALL-UNNAMED",
	"--add-exports=jdk.compiler/com.sun.tools.javac.code=ALL-UNNAMED",
	"--add-exports=jdk.compiler/com.sun.tools.javac.file=ALL-UNNAMED",
	"--add-exports=jdk.compiler/com.sun.tools.javac.parser=ALL-UNNAMED",
	"--add-exports=jdk.compiler/com.sun.tools.javac.tree=ALL-UNNAMED",
	"--add-exports=jdk.compiler/com.sun.tools.javac.util=ALL-UNNAMED",
}

// JDKInfo describes a detected Java runtime executable.
type JDKInfo struct {
	Path  string
	Major int
	Raw   string
}

type jdkCacheKey struct {
	path    string
	modUnix int64
	size    int64
}

var (
	jdkCacheMu sync.RWMutex
	jdkCache   = make(map[jdkCacheKey]JDKInfo)

	quotedVersionRe   = regexp.MustCompile(`version\s+"([^"]+)"`)
	unquotedVersionRe = regexp.MustCompile(`(?i)(?:openjdk|java)\s+([0-9]+(?:\.[0-9]+)*)`)
)

// ParseJavaVersionOutput extracts the major Java version from `java -version` output.
func ParseJavaVersionOutput(output string) (major int, raw string, ok bool) {
	if m := quotedVersionRe.FindStringSubmatch(output); len(m) == 2 {
		raw = strings.TrimSpace(m[1])
	} else if m := unquotedVersionRe.FindStringSubmatch(output); len(m) == 2 {
		raw = strings.TrimSpace(m[1])
	} else {
		return 0, "", false
	}
	major, ok = parseJavaMajor(raw)
	if !ok {
		return 0, "", false
	}
	return major, raw, true
}

func parseJavaMajor(ver string) (int, bool) {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return 0, false
	}
	// Strip prerelease or build suffixes like "21-ea", "17.0.10+7", "1.8.0_392".
	if idx := strings.IndexAny(ver, "-_+ "); idx >= 0 {
		ver = ver[:idx]
	}
	parts := strings.Split(ver, ".")
	if len(parts) == 0 {
		return 0, false
	}
	first, err := strconv.Atoi(parts[0])
	if err != nil || first <= 0 {
		return 0, false
	}
	if first == 1 && len(parts) >= 2 {
		second, err := strconv.Atoi(parts[1])
		if err != nil || second <= 0 {
			return 0, false
		}
		return second, true
	}
	return first, true
}

// ResolveJavaBinary locates the Java executable in deterministic priority order:
// 1. Explicit customPath (settings.java_path)
// 2. JAVA_HOME/bin/java(.exe)
// 3. java(.exe) on PATH (skipping third-party IDE tool directories)
func ResolveJavaBinary(customPath string) (string, error) {
	javaName := "java"
	if runtime.GOOS == "windows" {
		javaName = "java.exe"
	}

	if custom := strings.TrimSpace(customPath); custom != "" {
		if err := validateCLIPathArg(custom, "Java path"); err != nil {
			return "", err
		}
		absCustom, err := filepath.Abs(custom)
		if err != nil {
			return "", fmt.Errorf("resolve configured Java path %q: %w", custom, err)
		}
		info, err := os.Stat(absCustom)
		if err != nil {
			return "", fmt.Errorf("configured Java path %q not found: %w", custom, err)
		}
		if info.IsDir() {
			candidate := filepath.Join(absCustom, "bin", javaName)
			if isExecutableFile(candidate) {
				return candidate, nil
			}
			candidate = filepath.Join(absCustom, javaName)
			if isExecutableFile(candidate) {
				return candidate, nil
			}
			return "", fmt.Errorf("configured Java path %q is a directory without %s", custom, javaName)
		}
		return absCustom, nil
	}

	if javaHome := strings.TrimSpace(os.Getenv("JAVA_HOME")); javaHome != "" {
		candidate := filepath.Join(javaHome, "bin", javaName)
		if isExecutableFile(candidate) {
			return candidate, nil
		}
	}

	if found, ok := lookPathIsolated(javaName); ok {
		return found, nil
	}
	return "", ErrJavaNotFound
}

// DetectJDKVersion runs `java -version` (with Windows console suppression and caching)
// and returns the detected JDKInfo.
func DetectJDKVersion(ctx context.Context, javaPath string) (JDKInfo, error) {
	clean := filepath.Clean(strings.TrimSpace(javaPath))
	if clean == "" || clean == "." {
		return JDKInfo{}, ErrJavaNotFound
	}
	var key jdkCacheKey
	if st, err := os.Stat(clean); err == nil {
		key = jdkCacheKey{path: clean, modUnix: st.ModTime().UnixNano(), size: st.Size()}
		jdkCacheMu.RLock()
		cached, hit := jdkCache[key]
		jdkCacheMu.RUnlock()
		if hit {
			return cached, nil
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, clean, "-version")
	configureSubprocess(cmd)
	outBuf := newLimitedBuffer(64 << 10)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return JDKInfo{}, fmt.Errorf("timed out detecting Java version from %q", clean)
		}
		return JDKInfo{}, fmt.Errorf("failed to run %q -version: %w", clean, err)
	}

	major, raw, ok := ParseJavaVersionOutput(outBuf.String())
	if !ok {
		return JDKInfo{}, fmt.Errorf("could not parse Java version from %q output", clean)
	}
	info := JDKInfo{Path: clean, Major: major, Raw: raw}
	if key.path != "" {
		jdkCacheMu.Lock()
		jdkCache[key] = info
		jdkCacheMu.Unlock()
	}
	return info, nil
}

// validateCLIPathArg rejects relative paths starting with "-" or "@" to prevent
// flag injection and OpenJDK @argfile expansion.
func validateCLIPathArg(raw, label string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "@") {
		return fmt.Errorf("invalid %s %q: paths must not start with '-' or '@' (use an absolute path)", label, raw)
	}
	return nil
}

// BuildJavaJARArgs builds the full `java` argument list for running a
// google-java-format all-deps JAR, automatically adding the 6 required
// --add-exports flags on JDK 16+.
func BuildJavaJARArgs(jdkMajor int, jarPath string, gjfArgs []string) []string {
	cleanJar := strings.TrimSpace(jarPath)
	if cleanJar != "" && !filepath.IsAbs(cleanJar) && !strings.HasPrefix(cleanJar, "-") && !strings.HasPrefix(cleanJar, "@") {
		if abs, err := filepath.Abs(cleanJar); err == nil {
			cleanJar = abs
		}
	}
	var args []string
	if jdkMajor >= AddExportsJDKMajor {
		args = append(args, JDKAddExportsArgs...)
	}
	args = append(args, "-jar", cleanJar)
	args = append(args, gjfArgs...)
	return args
}

// isThirdPartyIDEToolDir reports whether dir belongs to a third-party IDE's
// private extension/tool directory so we remain strictly isolated from them.
func isThirdPartyIDEToolDir(dir string) bool {
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(dir)))
	if norm == "" || norm == "." {
		return false
	}
	parts := strings.Split(norm, "/")
	for _, seg := range parts {
		switch seg {
		case ".vscode", ".vscode-insiders", ".vscode-server",
			".cursor", ".cursor-server",
			".windsurf", ".windsurf-server",
			".jetbrains", ".idea", "jetbrains",
			".eclipse", ".netbeans", ".android":
			return true
		}
		if strings.HasPrefix(seg, "intellij") || strings.HasPrefix(seg, "android studio") || strings.HasPrefix(seg, "pycharm") || strings.HasPrefix(seg, "goland") || strings.HasPrefix(seg, "webstorm") {
			return true
		}
	}
	return false
}

// lookPathIsolated searches PATH for binaryName while skipping third-party IDE tool directories.
func lookPathIsolated(binaryName string) (string, bool) {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return "", false
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		if filepath.Ext(binaryName) == "" {
			exts = []string{".exe", ".cmd", ".bat", ""}
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		dir = strings.TrimSpace(dir)
		if dir == "" || isThirdPartyIDEToolDir(dir) {
			continue
		}
		for _, ext := range exts {
			candidate := filepath.Join(dir, binaryName+ext)
			if isExecutableFile(candidate) {
				return candidate, true
			}
		}
	}
	return "", false
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode().Perm()&0o111 != 0
}
