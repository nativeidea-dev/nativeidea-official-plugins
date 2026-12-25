package gjf

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// FormatMode controls which google-java-format operation is performed.
type FormatMode int

const (
	ModeFullFile FormatMode = iota
	ModeSelection
	ModeFixImportsOnly
)

// TargetKind distinguishes a native/wrapper executable from an all-deps JAR.
type TargetKind string

const (
	TargetBinary TargetKind = "binary"
	TargetJAR    TargetKind = "jar"
)

// ResolvedTarget identifies how google-java-format will be invoked.
type ResolvedTarget struct {
	Kind    TargetKind
	Path    string
	Source  string // "custom", "managed", "system"
	Version string // populated when Source == "managed"
}

// SyntaxDiagnostic represents a parsed Java syntax error reported on stderr.
type SyntaxDiagnostic struct {
	Line    int // 1-based line number from google-java-format stderr
	Column  int // 1-based column number from google-java-format stderr
	Message string
}

var (
	// ErrFormatterNotFound indicates no custom, managed, or system google-java-format was found.
	ErrFormatterNotFound = errors.New("google-java-format executable or JAR not found; run 'google-java-format: Download / Update Managed JAR' or set Executable Path in Settings")

	// ErrOutputTooLarge indicates formatted output exceeded the safety cap.
	ErrOutputTooLarge = errors.New("formatted output exceeded 16 MiB safety limit")

	// ErrSyntaxError wraps Java parser failures reported by google-java-format.
	ErrSyntaxError = errors.New("Java syntax error")

	stderrDiagRe = regexp.MustCompile(`(?m)^(?:<stdin>|[^:\r\n]+):(\d+):(\d+):\s*(?:error:\s*)?(.+)$`)
)

// ResolveTarget locates google-java-format in deterministic priority order:
//  1. Explicit settings.ExecutablePath (executable binary OR .jar file)
//  2. Managed google-java-format-<version>-all-deps.jar in plugin managed data dir
//  3. System google-java-format binary on PATH (isolated from third-party IDE tool dirs)
func ResolveTarget(settings Settings, managedDir string) (ResolvedTarget, error) {
	s := settings.Normalize()
	if s.ExecutablePath != "" {
		if err := validateCLIPathArg(s.ExecutablePath, "executable path"); err != nil {
			return ResolvedTarget{}, err
		}
		absPath, err := filepath.Abs(s.ExecutablePath)
		if err != nil {
			return ResolvedTarget{}, fmt.Errorf("resolve configured executable path %q: %w", s.ExecutablePath, err)
		}
		st, err := os.Stat(absPath)
		if err != nil {
			return ResolvedTarget{}, fmt.Errorf("configured executable path %q not found: %w", s.ExecutablePath, err)
		}
		if st.IsDir() {
			return ResolvedTarget{}, fmt.Errorf("configured executable path %q is a directory; specify a google-java-format binary or -all-deps.jar file", s.ExecutablePath)
		}
		if strings.EqualFold(filepath.Ext(absPath), ".jar") {
			return ResolvedTarget{
				Kind:   TargetJAR,
				Path:   absPath,
				Source: "custom",
			}, nil
		}
		return ResolvedTarget{
			Kind:   TargetBinary,
			Path:   absPath,
			Source: "custom",
		}, nil
	}

	if installed, ok := FindLatestManagedJAR(managedDir); ok {
		return ResolvedTarget{
			Kind:    TargetJAR,
			Path:    installed.Path,
			Source:  "managed",
			Version: installed.Version,
		}, nil
	}

	if binPath, ok := lookPathIsolated("google-java-format"); ok {
		return ResolvedTarget{
			Kind:   TargetBinary,
			Path:   binPath,
			Source: "system",
		}, nil
	}

	return ResolvedTarget{}, ErrFormatterNotFound
}

