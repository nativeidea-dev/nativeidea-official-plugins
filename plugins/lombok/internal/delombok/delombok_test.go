package delombok

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

func defaultOpts() Options {
	return Options{
		Config:   config.DefaultEffectiveConfig(),
		Settings: model.DefaultSettings(),
	}
}

func TestDelombokDataWithStaticFinalAndAccessLevelNone(t *testing.T) {
	src := `package com.acme;

import java.util.List;
import lombok.AccessLevel;
import lombok.Data;
import lombok.Getter;

@Data
public class User {
    private static final String KIND = "USER";
    private final Long id;
    private String name;
    private boolean active;
    @Getter(AccessLevel.NONE)
    private String secret;
    private List<String> roles;
}
`
	res := DelombokFile(src, defaultOpts())
	if !res.Changed {
		t.Fatal("expected DelombokFile to report Changed=true")
	}
	wantContains := []string{
		"import java.util.Objects;",
		"public User(Long id)",
		"public Long getId()",
		"public String getName()",
		"public boolean isActive()",
		"public List<String> getRoles()",
		"public void setName(String name)",
		"public void setActive(boolean active)",
		"public void setSecret(String secret)",
		"public boolean equals(final Object o)",
		"protected boolean canEqual(final Object other)",
		"public int hashCode()",
		"public String toString()",
	}
	for _, w := range wantContains {
		if !strings.Contains(res.NewText, w) {
			t.Errorf("delomboked output missing %q:\n%s", w, res.NewText)
		}
	}
	wantAbsent := []string{
		"@Data",
		"import lombok.Data;",
		"import lombok.Getter;",
		"import lombok.AccessLevel;",
		"getKIND",
		"setId(",
		"getSecret(",
	}
	for _, w := range wantAbsent {
		if strings.Contains(res.NewText, w) {
			t.Errorf("delomboked output should not contain %q:\n%s", w, res.NewText)
		}
	}
}

func TestDelombokValueMakesClassAndFieldsFinal(t *testing.T) {
	src := `package com.acme;

import lombok.Value;

@Value
public class Money {
    String currency;
    long amount;
}
`
	res := DelombokFile(src, defaultOpts())
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"public final class Money",
		"private final String currency;",
		"private final long amount;",
		"public Money(String currency, long amount)",
		"public String getCurrency()",
		"public long getAmount()",
		"public boolean equals(final Object o)",
		"public int hashCode()",
		"public String toString()",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}
	for _, absent := range []string{"@Value", "setCurrency", "setAmount", "canEqual"} {
		if strings.Contains(res.NewText, absent) {
			t.Errorf("unexpected %q:\n%s", absent, res.NewText)
		}
	}
}

func TestDelombokBuilderWithDefaultAndToBuilder(t *testing.T) {
	src := `package com.acme;

import lombok.Builder;

@Builder(toBuilder = true)
public class Request {
    private String url;
    @Builder.Default
    private int timeoutMs = 5000;
}
`
	res := DelombokFile(src, defaultOpts())
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"public Request(String url, int timeoutMs)",
		"public static RequestBuilder builder()",
		"public RequestBuilder toBuilder()",
		"public static class RequestBuilder",
		"private int timeoutMs$value;",
		"private boolean timeoutMs$set;",
		"if (!this.timeoutMs$set)",
		"timeoutMs$value = 5000;",
		"public Request build()",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}
	if strings.Contains(res.NewText, "@Builder") {
		t.Errorf("unexpected @Builder remaining:\n%s", res.NewText)
	}
}

func TestDelombokLoggersAndConfig(t *testing.T) {
	src := `package com.acme;

import lombok.Setter;
import lombok.Getter;
import lombok.extern.slf4j.Slf4j;

@Slf4j
@Getter
@Setter
public class Service {
    private boolean enabled;
}
`
	cfg := config.DefaultEffectiveConfig()
	cfg.LogFieldName = "logger"
	cfg.AccessorsChain = true
	cfg.GetterNoIsPrefix = true
	cfg.AddLombokGeneratedAnnotation = true
	cfg.AddLombokGeneratedSet = true

	res := DelombokFile(src, Options{Config: cfg, Settings: model.DefaultSettings()})
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"import org.slf4j.Logger;",
		"import org.slf4j.LoggerFactory;",
		"import lombok.Generated;",
		"private static final Logger logger = LoggerFactory.getLogger(Service.class);",
		"@Generated",
		"public boolean getEnabled()",
		"public Service setEnabled(boolean enabled)",
		"return this;",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}
}

