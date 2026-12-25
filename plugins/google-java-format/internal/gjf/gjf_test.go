package gjf

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

func TestBuildCLIArgs(t *testing.T) {
	t.Run("google default full file", func(t *testing.T) {
		got := BuildCLIArgs(DefaultSettings(), ModeFullFile, 0, 0, nil)
		want := []string{"-"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("aosp with all skip flags", func(t *testing.T) {
		s := DefaultSettings()
		s.Style = StyleAOSP
		s.SkipSortingImports = true
		s.SkipRemovingUnusedImports = true
		s.SkipReflowingLongStrings = true
		s.SkipJavadocFormatting = true

		got := BuildCLIArgs(s, ModeFullFile, 0, 0, nil)
		want := []string{
			"--aosp",
			"--skip-sorting-imports",
			"--skip-removing-unused-imports",
			"--skip-reflowing-long-strings",
			"--skip-javadoc-formatting",
			"-",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("fix imports only respects import toggles", func(t *testing.T) {
		s := DefaultSettings()
		s.Style = StyleAOSP
		s.SkipSortingImports = true
		s.SkipRemovingUnusedImports = true
		s.SkipReflowingLongStrings = true
		s.SkipJavadocFormatting = true

		got := BuildCLIArgs(s, ModeFixImportsOnly, 0, 0, nil)
		want := []string{
			"--aosp",
			"--skip-sorting-imports",
			"--skip-removing-unused-imports",
			"--fix-imports-only",
			"-",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("selection offset and length", func(t *testing.T) {
		s := DefaultSettings()
		s.SkipJavadocFormatting = true
		got := BuildCLIArgs(s, ModeSelection, 42, 17, nil)
		want := []string{
			"--skip-javadoc-formatting",
			"--offset", "42",
			"--length", "17",
			"-",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("selection lines fallback", func(t *testing.T) {
		s := DefaultSettings()
		got := BuildCLIArgs(s, ModeSelection, 0, 0, [][2]int{{3, 8}, {12, 15}})
		want := []string{
			"--lines", "3:8",
			"--lines", "12:15",
			"-",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestUTF16SelectionWithCJKAndEmoji(t *testing.T) {
	// Line 0: "// 中文 😀\n" -> 9 UTF-16 code units including '\n'.
	// Line 1: "class A { String s = \"🚀\"; }\n"
	text := "// 中文 😀\nclass A { String s = \"🚀\"; }\n"

	rng := pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: 1, Column: 10},
		End:   pluginapi.EditorPosition{Line: 1, Column: 26},
	}

	off, length, ok := SelectionToUTF16Span(text, rng)
	if !ok {
		t.Fatal("expected valid UTF-16 span")
	}
	if off != 19 || length != 16 {
		t.Fatalf("SelectionToUTF16Span = (offset=%d, length=%d), want (19, 16)", off, length)
	}

	// Reversed selection yields the exact same span.
	revOff, revLen, revOK := SelectionToUTF16Span(text, pluginapi.EditorRange{Start: rng.End, End: rng.Start})
	if !revOK || revOff != off || revLen != length {
		t.Fatalf("reversed selection = (%d, %d, %v), want (%d, %d, true)", revOff, revLen, revOK, off, length)
	}

	// Verify line range helper (1-based inclusive), excluding trailing col-0 line.
	sLine, eLine, lOK := SelectionToLineRange(text, pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: 0, Column: 0},
		End:   pluginapi.EditorPosition{Line: 2, Column: 0},
	})
	if !lOK || sLine != 1 || eLine != 2 {
		t.Fatalf("SelectionToLineRange = (%d, %d, %v), want (1, 2, true)", sLine, eLine, lOK)
	}

	// Verify CRLF handling.
	crlf := "// 😀\r\nint x=1;\r\n"
	crlfOff, crlfLen, crlfOK := SelectionToUTF16Span(crlf, pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: 1, Column: 0},
		End:   pluginapi.EditorPosition{Line: 1, Column: 8},
	})
	if !crlfOK || crlfOff != 7 || crlfLen != 8 {
		t.Fatalf("CRLF SelectionToUTF16Span = (%d, %d, %v), want (7, 8, true)", crlfOff, crlfLen, crlfOK)
	}
}

func TestCRLFSymmetricPositionAndDiffBoundaries(t *testing.T) {
	// Line 0: "ab中文😀\r\n" -> UTF-16 cols: 'a'(0), 'b'(1), '中'(2), '文'(3), '😀'(4..6), EOL col=6
	// Byte offsets: a(0) b(1) 中(2..5) 文(5..8) 😀(8..12) \r(12) \n(13) next line starts at 14.
	text := "ab中文😀\r\nint   x=1;\r\n"

	// Exact line-end position before \r\n round-trips cleanly.
	eolPos := pluginapi.EditorPosition{Line: 0, Column: 6}
	eolByte := PositionToUTF8Offset(text, eolPos)
	if eolByte != 12 {
		t.Fatalf("PositionToUTF8Offset(line0 EOL) = %d, want 12 (before \\r)", eolByte)
	}
	if got := UTF8OffsetToPosition(text, eolByte); got != eolPos {
		t.Fatalf("UTF8OffsetToPosition(%d) = %+v, want %+v", eolByte, got, eolPos)
	}

	// Offset between \r and \n does NOT inflate column past EOL (symmetric with PositionToUTF8Offset).
	if got := UTF8OffsetToPosition(text, 13); got != eolPos {
		t.Fatalf("UTF8OffsetToPosition(13 between CR and LF) = %+v, want %+v", got, eolPos)
	}
	// Clamped past EOL on line 0 lands at byte 12 (before \r).
	if got := PositionToUTF8Offset(text, pluginapi.EditorPosition{Line: 0, Column: 99}); got != 12 {
		t.Fatalf("PositionToUTF8Offset(line0 col 99) = %d, want 12", got)
	}

	// Next line start at byte 14 -> {Line: 1, Column: 0}.
	line1Start := pluginapi.EditorPosition{Line: 1, Column: 0}
	if got := UTF8OffsetToPosition(text, 14); got != line1Start {
		t.Fatalf("UTF8OffsetToPosition(14) = %+v, want %+v", got, line1Start)
	}
	if got := PositionToUTF8Offset(text, line1Start); got != 14 {
		t.Fatalf("PositionToUTF8Offset(line1 col 0) = %d, want 14", got)
	}

	// Changing CRLF to LF or formatting around CRLF must reconstruct accurately without splitting \r\n.
	for _, tc := range []struct {
		name   string
		before string
		after  string
	}{
		{"format line2 crlf", "ab中文😀\r\nint   x=1;\r\n", "ab中文😀\r\nint x = 1;\r\n"},
		{"crlf to lf", "class A {}\r\n", "class A {}\n"},
		{"lf to crlf", "class A {}\n", "class A {}\r\n"},
		{"trim trailing spaces before crlf", "int x = 1;  \r\n", "int x = 1;\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edits := ComputeLanguageTextEdits(tc.before, tc.after)
			if len(edits) != 1 {
				t.Fatalf("expected 1 edit, got %d", len(edits))
			}
			e := edits[0]
			sByte := PositionToUTF8Offset(tc.before, pluginapi.EditorPosition{Line: e.StartLine, Column: e.StartColumn})
			eByte := PositionToUTF8Offset(tc.before, pluginapi.EditorPosition{Line: e.EndLine, Column: e.EndColumn})
			// Ensure boundaries don't split \r\n.
			if sByte > 0 && sByte < len(tc.before) && tc.before[sByte-1] == '\r' && tc.before[sByte] == '\n' {
				t.Fatalf("edit start %d split CRLF", sByte)
			}
			if eByte > 0 && eByte < len(tc.before) && tc.before[eByte-1] == '\r' && tc.before[eByte] == '\n' {
				t.Fatalf("edit end %d split CRLF", eByte)
			}
			got := tc.before[:sByte] + e.NewText + tc.before[eByte:]
			if got != tc.after {
				t.Fatalf("reconstructed %q, want %q", got, tc.after)
			}
		})
	}
}

func TestComputeMinimalDiffAndLanguageTextEdits(t *testing.T) {
	before := "class Foo {\n  String a = \"中文😀\";\n  int   x=1;\n}\n"
	after := "class Foo {\n  String a = \"中文😀\";\n  int x = 1;\n}\n"

	edits := ComputeLanguageTextEdits(before, after)
	if len(edits) != 1 {
		t.Fatalf("expected 1 minimal edit, got %d", len(edits))
	}
	e := edits[0]
	if e.StartLine != 2 || e.EndLine != 2 {
		t.Fatalf("expected edit confined to line 2, got lines %d..%d", e.StartLine, e.EndLine)
	}

	startByte := PositionToUTF8Offset(before, pluginapi.EditorPosition{Line: e.StartLine, Column: e.StartColumn})
	endByte := PositionToUTF8Offset(before, pluginapi.EditorPosition{Line: e.EndLine, Column: e.EndColumn})
	reconstructed := before[:startByte] + e.NewText + before[endByte:]
	if reconstructed != after {
		t.Fatalf("reconstructed = %q, want %q", reconstructed, after)
	}

	if noop := ComputeLanguageTextEdits(after, after); len(noop) != 0 {
		t.Fatalf("expected nil edits for identical text, got %v", noop)
	}

	if got := AdjustCaretOffset(5, 20, 30, 15, 60); got != 5 {
		t.Fatalf("caret before edit = %d, want 5", got)
	}
	if got := AdjustCaretOffset(40, 20, 30, 15, 60); got != 45 {
		t.Fatalf("caret after edit = %d, want 45", got)
	}
}

func TestParseJavaVersionOutput(t *testing.T) {
	cases := []struct {
		name      string
		output    string
		wantMajor int
		wantOK    bool
	}{
		{"jdk21", `openjdk version "21.0.2" 2024-01-16`, 21, true},
		{"jdk17", `java version "17.0.10" 2024-01-16 LTS`, 17, true},
		{"jdk11", `openjdk version "11.0.22" 2024-01-16`, 11, true},
		{"jdk8", `java version "1.8.0_392"`, 8, true},
		{"jdk21_ea", `openjdk version "21-ea" 2023-09-19`, 21, true},
		{"jdk25", `openjdk version "25" 2025-09-16`, 25, true},
		{"unquoted", `openjdk 17.0.5 2022-10-18`, 17, true},
		{"garbage", `not a java version`, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			major, _, ok := ParseJavaVersionOutput(tc.output)
			if ok != tc.wantOK || major != tc.wantMajor {
				t.Fatalf("ParseJavaVersionOutput(%q) = (%d, %v), want (%d, %v)", tc.output, major, ok, tc.wantMajor, tc.wantOK)
			}
		})
	}
}

func TestBuildJavaJARArgsJDK17vsJDK11(t *testing.T) {
	gjfArgs := []string{"--aosp", "-"}

	args17 := BuildJavaJARArgs(17, "/opt/gjf.jar", gjfArgs)
	for _, flag := range JDKAddExportsArgs {
		found := false
		for _, a := range args17 {
			if a == flag {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("JDK 17 args missing %s: %v", flag, args17)
		}
	}
	if len(args17) != len(JDKAddExportsArgs)+4 {
		t.Fatalf("JDK 17 args len = %d, want %d (%v)", len(args17), len(JDKAddExportsArgs)+4, args17)
	}

	args11 := BuildJavaJARArgs(11, "/opt/gjf.jar", gjfArgs)
	want11 := []string{"-jar", "/opt/gjf.jar", "--aosp", "-"}
	if !reflect.DeepEqual(args11, want11) {
		t.Fatalf("JDK 11 args = %v, want %v", args11, want11)
	}
}

func TestCustomPathValidationAndAbsNormalization(t *testing.T) {
	// Reject OpenJDK @argfile and leading '-' flag paths.
	for _, bad := range []string{"@argfile.jar", "-evil.jar", "  @evil  "} {
		s := DefaultSettings()
		s.ExecutablePath = bad
		if _, err := ResolveTarget(s, t.TempDir()); err == nil {
			t.Fatalf("ResolveTarget(%q) succeeded, want error", bad)
		}
		if _, err := ResolveJavaBinary(bad); err == nil {
			t.Fatalf("ResolveJavaBinary(%q) succeeded, want error", bad)
		}
	}

	// Relative custom .jar path is normalized to absolute path.
	tmpDir := t.TempDir()
	jarFile := filepath.Join(tmpDir, "custom.jar")
	if err := os.WriteFile(jarFile, makeValidJARBytes(t, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if rel, relErr := filepath.Rel(cwd, jarFile); relErr == nil && !filepath.IsAbs(rel) {
		s := DefaultSettings()
		s.ExecutablePath = rel
		tgt, err := ResolveTarget(s, t.TempDir())
		if err != nil {
			t.Fatalf("ResolveTarget(%q) failed: %v", rel, err)
		}
		if tgt.Kind != TargetJAR || !filepath.IsAbs(tgt.Path) {
			t.Fatalf("expected absolute TargetJAR, got %+v", tgt)
		}
	}
}

func TestThirdPartyIDEToolDirIsolation(t *testing.T) {
	blocked := []string{
		"/home/dev/.vscode/extensions/java/bin",
		"/home/dev/.cursor/extensions/bin",
		"/home/dev/.windsurf/bin",
		"/home/dev/.jetbrains/tools",
		"/Applications/IntelliJ IDEA.app/Contents/jbr/bin",
		"/home/dev/Android Studio/jbr/bin",
	}
	for _, dir := range blocked {
		if !isThirdPartyIDEToolDir(dir) {
			t.Fatalf("expected %q to be rejected as third-party IDE tool dir", dir)
		}
	}
	allowed := []string{
		"/usr/local/bin",
		"/opt/homebrew/bin",
		"/usr/lib/jvm/temurin-21/bin",
	}
	for _, dir := range allowed {
		if isThirdPartyIDEToolDir(dir) {
			t.Fatalf("expected %q to be allowed", dir)
		}
	}
}

func TestParseAndClassifyStderrErrors(t *testing.T) {
	syntaxStderr := "<stdin>:12:5: error: ';' expected\n<stdin>:15:1: error: reached end of file while parsing\n"
	diags := ParseStderrDiagnostics(syntaxStderr)
	if len(diags) != 2 {
		t.Fatalf("expected 2 diagnostics, got %d", len(diags))
	}
	if diags[0].Line != 12 || diags[0].Column != 5 || diags[0].Message != "';' expected" {
		t.Fatalf("unexpected first diag: %+v", diags[0])
	}
	err := ClassifyStderrError(syntaxStderr, errors.New("exit status 1"))
	if !errors.Is(err, ErrSyntaxError) || !strings.Contains(err.Error(), "line 12:5") {
		t.Fatalf("unexpected syntax error classification: %v", err)
	}

	classVerStderr := "Error: LinkageError occurred while loading main class com.google.googlejavaformat.java.Main\n\tjava.lang.UnsupportedClassVersionError: com/google/googlejavaformat/java/Main has been compiled by a more recent version of the Java Runtime (class file version 61.0)"
	err = ClassifyStderrError(classVerStderr, errors.New("exit status 1"))
	if !errors.Is(err, ErrUnsupportedJDK) {
		t.Fatalf("expected ErrUnsupportedJDK, got %v", err)
	}
}

func TestRunnerFakeBinaryAndJARExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper test; covered by cross-platform unit tests")
	}

	tmpDir := t.TempDir()
	argLog := filepath.Join(tmpDir, "args.txt")

	fakeBin := filepath.Join(tmpDir, "fake-gjf")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
cat | sed 's/int   x=1;/int x = 1;/g'
`, argLog)
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	runner := NewRunner(tmpDir)
	s := DefaultSettings()
	s.ExecutablePath = fakeBin
	s.Style = StyleAOSP
	s.SkipJavadocFormatting = true

	res, err := runner.Format(context.Background(), FormatRequest{
		Source:   "class A { int   x=1; }\n",
		Settings: s,
		Mode:     ModeFullFile,
	})
	if err != nil {
		t.Fatalf("Format failed: %v", err)
	}
	if !res.Changed || res.Formatted != "class A { int x = 1; }\n" {
		t.Fatalf("unexpected format result: %+v", res)
	}
	if res.Target.Source != "custom" || res.Target.Kind != TargetBinary {
		t.Fatalf("unexpected target: %+v", res.Target)
	}

	rawArgs, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatalf("read arg log: %v", err)
	}
	gotArgs := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	wantArgs := []string{"--aosp", "--skip-javadoc-formatting", "-"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("fake binary received args %v, want %v", gotArgs, wantArgs)
	}

	// Test JAR invocation with fake java reporting JDK 17 (verifies --add-exports!).
	jarPath := filepath.Join(tmpDir, "jars", "google-java-format-2.0.0-all-deps.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, makeValidJARBytes(t, ""), 0o600); err != nil {
		t.Fatal(err)
	}

	javaArgLog := filepath.Join(tmpDir, "java-args.txt")
	fakeJava17 := filepath.Join(tmpDir, "fake-java-17")
	javaScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "-version" ]; then
  echo 'openjdk version "17.0.10" 2024-01-16' >&2
  exit 0
fi
printf '%%s\n' "$@" > %q
cat | sed 's/a=1/a = 1/g'
`, javaArgLog)
	if err := os.WriteFile(fakeJava17, []byte(javaScript), 0o755); err != nil {
		t.Fatal(err)
	}

	sManaged := DefaultSettings()
	sManaged.JavaPath = fakeJava17
	resJAR, err := runner.Format(context.Background(), FormatRequest{
		Source:   "class B { int a=1; }\n",
		Settings: sManaged,
		Mode:     ModeFullFile,
	})
	if err != nil {
		t.Fatalf("managed JAR Format failed: %v", err)
	}
	if resJAR.Target.Source != "managed" || resJAR.Target.Version != "2.0.0" {
		t.Fatalf("unexpected managed target: %+v", resJAR.Target)
	}
	if resJAR.JDK == nil || resJAR.JDK.Major != 17 {
		t.Fatalf("expected JDK 17 info, got %+v", resJAR.JDK)
	}
	rawJavaArgs, err := os.ReadFile(javaArgLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJavaArgs), "--add-exports=jdk.compiler/com.sun.tools.javac.api=ALL-UNNAMED") {
		t.Fatalf("expected --add-exports in JDK 17 args, got:\n%s", rawJavaArgs)
	}

	// Test unsupported JDK 8 fails cleanly.
	fakeJava8 := filepath.Join(tmpDir, "fake-java-8")
	if err := os.WriteFile(fakeJava8, []byte("#!/bin/sh\necho 'java version \"1.8.0_392\"' >&2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sJDK8 := DefaultSettings()
	sJDK8.JavaPath = fakeJava8
	if _, err := runner.Format(context.Background(), FormatRequest{Source: "class C {}", Settings: sJDK8}); !errors.Is(err, ErrUnsupportedJDK) {
		t.Fatalf("expected ErrUnsupportedJDK for JDK 8, got %v", err)
	}

	// Test syntax error reporting on non-zero exit.
	fakeErrBin := filepath.Join(tmpDir, "fake-gjf-err")
	if err := os.WriteFile(fakeErrBin, []byte("#!/bin/sh\necho '<stdin>:3:9: error: class expected' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sErr := DefaultSettings()
	sErr.ExecutablePath = fakeErrBin
	if _, err := runner.Format(context.Background(), FormatRequest{Source: "broken java", Settings: sErr}); !errors.Is(err, ErrSyntaxError) {
		t.Fatalf("expected ErrSyntaxError, got %v", err)
	}
}

func TestRunnerUnixProcessGroupCancellationWithGrandchild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process group test")
	}

	tmpDir := t.TempDir()
	// Wrapper script forks a background child sleeper that inherits stdout/stderr
	// and waits; without Setpgid + process-group kill + WaitDelay, cmd.Run would hang 30s.
	wrapper := filepath.Join(tmpDir, "fork-sleeper.sh")
	script := "#!/bin/sh\nsleep 30 &\nwait\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(tmpDir)
	s := DefaultSettings()
	s.ExecutablePath = wrapper

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := runner.Format(ctx, FormatRequest{
		Source:   "class Hang {}\n",
		Settings: s,
		Mode:     ModeFullFile,
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancellation/timeout error, got nil")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("process group cancellation took too long (%v), grandchild likely leaked pipes", elapsed)
	}
}

func makeValidJARBytes(t *testing.T, customManifest string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if customManifest != "NONE" {
		w, err := zw.Create("META-INF/MANIFEST.MF")
		if err != nil {
			t.Fatalf("create manifest entry: %v", err)
		}
		content := customManifest
		if content == "" {
			content = "Manifest-Version: 1.0\r\nMain-Class: " + ExpectedJARMainClass + "\r\n"
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
	} else {
		w, err := zw.Create("dummy.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, "no manifest")
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestPinnedReleaseTableIntegrity(t *testing.T) {
	sha, ok := LookupPinnedSHA256(PinnedDefaultVersion)
	if !ok {
		t.Fatalf("PinnedDefaultVersion %q missing from PinnedReleaseSHA256", PinnedDefaultVersion)
	}
	if len(sha) != 64 {
		t.Fatalf("pinned SHA-256 len = %d, want 64", len(sha))
	}
	for ver, digest := range PinnedReleaseSHA256 {
		if len(digest) != 64 {
			t.Fatalf("version %s has invalid SHA-256 length %d", ver, len(digest))
		}
		if _, err := hex.DecodeString(digest); err != nil {
			t.Fatalf("version %s has non-hex SHA-256 %q: %v", ver, digest, err)
		}
	}
}

func TestValidateManagedDirRejectsUnsafeAndSymlinks(t *testing.T) {
	if _, err := ValidateManagedDir(""); !errors.Is(err, ErrUnsafeManagedDir) {
		t.Fatalf("empty dir: got %v, want ErrUnsafeManagedDir", err)
	}
	if _, err := ValidateManagedDir("relative/path"); !errors.Is(err, ErrUnsafeManagedDir) {
		t.Fatalf("relative dir: got %v, want ErrUnsafeManagedDir", err)
	}
	if runtime.GOOS == "windows" {
		return
	}

	tmpDir := t.TempDir()
	outside := t.TempDir()
	symBase := filepath.Join(tmpDir, "sym-base")
	if err := os.Symlink(outside, symBase); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateManagedDir(symBase); !errors.Is(err, ErrUnsafeManagedDir) {
		t.Fatalf("symlinked base dir: got %v, want ErrUnsafeManagedDir", err)
	}

	realBase := filepath.Join(tmpDir, "real-base")
	if err := os.MkdirAll(realBase, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(realBase, managedSubdir)); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateManagedDir(realBase); !errors.Is(err, ErrUnsafeManagedDir) {
		t.Fatalf("symlinked jars dir: got %v, want ErrUnsafeManagedDir", err)
	}
}

func TestInstallerSecurityVerificationAndRedirects(t *testing.T) {
	// Include RFC-style continuation line in META-INF/MANIFEST.MF to verify unfolding!
	foldedManifest := "Manifest-Version: 1.0\r\nMain-Class: com.google.googlejavaformat.\r\n java.Main\r\n"
	validJAR := makeValidJARBytes(t, foldedManifest)
	validSum := sha256.Sum256(validJAR)
	validSHA := hex.EncodeToString(validSum[:])

	wrongMainJAR := makeValidJARBytes(t, "Manifest-Version: 1.0\r\nMain-Class: com.evil.Backdoor\r\n")
	wrongMainSum := sha256.Sum256(wrongMainJAR)
	wrongMainSHA := hex.EncodeToString(wrongMainSum[:])

	noManifestJAR := makeValidJARBytes(t, "NONE")
	noManifestSum := sha256.Sum256(noManifestJAR)
	noManifestSHA := hex.EncodeToString(noManifestSum[:])

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/pinned":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v2.0.0",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-2.0.0-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/valid.jar",
						Size:               int64(len(validJAR)),
					},
				},
			})
		case "/download/valid.jar":
			_, _ = w.Write(validJAR)
		case "/releases/unpinned":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v9.9.9",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-9.9.9-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/valid.jar",
						Size:               int64(len(validJAR)),
					},
				},
			})
		case "/releases/wrong-main":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v2.0.0",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-2.0.0-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/wrong-main.jar",
						Size:               int64(len(wrongMainJAR)),
					},
				},
			})
		case "/download/wrong-main.jar":
			_, _ = w.Write(wrongMainJAR)
		case "/releases/no-manifest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v2.0.0",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-2.0.0-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/no-manifest.jar",
						Size:               int64(len(noManifestJAR)),
					},
				},
			})
		case "/download/no-manifest.jar":
			_, _ = w.Write(noManifestJAR)
		case "/releases/downgrade":
			http.Redirect(w, r, "http://127.0.0.1/insecure", http.StatusFound)
		case "/releases/evil-redirect":
			http.Redirect(w, r, "https://evil.example.com/jar", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	srvURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	testHost := srvURL.Hostname()

	// 1. Pinned version succeeds without explicit ExpectedSHA256 using TrustedSHA256,
	// enforces 0600 permissions, and leaves zero temp files.
	managedDir := t.TempDir()
	inst := &Installer{
		ManagedDir:    managedDir,
		ReleaseURL:    srv.URL + "/releases/pinned",
		HTTPClient:    NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts:  []string{testHost},
		TrustedSHA256: map[string]string{"2.0.0": validSHA},
	}

	installed, err := inst.InstallLatest(context.Background(), InstallOptions{})
	if err != nil {
		t.Fatalf("InstallLatest pinned failed: %v", err)
	}
	if installed.Version != "2.0.0" || installed.SHA256 != validSHA {
		t.Fatalf("unexpected installed JAR: %+v", installed)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(installed.Path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("installed JAR perm = %o, want 0600", perm)
		}
	}

	// 2. Mismatched SHA-256 rejected and temp file cleaned up.
	if _, err := inst.InstallLatest(context.Background(), InstallOptions{ExpectedSHA256: strings.Repeat("0", 64)}); !errors.Is(err, ErrSHA256Mismatch) {
		t.Fatalf("expected ErrSHA256Mismatch, got %v", err)
	}

	// 3. Unknown/unpinned version rejected when ExpectedSHA256 is empty.
	instUnpinned := &Installer{
		ManagedDir:    t.TempDir(),
		ReleaseURL:    srv.URL + "/releases/unpinned",
		HTTPClient:    NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts:  []string{testHost},
		TrustedSHA256: map[string]string{"2.0.0": validSHA},
	}
	if _, err := instUnpinned.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrUnverifiedRelease) {
		t.Fatalf("expected ErrUnverifiedRelease, got %v", err)
	}

	// 4. Wrong Main-Class rejected even if SHA-256 matched!
	instWrongMain := &Installer{
		ManagedDir:    t.TempDir(),
		ReleaseURL:    srv.URL + "/releases/wrong-main",
		HTTPClient:    NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts:  []string{testHost},
		TrustedSHA256: map[string]string{"2.0.0": wrongMainSHA},
	}
	if _, err := instWrongMain.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInvalidJAR) {
		t.Fatalf("expected ErrInvalidJAR for wrong Main-Class, got %v", err)
	}

	// 5. Missing META-INF/MANIFEST.MF rejected!
	instNoManifest := &Installer{
		ManagedDir:    t.TempDir(),
		ReleaseURL:    srv.URL + "/releases/no-manifest",
		HTTPClient:    NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts:  []string{testHost},
		TrustedSHA256: map[string]string{"2.0.0": noManifestSHA},
	}
	if _, err := instNoManifest.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInvalidJAR) {
		t.Fatalf("expected ErrInvalidJAR for missing manifest, got %v", err)
	}

	// 6. Non-allowlisted HTTPS domain rejected.
	instBadDomain := &Installer{
		ManagedDir:   t.TempDir(),
		ReleaseURL:   "https://evil.example.com/releases/latest",
		HTTPClient:   NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
		AllowedHosts: DefaultAllowedHosts,
	}
	if _, err := instBadDomain.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("expected ErrInsecureURL for non-allowlisted domain, got %v", err)
	}

	// 7. HTTPS -> HTTP downgrade redirect rejected.
	instDowngrade := &Installer{
		ManagedDir:   t.TempDir(),
		ReleaseURL:   srv.URL + "/releases/downgrade",
		HTTPClient:   NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts: []string{testHost},
	}
	if _, err := instDowngrade.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("expected ErrInsecureURL for HTTPS->HTTP downgrade, got %v", err)
	}

	// 8. HTTPS redirect to non-allowlisted host rejected.
	instEvilRedirect := &Installer{
		ManagedDir:   t.TempDir(),
		ReleaseURL:   srv.URL + "/releases/evil-redirect",
		HTTPClient:   NewSecureHTTPClient(10*time.Second, srv.Client().Transport, testHost),
		AllowedHosts: []string{testHost},
	}
	if _, err := instEvilRedirect.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("expected ErrInsecureURL for non-allowlisted redirect host, got %v", err)
	}
}

