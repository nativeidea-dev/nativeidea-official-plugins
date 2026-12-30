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