// BuildCLIArgs constructs google-java-format CLI arguments reading from stdin ("-").
// For ModeSelection, if selLengthUTF16 > 0, --offset and --length (UTF-16 code units)
// are passed; otherwise any 1-based inclusive lineRanges are passed via --lines.
func BuildCLIArgs(settings Settings, mode FormatMode, selOffsetUTF16, selLengthUTF16 int, lineRanges [][2]int) []string {
	s := settings.Normalize()
	args := make([]string, 0, 10)

	if s.Style == StyleAOSP {
		args = append(args, "--aosp")
	}
	if s.SkipSortingImports {
		args = append(args, "--skip-sorting-imports")
	}
	if s.SkipRemovingUnusedImports {
		args = append(args, "--skip-removing-unused-imports")
	}

	switch mode {
	case ModeFixImportsOnly:
		args = append(args, "--fix-imports-only")
	case ModeSelection:
		if s.SkipReflowingLongStrings {
			args = append(args, "--skip-reflowing-long-strings")
		}
		if s.SkipJavadocFormatting {
			args = append(args, "--skip-javadoc-formatting")
		}
		if selLengthUTF16 > 0 {
			if selOffsetUTF16 < 0 {
				selOffsetUTF16 = 0
			}
			args = append(args,
				"--offset", strconv.Itoa(selOffsetUTF16),
				"--length", strconv.Itoa(selLengthUTF16),
			)
		} else {
			for _, lr := range lineRanges {
				if lr[0] > 0 && lr[1] >= lr[0] {
					args = append(args, "--lines", fmt.Sprintf("%d:%d", lr[0], lr[1]))
				}
			}
		}
	default: // ModeFullFile
		if s.SkipReflowingLongStrings {
			args = append(args, "--skip-reflowing-long-strings")
		}
		if s.SkipJavadocFormatting {
			args = append(args, "--skip-javadoc-formatting")
		}
	}

	// Always read source from stdin and write formatted result to stdout.
	args = append(args, "-")
	return args
}

// ParseStderrDiagnostics extracts structured line/column error messages from
// google-java-format stderr output (e.g. "<stdin>:12:5: error: ';' expected").
func ParseStderrDiagnostics(stderr string) []SyntaxDiagnostic {
	matches := stderrDiagRe.FindAllStringSubmatch(stderr, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]SyntaxDiagnostic, 0, len(matches))
	for _, m := range matches {
		line, err1 := strconv.Atoi(m[1])
		col, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil {
			continue
		}
		msg := strings.TrimSpace(m[3])
		if msg == "" {
			continue
		}
		out = append(out, SyntaxDiagnostic{
			Line:    line,
			Column:  col,
			Message: msg,
		})
	}
	return out
}

// ClassifyStderrError translates google-java-format / JVM stderr output into
// an actionable, user-facing error.
func ClassifyStderrError(stderr string, runErr error) error {
	trimmed := strings.TrimSpace(stderr)
	lower := strings.ToLower(trimmed)

	if strings.Contains(lower, "unsupportedclassversionerror") ||
		strings.Contains(lower, "compiled by a more recent version of the java runtime") {
		return fmt.Errorf("%w: this google-java-format JAR requires a newer JDK (JDK 17+ recommended); update JAVA_HOME or Java Path in settings", ErrUnsupportedJDK)
	}
	if strings.Contains(lower, "does not export com.sun.tools.javac") ||
		strings.Contains(lower, "illegalaccesserror") && strings.Contains(lower, "javac") {
		return fmt.Errorf("JVM rejected jdk.compiler access (--add-exports required on JDK 16+): %s", firstMeaningfulLine(trimmed))
	}

	if diags := ParseStderrDiagnostics(trimmed); len(diags) > 0 {
		d := diags[0]
		if len(diags) == 1 {
			return fmt.Errorf("%w at line %d:%d: %s", ErrSyntaxError, d.Line, d.Column, d.Message)
		}
		return fmt.Errorf("%w at line %d:%d: %s (+%d more)", ErrSyntaxError, d.Line, d.Column, d.Message, len(diags)-1)
	}

	if line := firstMeaningfulLine(trimmed); line != "" {
		return fmt.Errorf("google-java-format failed: %s", line)
	}
	if runErr != nil {
		return fmt.Errorf("google-java-format failed: %w", runErr)
	}
	return errors.New("google-java-format failed")
}

func firstMeaningfulLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 240 {
			return line[:240] + "..."
		}
		return line
	}
	return ""
}