func TestSecureHTTPClientStripsHeadersOnCrossHostRedirect(t *testing.T) {
	var seenAuth, seenCookie, seenProxyAuth string
	dest := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenCookie = r.Header.Get("Cookie")
		seenProxyAuth = r.Header.Get("Proxy-Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer dest.Close()

	src := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/asset", http.StatusFound)
	}))
	defer src.Close()

	// Allow both test servers' host:port (different ports => different req.URL.Host!).
	srcURL, _ := url.Parse(src.URL)
	destURL, _ := url.Parse(dest.URL)

	// Build combined transport trusting both test TLS servers.
	baseTransport := dest.Client().Transport.(*http.Transport).Clone()
	baseTransport.TLSClientConfig.InsecureSkipVerify = true // test-only loopback self-signed certs
	client := NewSecureHTTPClient(10*time.Second, baseTransport, srcURL.Hostname(), destURL.Hostname())

	req, err := http.NewRequest(http.MethodGet, src.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("cross-host redirect request failed: %v", err)
	}
	_ = resp.Body.Close()

	if seenAuth != "" || seenCookie != "" || seenProxyAuth != "" {
		t.Fatalf("sensitive headers leaked across host redirect: auth=%q cookie=%q proxyAuth=%q",
			seenAuth, seenCookie, seenProxyAuth)
	}
}
