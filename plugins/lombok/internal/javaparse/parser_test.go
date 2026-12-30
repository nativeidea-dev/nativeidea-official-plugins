package javaparse

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

func TestParseComplexJavaFile(t *testing.T) {
	src := `package com.example.demo;

import java.util.List;
import java.util.Map;
import lombok.*;
import lombok.extern.slf4j.Slf4j;

/**
 * Class comment with @Data inside javadoc should be ignored.
 */
@Slf4j
@Data
@Builder(toBuilder = true)
public class Order<T extends Comparable<T>> extends BaseEntity {
    private static final String PREFIX = "ORD";
    private final Long id;
    @Builder.Default
    private Map<String, List<T>> items = Map.of();
    @Getter(AccessLevel.NONE)
    private boolean active;
    private String note = """
        @Setter
        class FakeInsideTextBlock {}
        """;

    public static class LineItem {
        private int qty;
    }

    public Order(Long id) {
        this.id = id;
    }

    public String getSummary() {
        return PREFIX + ":" + id;
    }
}
`
	jf := Parse("src/main/java/com/example/demo/Order.java", src)
	if jf.Package != "com.example.demo" {
		t.Fatalf("package = %q, want com.example.demo", jf.Package)
	}
	if len(jf.Imports) != 4 {
		t.Fatalf("imports = %d, want 4", len(jf.Imports))
	}
	if len(jf.Classes) != 1 {
		t.Fatalf("top-level classes = %d, want 1", len(jf.Classes))
	}
	if len(jf.AllClasses) != 2 {
		t.Fatalf("all classes = %d, want 2 (Order + LineItem)", len(jf.AllClasses))
	}
	order := jf.Classes[0]
	if order.Name != "Order" || order.TypeParams != "<T extends Comparable<T>>" || order.Extends != "BaseEntity" {
		t.Fatalf("order header = (%q, %q, %q)", order.Name, order.TypeParams, order.Extends)
	}
	if len(order.Annotations) != 3 {
		t.Fatalf("order annotations = %d, want 3", len(order.Annotations))
	}
	if order.Annotations[0].FQN != "lombok.extern.slf4j.Slf4j" {
		t.Fatalf("ann[0].FQN = %q, want lombok.extern.slf4j.Slf4j", order.Annotations[0].FQN)
	}
	if order.Annotations[1].FQN != "lombok.Data" {
		t.Fatalf("ann[1].FQN = %q, want lombok.Data", order.Annotations[1].FQN)
	}
	if v, ok := ParseBoolArg(order.Annotations[2], "toBuilder", false); !ok || !v {
		t.Fatalf("Builder toBuilder = (%v, %v), want (true, true)", v, ok)
	}
	if len(order.Fields) != 5 {
		t.Fatalf("order fields = %d, want 5", len(order.Fields))
	}
	if order.Fields[2].Type != "Map<String, List<T>>" || !order.Fields[2].HasInit {
		t.Fatalf("items field = (%q, init=%v)", order.Fields[2].Type, order.Fields[2].HasInit)
	}
	if len(order.Constructors) != 1 || len(order.Methods) != 1 {
		t.Fatalf("ctors=%d methods=%d, want 1, 1", len(order.Constructors), len(order.Methods))
	}
	if !FileUsesLombok(jf) {
		t.Fatal("expected FileUsesLombok == true")
	}
}

func TestLineIndexUTF16SurrogatePairs(t *testing.T) {
	// 😀 is 4 bytes in UTF-8 and 2 UTF-16 code units.
	src := "class A {\n  String s = \"😀hi\";\n}\n"
	li := model.NewLineIndex(src)
	hiIdx := strings.Index(src, "hi")
	pos := li.OffsetToPos(hiIdx)
	if pos.Line != 1 {
		t.Fatalf("line = %d, want 1", pos.Line)
	}
	// `  String s = "` is 14 ASCII chars + 2 UTF-16 units for 😀 = column 16.
	if pos.Column != 16 {
		t.Fatalf("column = %d, want 16", pos.Column)
	}
	back := li.PosToOffset(pos.Line, pos.Column)
	if back != hiIdx {
		t.Fatalf("PosToOffset roundtrip = %d, want %d", back, hiIdx)
	}
}

func TestUpdateAndPruneImports(t *testing.T) {
	src := `package com.acme;

import lombok.Data;
import lombok.Getter;

@Getter
public class Foo {
    private String name;
}
`
	res := UpdateImports(src, []string{"java.util.Objects", "lombok.Getter"}, nil)
	if strings.Count(res, "import lombok.Getter;") != 1 {
		t.Fatalf("duplicate import added:\n%s", res)
	}
	if !strings.Contains(res, "import java.util.Objects;") {
		t.Fatalf("missing Objects import:\n%s", res)
	}
	res = PruneUnusedLombokImports(res, []string{"lombok.Data", "lombok.Getter"})
	if strings.Contains(res, "import lombok.Data;") {
		t.Fatalf("unused lombok.Data was not pruned:\n%s", res)
	}
	if !strings.Contains(res, "import lombok.Getter;") {
		t.Fatalf("used lombok.Getter was wrongly pruned:\n%s", res)
	}
}

