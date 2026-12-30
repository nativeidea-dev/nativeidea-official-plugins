package config

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

func TestResolveHierarchyStopBubbling(t *testing.T) {
	files := map[string]string{
		"lombok.config": `
lombok.accessors.chain = true
lombok.log.fieldName = rootLogger
lombok.accessors.prefix += m_
`,
		"src/main/java/lombok.config": `
config.stopBubbling = true
lombok.accessors.fluent = true
lombok.accessors.prefix += f_
`,
		"src/main/java/com/acme/lombok.config": `
lombok.log.fieldName = auditLog
lombok.addLombokGeneratedAnnotation = true
`,
	}

	eff := ResolveHierarchy("src/main/java/com/acme/User.java", func(p string) (string, bool) {
		v, ok := files[p]
		return v, ok
	})

	// Because src/main/java/lombok.config has config.stopBubbling = true, root lombok.config must NOT be applied.
	if eff.AccessorsChain {
		t.Fatal("expected AccessorsChain=false because stopBubbling stopped before root lombok.config")
	}
	if !eff.AccessorsFluent {
		t.Fatal("expected AccessorsFluent=true from src/main/java/lombok.config")
	}
	if eff.LogFieldName != "auditLog" {
		t.Fatalf("LogFieldName = %q, want auditLog", eff.LogFieldName)
	}
	if !eff.AddLombokGeneratedAnnotation {
		t.Fatal("expected AddLombokGeneratedAnnotation=true")
	}
	if len(eff.AccessorsPrefix) != 1 || eff.AccessorsPrefix[0] != "f_" {
		t.Fatalf("AccessorsPrefix = %v, want [f_]", eff.AccessorsPrefix)
	}
	if len(eff.Sources) != 2 {
		t.Fatalf("Sources = %v, want 2 files", eff.Sources)
	}
}

func TestResolveHierarchyClearAndRemove(t *testing.T) {
	files := map[string]string{
		"lombok.config": `
lombok.accessors.chain = true
lombok.accessors.prefix += m_
lombok.accessors.prefix += f_
`,
		"sub/lombok.config": `
clear lombok.accessors.chain
lombok.accessors.prefix -= m_
`,
	}
	eff := ResolveHierarchy("sub/Foo.java", func(p string) (string, bool) {
		v, ok := files[p]
		return v, ok
	})
	if eff.AccessorsChain {
		t.Fatal("expected clear to reset AccessorsChain to false")
	}
	if len(eff.AccessorsPrefix) != 1 || eff.AccessorsPrefix[0] != "f_" {
		t.Fatalf("AccessorsPrefix = %v, want [f_]", eff.AccessorsPrefix)
	}
}

func TestValidateDiagnostics(t *testing.T) {
	text := `# Valid comment
config.stopBubbling = true
lombok.accessors.chain = yes
lombok.accessors.chian = true
lombok.log.fieldName = 123invalid
lombok.accessors.chain += true
broken line without equals
lombok.equalsAndHashCode.callSuper = call
`
	pf := Parse("lombok.config", text)
	diags := Validate(pf)

	codes := make(map[string]string)
	for _, d := range diags {
		codes[d.Code] = d.Message
	}
	if _, ok := codes[DiagCodeInvalidValue]; !ok {
		t.Fatalf("expected %s diagnostic, got %+v", DiagCodeInvalidValue, diags)
	}
	if msg, ok := codes[DiagCodeUnknownKey]; !ok || !strings.Contains(msg, "lombok.accessors.chain") {
		t.Fatalf("expected %s with suggestion for lombok.accessors.chain, got %q", DiagCodeUnknownKey, msg)
	}
	if _, ok := codes[DiagCodeInvalidOperator]; !ok {
		t.Fatalf("expected %s diagnostic, got %+v", DiagCodeInvalidOperator, diags)
	}
	if _, ok := codes[DiagCodeSyntax]; !ok {
		t.Fatalf("expected %s diagnostic, got %+v", DiagCodeSyntax, diags)
	}
	// Expect 5 errors/warnings total (yes, chian, 123invalid, +=, broken line).
	if len(diags) != 5 {
		t.Fatalf("got %d diagnostics, want 5: %+v", len(diags), diags)
	}
}

func TestCompletionAndHover(t *testing.T) {
	// Key completion
	compKey := Complete(pluginapi.CompletionProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 16,
		Text:   "lombok.accessors",
	})
	if len(compKey.Items) < 4 {
		t.Fatalf("expected >=4 accessor key completions, got %d", len(compKey.Items))
	}

	// Value completion
	compVal := Complete(pluginapi.CompletionProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 37,
		Text:   "lombok.equalsAndHashCode.callSuper = ",
	})
	if len(compVal.Items) != 3 {
		t.Fatalf("expected 3 callSuper completions (call, skip, warn), got %d", len(compVal.Items))
	}

	// Hover documentation
	eff := DefaultEffectiveConfig()
	eff.RawValues["lombok.accessors.chain"] = "true"
	hov := Hover(pluginapi.HoverProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 10,
		Text:   "lombok.accessors.chain = true",
	}, &eff)
	if !hov.Handled || !strings.Contains(hov.Markdown, "lombok.accessors.chain") || !strings.Contains(hov.Markdown, "return `this`") {
		t.Fatalf("unexpected hover response: %+v", hov)
	}
}

func TestConfigUTF16ColumnsListHoverAndPathTraversalRejection(t *testing.T) {
	// 1. UTF-16 columns with non-ASCII / emoji characters in key/value
	text := "lombok.log.fieldName = 😀bad\n"
	pf := Parse("lombok.config", text)
	diags := Validate(pf)
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got %+v", diags)
	}
	// `lombok.log.fieldName = ` is 23 ASCII chars; `😀bad` is 2 + 3 = 5 UTF-16 code units (7 UTF-8 bytes).
	if diags[0].Range.Start.Column != 23 || diags[0].Range.End.Column != 28 {
		t.Fatalf("expected UTF-16 range [23, 28], got [%d, %d]", diags[0].Range.Start.Column, diags[0].Range.End.Column)
	}

	// 2. Resolved list-key Hover after += and -=
	files := map[string]string{
		"lombok.config":     "lombok.accessors.prefix += m_\nlombok.accessors.prefix += f_\n",
		"sub/lombok.config": "lombok.accessors.prefix -= m_\nlombok.accessors.prefix += s_\n",
	}
	eff := ResolveHierarchy("sub/lombok.config", func(p string) (string, bool) {
		v, ok := files[p]
		return v, ok
	})
	hovList := Hover(pluginapi.HoverProviderRequest{
		Path:   "sub/lombok.config",
		Line:   0,
		Column: 10,
		Text:   files["sub/lombok.config"],
	}, &eff)
	if !hovList.Handled || !strings.Contains(hovList.Markdown, "**Effective value**: `f_`, `s_`") {
		t.Fatalf("expected resolved list [f_, s_] in hover effective value, got: %s", hovList.Markdown)
	}

	// 3. Reject out-of-workspace absolute paths and '..' traversal
	called := false
	loader := func(p string) (string, bool) {
		called = true
		return "lombok.accessors.chain = true\n", true
	}
	for _, bad := range []string{"/outside/Foo.java", "../escape/Foo.java", "C:\\outside\\Foo.java", ""} {
		got := ResolveHierarchy(bad, loader)
		if got.AccessorsChain {
			t.Fatalf("path %q must not inherit workspace config", bad)
		}
	}
	if called {
		t.Fatal("loader must not be invoked for rejected out-of-workspace paths")
	}
}
