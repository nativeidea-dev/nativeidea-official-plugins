package delombok

import (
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
