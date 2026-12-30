package codeaction

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/buildcheck"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/diagnostics"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

func rangeAtSubstring(src, substr string) pluginapi.EditorRange {
	idx := strings.Index(src, substr)
	if idx < 0 {
		return pluginapi.EditorRange{}
	}
	li := model.NewLineIndex(src)
	pos := li.OffsetToPos(idx + 1)
	return pluginapi.EditorRange{Start: pos, End: pos}
}

func defaultCtx() Context {
	return Context{
		Trusted:     true,
		Settings:    model.DefaultSettings(),
		Config:      config.DefaultEffectiveConfig(),
		BuildStatus: buildcheck.Status{HasBuildFile: true, HasLombok: true},
	}
}

func TestQuickFixJPADataEliminatesDiagnostic(t *testing.T) {
	src := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Data;

@Entity
@Data
public class Item {
    private Long id;
    private String title;
}
`
	resp := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "src/main/java/com/acme/Item.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src, "@Data"),
		Text:       src,
	}, defaultCtx())

	var fixed string
	for _, a := range resp.Actions {
		if a.ID == "lombok.fix.jpa-data-getter-setter" && a.Edit != nil {
			edits := a.Edit.Edits["src/main/java/com/acme/Item.java"]
			if len(edits) == 1 {
				fixed = edits[0].NewText
			}
		}
	}
	if fixed == "" {
		t.Fatalf("expected JPA @Data quick fix, got actions: %+v", resp.Actions)
	}
	if strings.Contains(fixed, "@Data") || !strings.Contains(fixed, "@Getter") || !strings.Contains(fixed, "@ToString(onlyExplicitlyIncluded = true)") {
		t.Fatalf("unexpected fixed text:\n%s", fixed)
	}
	jf := javaparse.Parse("src/main/java/com/acme/Item.java", fixed)
	remaining := diagnostics.AnalyzeJava(jf, diagnostics.Options{
		Settings:    model.DefaultSettings(),
		Config:      config.DefaultEffectiveConfig(),
		BuildStatus: buildcheck.Status{HasBuildFile: true, HasLombok: true},
	})
	if len(remaining) != 0 {
		t.Fatalf("expected 0 diagnostics after quick fix, got %+v", remaining)
	}
}

func TestQuickFixBuilderDefaultAndConstructors(t *testing.T) {
	src := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Builder;

@Entity
@Builder
public class Task {
    private String state = "PENDING";
}
`
	// Fix @Builder.Default on field
	respField := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "Task.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src, "state"),
		Text:       src,
	}, defaultCtx())
	var afterDefault string
	for _, a := range respField.Actions {
		if a.ID == "lombok.fix.add-builder-default" && a.Edit != nil {
			afterDefault = a.Edit.Edits["Task.java"][0].NewText
		}
	}
	if !strings.Contains(afterDefault, "@Builder.Default") {
		t.Fatalf("expected @Builder.Default quick fix:\n%s", afterDefault)
	}

	// Fix missing constructors on @Builder
	respBuilder := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "Task.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(afterDefault, "@Builder"),
		Text:       afterDefault,
	}, defaultCtx())
	var afterCtors string
	for _, a := range respBuilder.Actions {
		if a.ID == "lombok.fix.builder-add-constructors" && a.Edit != nil {
			afterCtors = a.Edit.Edits["Task.java"][0].NewText
		}
	}
	if !strings.Contains(afterCtors, "@NoArgsConstructor") || !strings.Contains(afterCtors, "@AllArgsConstructor") {
		t.Fatalf("expected both constructor annotations added:\n%s", afterCtors)
	}
}

func TestRestrictedModeBlocksDirectEdits(t *testing.T) {
	src := `package com.acme;
import lombok.Data;
@Data
public class Foo { private String a; }
`
	ctx := defaultCtx()
	ctx.Trusted = false

	resp := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "Foo.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src, "@Data"),
		Text:       src,
	}, ctx)
	if len(resp.Actions) == 0 {
		t.Fatal("expected code actions to be listed in restricted mode with command payload")
	}
	for _, a := range resp.Actions {
		if a.Edit != nil {
			t.Fatalf("action %s must not carry Edit in Restricted Mode", a.ID)
		}
		if a.CommandPayload != PayloadRestricted {
			t.Fatalf("action %s payload = %q, want %q", a.ID, a.CommandPayload, PayloadRestricted)
		}
	}
	execResp := Handle(pluginapi.CodeActionProviderRequest{
		Phase:          pluginapi.CodeActionPhaseExecute,
		CommandPayload: PayloadRestricted,
	}, ctx)
	if !strings.Contains(execResp.Message, "Restricted Mode") {
		t.Fatalf("expected Restricted Mode message, got %q", execResp.Message)
	}
}