func TestDelombokLog4j2AndJULAndConstructors(t *testing.T) {
	src := `package com.acme;

import lombok.AllArgsConstructor;
import lombok.NoArgsConstructor;
import lombok.RequiredArgsConstructor;
import lombok.extern.log4j.Log4j2;

@Log4j2
@NoArgsConstructor(force = true)
@RequiredArgsConstructor(staticName = "of")
@AllArgsConstructor
public class Job {
    private final String id;
    private int retries;
}
`
	res := DelombokFile(src, defaultOpts())
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"import org.apache.logging.log4j.LogManager;",
		"import org.apache.logging.log4j.Logger;",
		"private static final Logger log = LogManager.getLogger(Job.class);",
		"public Job()",
		"this.id = null;",
		"private Job(String id)",
		"public static Job of(String id)",
		"public Job(String id, int retries)",
	} {
		if !strings.Contains(res.NewText, want) {
			t.Errorf("missing %q:\n%s", want, res.NewText)
		}
	}

	julSrc := `package com.acme;

import lombok.extern.java.Log;

@Log(topic = "custom.topic")
public class Audit {}
`
	julRes := DelombokFile(julSrc, defaultOpts())
	if !strings.Contains(julRes.NewText, `Logger.getLogger("custom.topic")`) ||
		!strings.Contains(julRes.NewText, "import java.util.logging.Logger;") {
		t.Fatalf("unexpected JUL delombok:\n%s", julRes.NewText)
	}
}

func TestDelombokSingleAnnotationScope(t *testing.T) {
	src := `package com.acme;

import lombok.Getter;
import lombok.Setter;

@Getter
@Setter
public class Pair {
    private String key;
}
`
	getterOffset := strings.Index(src, "@Getter") + 2
	res := DelombokAnnotationAtOffset(src, getterOffset, defaultOpts())
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	if !strings.Contains(res.NewText, "public String getKey()") {
		t.Fatalf("expected getKey generated:\n%s", res.NewText)
	}
	if strings.Contains(res.NewText, "@Getter") || strings.Contains(res.NewText, "import lombok.Getter;") {
		t.Fatalf("expected @Getter removed:\n%s", res.NewText)
	}
	if !strings.Contains(res.NewText, "@Setter") || strings.Contains(res.NewText, "setKey") {
		t.Fatalf("expected @Setter untouched:\n%s", res.NewText)
	}
}

func compileJavaIfJavacAvailable(t *testing.T, className, javaSrc string) {
	t.Helper()
	javac, err := exec.LookPath("javac")
	if err != nil {
		return
	}
	dir := t.TempDir()
	srcPath := filepath.Join(dir, className+".java")
	if err := os.WriteFile(srcPath, []byte(javaSrc), 0o600); err != nil {
		t.Fatalf("write java file: %v", err)
	}
	cmd := exec.Command(javac, "-d", dir, srcPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac failed for %s:\n%s\n--- source ---\n%s", className, string(out), javaSrc)
	}
}

