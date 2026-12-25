package gjf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const (
	// MaxStdoutBytes bounds formatted stdout read from google-java-format (16 MiB).
	MaxStdoutBytes = 16 << 20
	// MaxStderrBytes bounds diagnostic stderr read from google-java-format (1 MiB).
	MaxStderrBytes = 1 << 20
)

// limitedBuffer captures up to limit bytes and tracks whether output was truncated.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if b.limit <= 0 {
		b.truncated = true
		return origLen, nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return origLen, nil
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

func (b *limitedBuffer) Truncated() bool {
	return b.truncated
}

// FormatRequest describes a single google-java-format invocation.
type FormatRequest struct {
	Source         string
	Settings       Settings
	Mode           FormatMode
	SelOffsetUTF16 int
	SelLengthUTF16 int
	LineRanges     [][2]int
}

// FormatResult holds the output of a successful google-java-format execution.
type FormatResult struct {
	Formatted string
	Changed   bool
	Target    ResolvedTarget
	JDK       *JDKInfo
	Args      []string
}

// Runner executes google-java-format via stdin/stdout with bounded buffers,
// JDK version detection + --add-exports, timeout enforcement, and hidden
// Windows process attributes.
type Runner struct {
	ManagedDir string

	// Optional test hooks; nil uses real implementations.
	DetectJDKFn func(ctx context.Context, javaPath string) (JDKInfo, error)
}

// NewRunner creates a Runner backed by managedDir for managed JAR lookup.
func NewRunner(managedDir string) *Runner {
	return &Runner{ManagedDir: managedDir}
}

// Format runs google-java-format on req.Source and returns the formatted Java text.
func (r *Runner) Format(ctx context.Context, req FormatRequest) (FormatResult, error) {
	settings := req.Settings.Normalize()

	target, err := ResolveTarget(settings, r.ManagedDir)
	if err != nil {
		return FormatResult{}, err
	}

	gjfArgs := BuildCLIArgs(settings, req.Mode, req.SelOffsetUTF16, req.SelLengthUTF16, req.LineRanges)

	var (
		binPath string
		cmdArgs []string
		jdkInfo *JDKInfo
	)

	switch target.Kind {
	case TargetJAR:
		javaPath, err := ResolveJavaBinary(settings.JavaPath)
		if err != nil {
			return FormatResult{}, err
		}
		detect := DetectJDKVersion
		if r != nil && r.DetectJDKFn != nil {
			detect = r.DetectJDKFn
		}
		jdk, err := detect(ctx, javaPath)
		if err != nil {
			return FormatResult{}, err
		}
		if jdk.Major < MinSupportedJDKMajor {
			return FormatResult{}, fmt.Errorf("%w: detected Java %s (JDK %d), but google-java-format requires JDK %d+ (JDK %d+ recommended)",
				ErrUnsupportedJDK, jdk.Raw, jdk.Major, MinSupportedJDKMajor, RecommendedJDKMajor)
		}
		jdkCopy := jdk
		jdkInfo = &jdkCopy
		binPath = javaPath
		cmdArgs = BuildJavaJARArgs(jdk.Major, target.Path, gjfArgs)
	default:
		binPath = target.Path
		cmdArgs = gjfArgs
	}

	runCtx, cancel := context.WithTimeout(ctx, settings.Timeout())
	defer cancel()

	cmd := exec.CommandContext(runCtx, binPath, cmdArgs...)
	applyHiddenProcessAttrs(cmd)

	stdoutBuf := newLimitedBuffer(MaxStdoutBytes)
	stderrBuf := newLimitedBuffer(MaxStderrBytes)
	cmd.Stdin = strings.NewReader(req.Source)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	runErr := cmd.Run()
	if runErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return FormatResult{}, fmt.Errorf("google-java-format timed out after %ds", settings.TimeoutSeconds)
		}
		if errors.Is(runCtx.Err(), context.Canceled) {
			return FormatResult{}, context.Canceled
		}
		return FormatResult{}, ClassifyStderrError(stderrBuf.String(), runErr)
	}

	if stdoutBuf.Truncated() {
		return FormatResult{}, ErrOutputTooLarge
	}

	formatted := stdoutBuf.String()
	// Guard against empty stdout when input was non-empty (e.g. broken wrapper script).
	if len(formatted) == 0 && len(strings.TrimSpace(req.Source)) > 0 {
		if stderr := strings.TrimSpace(stderrBuf.String()); stderr != "" {
			return FormatResult{}, ClassifyStderrError(stderr, nil)
		}
		return FormatResult{}, errors.New("google-java-format produced empty output for non-empty input")
	}

	return FormatResult{
		Formatted: formatted,
		Changed:   formatted != req.Source,
		Target:    target,
		JDK:       jdkInfo,
		Args:      cmdArgs,
	}, nil
}