func TestParseFieldGenericCommasAndMultiVar(t *testing.T) {
	src := `package com.acme;

import java.util.HashMap;
import java.util.List;
import java.util.Map;

public class GenericInit {
    private Map<String, Integer> scores = new HashMap<String, Integer>();
    private Map<String, List<Map<Integer, String>>> nested = new HashMap<String, List<Map<Integer, String>>>();
    private int a = 1, b = 2;
    private boolean lt = x < y, gt = z > w;
}
`
	jf := Parse("GenericInit.java", src)
	if len(jf.Classes) != 1 {
		t.Fatalf("classes = %d, want 1", len(jf.Classes))
	}
	fields := jf.Classes[0].Fields
	if len(fields) != 6 {
		t.Fatalf("fields = %d (%+v), want 6 (scores, nested, a, b, lt, gt)", len(fields), fields)
	}
	if fields[0].Name != "scores" || fields[0].Initializer != "new HashMap<String, Integer>()" || fields[0].MultiDeclar {
		t.Fatalf("scores field wrong: %+v", fields[0])
	}
	if fields[1].Name != "nested" || fields[1].Initializer != "new HashMap<String, List<Map<Integer, String>>>()" {
		t.Fatalf("nested field wrong: %+v", fields[1])
	}
	if fields[2].Name != "a" || !fields[2].MultiDeclar || fields[3].Name != "b" || !fields[3].MultiDeclar {
		t.Fatalf("multi-var a/b wrong: %+v, %+v", fields[2], fields[3])
	}
	if fields[4].Name != "lt" || fields[4].Initializer != "x < y" || fields[5].Name != "gt" || fields[5].Initializer != "z > w" {
		t.Fatalf("comparison multi-var lt/gt wrong: %+v, %+v", fields[4], fields[5])
	}
}

func TestParseNonSealedAndFourQuoteTextBlockAndJacksonized(t *testing.T) {
	src := `package com.acme;

import lombok.Data;
import lombok.extern.jackson.*;

@Data
@Jacksonized
public non-sealed class Sub extends Base {
    private String quoted = """
        hello "world"
        """";
    private String afterTextBlock;
}
`
	jf := Parse("Sub.java", src)
	if len(jf.Classes) != 1 {
		t.Fatalf("classes = %d, want 1", len(jf.Classes))
	}
	cls := jf.Classes[0]
	if cls.Name != "Sub" || !cls.HasModifier("non-sealed") {
		t.Fatalf("expected non-sealed class Sub, got name=%q mods=%v", cls.Name, cls.Modifiers)
	}
	if FindLombokAnnotation(cls.Annotations, "Data") == nil {
		t.Fatalf("lost @Data annotation on non-sealed class: %+v", cls.Annotations)
	}
	jk := FindLombokAnnotation(cls.Annotations, "Jacksonized")
	if jk == nil || jk.FQN != "lombok.extern.jackson.Jacksonized" {
		t.Fatalf("expected Jacksonized FQN resolved, got %+v", jk)
	}
	if len(cls.Fields) != 2 || cls.Fields[0].Name != "quoted" || cls.Fields[1].Name != "afterTextBlock" {
		t.Fatalf("4-quote text block swallowed subsequent fields: %+v", cls.Fields)
	}
}

func TestPruneUnusedLombokImportsPreservesMethodAndBodyUsages(t *testing.T) {
	src := `package com.acme;

import lombok.*;
import lombok.SneakyThrows;
import lombok.NonNull;
import lombok.Cleanup;

public class UsesLombokInBodies {
    @SneakyThrows
    public void run(@NonNull String input) {
        val x = input.trim();
        @Cleanup var s = open();
    }
}
`
	out := PruneUnusedLombokImports(src, []string{"lombok.Data"})
	for _, want := range []string{
		"import lombok.*;",
		"import lombok.SneakyThrows;",
		"import lombok.NonNull;",
		"import lombok.Cleanup;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("still-used import %q was wrongly pruned:\n%s", want, out)
		}
	}

	// Now verify unused wildcard IS pruned when no Lombok symbols remain anywhere in body.
	cleanSrc := `package com.acme;

import lombok.*;

public class Plain {
    // @Data in comment must not keep import lombok.*
    private String note = "@Builder val var";
    private int x;
}
`
	pruned := PruneUnusedLombokImports(cleanSrc, []string{"lombok.Data"})
	if strings.Contains(pruned, "import lombok.*;") {
		t.Fatalf("expected unused import lombok.*; pruned:\n%s", pruned)
	}
}
