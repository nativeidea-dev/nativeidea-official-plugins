package diagnostics

import (
	"testing"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/buildcheck"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/javaparse"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

func hasCode(diags []string, code string) bool {
	for _, c := range diags {
		if c == code {
			return true
		}
	}
	return false
}

func diagCodes(src string, build buildcheck.Status) []string {
	jf := javaparse.Parse("src/main/java/Demo.java", src)
	ds := AnalyzeJava(jf, Options{
		Settings:    model.DefaultSettings(),
		Config:      config.DefaultEffectiveConfig(),
		BuildStatus: build,
	})
	codes := make([]string, len(ds))
	for i, d := range ds {
		codes[i] = d.Code
	}
	return codes
}

func TestAnalyzeJPAPitfallsAndBuilderConstructors(t *testing.T) {
	src := `package com.acme;

import jakarta.persistence.Entity;
import lombok.Builder;
import lombok.Data;
import lombok.EqualsAndHashCode;
import lombok.ToString;

@Entity
@Data
@Builder
@EqualsAndHashCode
@ToString
public class OrderEntity {
    private Long id;
    private String status = "NEW";
}
`
	codes := diagCodes(src, buildcheck.Status{HasBuildFile: true, HasLombok: true})
	for _, want := range []string{
		CodeJPAData,
		CodeJPAEqualsAndHashCode,
		CodeJPAToString,
		CodeBuilderMissingDefault,
		CodeBuilderMissingConstructors,
	} {
		if !hasCode(codes, want) {
			t.Errorf("expected diagnostic %s, got %v", want, codes)
		}
	}
}

func TestAnalyzeValueConflictsRedundanciesAndMissingDependency(t *testing.T) {
	src := `package com.acme;

import lombok.Data;
import lombok.Setter;
import lombok.Value;
import lombok.extern.slf4j.Slf4j;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

@Value
@Data
@Setter
@Slf4j
public class Broken {
    private static final Logger log = LoggerFactory.getLogger(Broken.class);
    private String name;

    public String getName() {
        return name;
    }
}
`
	codes := diagCodes(src, buildcheck.Status{HasBuildFile: true, HasLombok: false})
	for _, want := range []string{
		CodeMissingDependency,
		CodeValueWithData,
		CodeValueWithSetter,
		CodeRedundantLogger,
		CodeRedundantGetter,
	} {
		if !hasCode(codes, want) {
			t.Errorf("expected diagnostic %s, got %v", want, codes)
		}
	}
}

func TestAnalyzeCleanJPAEntityHasZeroWarnings(t *testing.T) {
	src := `package com.acme;

import jakarta.persistence.Entity;
import lombok.AllArgsConstructor;
import lombok.Builder;
import lombok.EqualsAndHashCode;
import lombok.Getter;
import lombok.NoArgsConstructor;
import lombok.Setter;
import lombok.ToString;

@Entity
@Getter
@Setter
@Builder
@NoArgsConstructor
@AllArgsConstructor
@ToString(onlyExplicitlyIncluded = true)
@EqualsAndHashCode(onlyExplicitlyIncluded = true)
public class CleanEntity {
    @EqualsAndHashCode.Include
    @ToString.Include
    private Long id;

    @Builder.Default
    private String status = "OPEN";

    // Custom getter logic should not trigger redundant getter info
    public String getStatus() {
        return status == null ? "OPEN" : status.trim();
    }
}
`
	codes := diagCodes(src, buildcheck.Status{HasBuildFile: true, HasLombok: true})
	if len(codes) != 0 {
		t.Fatalf("expected 0 diagnostics on clean entity, got %v", codes)
	}
}