func TestQuickFixesPreserveArgsDedupAndRespectNonFinalAndExplicitCtors(t *testing.T) {
	// 1. @Entity @Builder with explicit all-args ctor must ONLY add @NoArgsConstructor (no duplicate @AllArgsConstructor).
	src1 := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Builder;

@Entity
@Builder
public class ExplicitCtorEntity {
    private Long id;

    public ExplicitCtorEntity(Long id) {
        this.id = id;
    }
}
`
	resp1 := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "ExplicitCtorEntity.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src1, "@Builder"),
		Text:       src1,
	}, defaultCtx())
	var fixed1 string
	for _, a := range resp1.Actions {
		if a.ID == "lombok.fix.builder-add-constructors" && a.Edit != nil {
			fixed1 = a.Edit.Edits["ExplicitCtorEntity.java"][0].NewText
		}
	}
	if !strings.Contains(fixed1, "@NoArgsConstructor") || strings.Contains(fixed1, "@AllArgsConstructor") {
		t.Fatalf("expected only @NoArgsConstructor added, got:\n%s", fixed1)
	}

	// 2. @Value with @NonFinal @Setter on field and @Setter(AccessLevel.NONE) on class must NOT offer remove-@Setter.
	src2 := `package com.acme;

import lombok.AccessLevel;
import lombok.Setter;
import lombok.Value;
import lombok.experimental.NonFinal;

@Value
@Setter(AccessLevel.NONE)
public class ImmutableWithOverride {
    @NonFinal
    @Setter
    String mutableTag;
}
`
	resp2Field := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "ImmutableWithOverride.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src2, "@Setter\n"),
		Text:       src2,
	}, defaultCtx())
	for _, a := range resp2Field.Actions {
		if a.ID == "lombok.fix.remove-field-setter-on-value" {
			t.Fatalf("must not suggest removing @Setter on @NonFinal field")
		}
	}
	resp2Class := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "ImmutableWithOverride.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src2, "@Setter(AccessLevel.NONE)"),
		Text:       src2,
	}, defaultCtx())
	for _, a := range resp2Class.Actions {
		if a.ID == "lombok.fix.remove-setter-on-value" {
			t.Fatalf("must not suggest removing @Setter(AccessLevel.NONE)")
		}
	}

	// 3. @Entity @ToString(callSuper = true) preserves callSuper = true when adding onlyExplicitlyIncluded = true.
	src3 := `package com.acme;

import jakarta.persistence.Entity;
import lombok.ToString;

@Entity
@ToString(callSuper = true)
public class ChildEntity extends BaseEntity {
    private Long id;
}
`
	resp3 := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "ChildEntity.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src3, "@ToString"),
		Text:       src3,
	}, defaultCtx())
	var fixed3 string
	for _, a := range resp3.Actions {
		if a.ID == "lombok.fix.jpa-tostring-explicit" && a.Edit != nil {
			fixed3 = a.Edit.Edits["ChildEntity.java"][0].NewText
		}
	}
	if !strings.Contains(fixed3, "@ToString(callSuper = true, onlyExplicitlyIncluded = true)") {
		t.Fatalf("expected callSuper = true preserved, got:\n%s", fixed3)
	}

	// 4. @Entity @Data @Getter deduplicates @Getter when replacing @Data.
	src4 := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Data;
import lombok.Getter;

@Entity
@Getter
@Data
public class PartialEntity {
    private Long id;
}
`
	resp4 := Handle(pluginapi.CodeActionProviderRequest{
		Path:       "PartialEntity.java",
		LanguageID: "java",
		Range:      rangeAtSubstring(src4, "@Data"),
		Text:       src4,
	}, defaultCtx())
	var fixed4 string
	for _, a := range resp4.Actions {
		if a.ID == "lombok.fix.jpa-data-getter-setter" && a.Edit != nil {
			fixed4 = a.Edit.Edits["PartialEntity.java"][0].NewText
		}
	}
	if strings.Count(fixed4, "@Getter") != 1 {
		t.Fatalf("expected deduplicated @Getter, got:\n%s", fixed4)
	}
}