func TestDelombokBoundedGenericsPrimitiveArraysAndValueBuilderDefaultCompiles(t *testing.T) {
	// 1. Bounded multi-param generics + chained setters + staticName + builder(toBuilder=true)
	genSrc := `import lombok.Builder;
import lombok.Data;
import lombok.RequiredArgsConstructor;

@Data
@Builder(toBuilder = true)
@RequiredArgsConstructor(staticName = "of")
public class Pair<K extends Comparable<K>, V> {
    private final K key;
    private V value;
}
`
	cfg := config.DefaultEffectiveConfig()
	cfg.AccessorsChain = true
	resGen := DelombokFile(genSrc, Options{Config: cfg, Settings: model.DefaultSettings()})
	if !resGen.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"public Pair<K, V> setValue(V value)",
		"final Pair<?, ?> other = (Pair<?, ?>) o;",
		"public static <K extends Comparable<K>, V> Pair<K, V> of(K key)",
		"public static <K extends Comparable<K>, V> PairBuilder<K, V> builder()",
		"public PairBuilder<K, V> toBuilder()",
		"public static class PairBuilder<K extends Comparable<K>, V>",
		"public PairBuilder<K, V> key(K key)",
		"public Pair<K, V> build()",
	} {
		if !strings.Contains(resGen.NewText, want) {
			t.Errorf("missing %q:\n%s", want, resGen.NewText)
		}
	}
	compileJavaIfJavacAvailable(t, "Pair", resGen.NewText)

	// 2. 1D primitive arrays vs reference & multi-D arrays + generic field initializer
	arrSrc := `import java.util.HashMap;
import java.util.Map;
import lombok.Data;

@Data
public class Payload {
    private byte[] raw;
    private int[] counts;
    private String[] tags;
    private int[][] matrix;
    private Map<String, Integer> scores = new HashMap<String, Integer>();
}
`
	resArr := DelombokFile(arrSrc, defaultOpts())
	if !resArr.Changed {
		t.Fatal("expected Changed=true")
	}
	for _, want := range []string{
		"java.util.Arrays.equals(this.getRaw(), other.getRaw())",
		"java.util.Arrays.equals(this.getCounts(), other.getCounts())",
		"java.util.Arrays.deepEquals(this.getTags(), other.getTags())",
		"java.util.Arrays.deepEquals(this.getMatrix(), other.getMatrix())",
		"java.util.Arrays.toString(this.getRaw())",
		"java.util.Arrays.deepToString(this.getTags())",
		"java.util.Arrays.hashCode(this.getRaw())",
		"java.util.Arrays.deepHashCode(this.getMatrix())",
		"public Map<String, Integer> getScores()",
	} {
		if !strings.Contains(resArr.NewText, want) {
			t.Errorf("missing %q:\n%s", want, resArr.NewText)
		}
	}
	if strings.Contains(resArr.NewText, "getInteger()") {
		t.Fatalf("generic comma bug leaked getInteger():\n%s", resArr.NewText)
	}
	compileJavaIfJavacAvailable(t, "Payload", resArr.NewText)

	// 3. @Value @Builder + @Builder.Default (must strip inline initializer on final field and compile!)
	valBuilderSrc := `import java.util.HashMap;
import java.util.Map;
import lombok.Builder;
import lombok.Value;

@Value
@Builder
public class Config {
    String host;
    @Builder.Default
    int port = 8080;
    @Builder.Default
    final Map<String, Integer> limits = new HashMap<String, Integer>();
}
`
	resVB := DelombokFile(valBuilderSrc, defaultOpts())
	if !resVB.Changed {
		t.Fatal("expected Changed=true")
	}
	if strings.Contains(resVB.NewText, "final int port = 8080;") {
		t.Fatalf("inline initializer on final @Builder.Default field was not stripped:\n%s", resVB.NewText)
	}
	if !strings.Contains(resVB.NewText, "public Config(String host, int port, Map<String, Integer> limits)") {
		t.Fatalf("final @Builder.Default field dropped from allArgsFields:\n%s", resVB.NewText)
	}
	compileJavaIfJavacAvailable(t, "Config", resVB.NewText)
}

func TestDelombokSingleAnnotationRespectsSiblingConstructorsAndFieldIndent(t *testing.T) {
	// Single-annotation Delombok of @Builder on @AllArgsConstructor @Builder must NOT emit duplicate constructor.
	src1 := `package com.acme;

import lombok.AllArgsConstructor;
import lombok.Builder;

@AllArgsConstructor
@Builder
public class Event {
    private String name;
}
`
	builderOff := strings.Index(src1, "@Builder") + 2
	res1 := DelombokAnnotationAtOffset(src1, builderOff, defaultOpts())
	if !res1.Changed {
		t.Fatal("expected Changed=true")
	}
	if strings.Contains(res1.NewText, "public Event(String name)") {
		t.Fatalf("single-annotation @Builder emitted duplicate constructor alongside @AllArgsConstructor:\n%s", res1.NewText)
	}

	// Single-annotation Delombok of @Data on @Data @NoArgsConstructor must NOT emit duplicate constructor.
	src2 := `package com.acme;

import lombok.Data;
import lombok.NoArgsConstructor;

@Data
@NoArgsConstructor
public class Item {
    private String name;
}
`
	dataOff := strings.Index(src2, "@Data") + 2
	res2 := DelombokAnnotationAtOffset(src2, dataOff, defaultOpts())
	if !res2.Changed {
		t.Fatal("expected Changed=true")
	}
	if strings.Contains(res2.NewText, "public Item()") {
		t.Fatalf("single-annotation @Data emitted duplicate 0-arg constructor alongside @NoArgsConstructor:\n%s", res2.NewText)
	}

	// Field-level Delombok inside indented nested class keeps closing brace aligned with cls.Indent.
	src3 := `package com.acme;

import lombok.Getter;

public class Outer {
    public static class Inner {
        @Getter
        private String id;
    }
}
`
	gOff := strings.Index(src3, "@Getter") + 2
	res3 := DelombokAnnotationAtOffset(src3, gOff, defaultOpts())
	if !res3.Changed || !strings.Contains(res3.NewText, "        public String getId()") || !strings.Contains(res3.NewText, "    }\n}") {
		t.Fatalf("field-level Delombok closing brace indentation misaligned:\n%s", res3.NewText)
	}
}
