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
	// Line 0: "// 中文 😀\n"
	//   '/'(1) '/'(1) ' '(1) '中'(1 u16 / 3 u8) '文'(1 u16 / 3 u8) ' '(1) '😀'(2 u16 / 4 u8) '\n'(1)
	//   Total line 0 UTF-16 units = 9 (including '\n'), UTF-8 bytes = 15.
	// Line 1: "class A { String s = \"🚀\"; }\n"
	text := "// 中文 😀\nclass A { String s = \"🚀\"; }\n"

	// Select "String s = \"🚀\";" on line 1:
	// "class A { " is 10 ASCII chars -> col 10.
	// "String s = \"" is 12 chars, '🚀' is 2 UTF-16 code units, "\";" is 2 chars -> 16 UTF-16 code units.
	rng := pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: 1, Column: 10},
		End:   pluginapi.EditorPosition{Line: 1, Column: 26},
	}

	off, length, ok := SelectionToUTF16Span(text, rng)
	if !ok {
		t.Fatal("expected valid UTF-16 span")
	}
	// Line 0 has 9 UTF-16 code units, plus column 10 on line 1 = 19.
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
	// Line 0: '/' '/' ' ' '😀'(2) '\r'(1) '\n'(1) = 7 UTF-16 units.
	crlfOff, crlfLen, crlfOK := SelectionToUTF16Span(crlf, pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: 1, Column: 0},
		End:   pluginapi.EditorPosition{Line: 1, Column: 8},
	})
	if !crlfOK || crlfOff != 7 || crlfLen != 8 {
		t.Fatalf("CRLF SelectionToUTF16Span = (%d, %d, %v), want (7, 8, true)", crlfOff, crlfLen, crlfOK)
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

	// No-op when unchanged.
	if noop := ComputeLanguageTextEdits(after, after); len(noop) != 0 {
		t.Fatalf("expected nil edits for identical text, got %v", noop)
	}

	// Verify AdjustCaretOffset preserves relative position.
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
	jarPath := filepath.Join(tmpDir, "jars", "google-java-format-1.25.2-all-deps.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, makeValidJARBytes(t), 0o644); err != nil {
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
	if resJAR.Target.Source != "managed" || resJAR.Target.Version != "1.25.2" {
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

func makeValidJARBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatalf("create manifest entry: %v", err)
	}
	if _, err := io.WriteString(w, "Manifest-Version: 1.0\nMain-Class: com.google.googlejavaformat.java.Main\n"); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestInstallerHTTPSAndAtomicInstall(t *testing.T) {
	jarData := makeValidJARBytes(t)
	sum := sha256.Sum256(jarData)
	jarSHA := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.25.2",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-1.25.2.jar",
						BrowserDownloadURL: srv.URL + "/download/small.jar",
						Size:               128,
					},
					{
						Name:               "google-java-format-1.25.2-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/google-java-format-1.25.2-all-deps.jar",
						Size:               int64(len(jarData)),
					},
				},
			})
		case "/download/google-java-format-1.25.2-all-deps.jar":
			w.Header().Set("Content-Type", "application/java-archive")
			_, _ = w.Write(jarData)
		case "/releases/bad-jar":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.25.2",
				Assets: []githubAsset{
					{
						Name:               "google-java-format-1.25.2-all-deps.jar",
						BrowserDownloadURL: srv.URL + "/download/not-a-jar",
						Size:               32,
					},
				},
			})
		case "/download/not-a-jar":
			_, _ = w.Write([]byte("definitely not a zip or jar file"))
		case "/releases/downgrade":
			http.Redirect(w, r, "http://127.0.0.1/insecure", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	managedDir := t.TempDir()
	// Pre-populate an older version to verify FindLatestManagedJAR picks the newest.
	jarDir := ManagedJARDir(managedDir)
	if err := os.MkdirAll(jarDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jarDir, "google-java-format-1.19.2-all-deps.jar"), jarData, 0o644); err != nil {
		t.Fatal(err)
	}

	inst := &Installer{
		ManagedDir: managedDir,
		ReleaseURL: srv.URL + "/releases/latest",
		HTTPClient: NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
	}

	// 1. Successful atomic install with SHA-256 verification.
	installed, err := inst.InstallLatest(context.Background(), InstallOptions{ExpectedSHA256: jarSHA})
	if err != nil {
		t.Fatalf("InstallLatest failed: %v", err)
	}
	if installed.Version != "1.25.2" || installed.SHA256 != jarSHA {
		t.Fatalf("unexpected installed JAR: %+v", installed)
	}
	latest, ok := FindLatestManagedJAR(managedDir)
	if !ok || latest.Version != "1.25.2" {
		t.Fatalf("FindLatestManagedJAR = (%+v, %v), want 1.25.2", latest, ok)
	}

	// Verify no temporary files left behind.
	entries, err := os.ReadDir(jarDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file found: %s", e.Name())
		}
	}

	// 2. Reject SHA-256 mismatch and clean up temp file.
	if _, err := inst.InstallLatest(context.Background(), InstallOptions{ExpectedSHA256: strings.Repeat("0", 64)}); !errors.Is(err, ErrSHA256Mismatch) {
		t.Fatalf("expected ErrSHA256Mismatch, got %v", err)
	}

	// 3. Reject invalid non-ZIP/JAR payload.
	instBad := &Installer{
		ManagedDir: t.TempDir(),
		ReleaseURL: srv.URL + "/releases/bad-jar",
		HTTPClient: NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
	}
	if _, err := instBad.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInvalidJAR) {
		t.Fatalf("expected ErrInvalidJAR, got %v", err)
	}

	// 4. Reject non-HTTPS release URL.
	instHTTP := &Installer{
		ManagedDir: t.TempDir(),
		ReleaseURL: "http://api.github.com/repos/google/google-java-format/releases/latest",
		HTTPClient: NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
	}
	if _, err := instHTTP.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("expected ErrInsecureURL for http:// URL, got %v", err)
	}

	// 5. Reject HTTPS -> HTTP downgrade redirect.
	instDowngrade := &Installer{
		ManagedDir: t.TempDir(),
		ReleaseURL: srv.URL + "/releases/downgrade",
		HTTPClient: NewSecureHTTPClient(10*time.Second, srv.Client().Transport),
	}
	if _, err := instDowngrade.InstallLatest(context.Background(), InstallOptions{}); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("expected ErrInsecureURL for HTTPS->HTTP downgrade redirect, got %v", err)
	}
}
