package buildcheck

import "testing"

func TestInspectBuildFiles(t *testing.T) {
	// Maven with lombok
	st := Inspect(map[string]string{
		"pom.xml": `<project><dependencies><dependency>
			<groupId>org.projectlombok</groupId>
			<artifactId>lombok</artifactId>
			<optional>true</optional>
		</dependency></dependencies></project>`,
	})
	if !st.HasBuildFile || !st.HasLombok {
		t.Fatalf("expected HasBuildFile=true HasLombok=true, got %+v", st)
	}

	// Maven with commented-out lombok should NOT count as present
	stCommented := Inspect(map[string]string{
		"pom.xml": `<project><dependencies>
			<!-- <dependency><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId></dependency> -->
		</dependencies></project>`,
	})
	if !stCommented.HasBuildFile || stCommented.HasLombok {
		t.Fatalf("expected commented lombok to be ignored, got %+v", stCommented)
	}

	// Gradle Kotlin DSL with freefair plugin
	stGradle := Inspect(map[string]string{
		"build.gradle.kts": `plugins { id("io.freefair.lombok") version "8.6" }`,
	})
	if !stGradle.HasBuildFile || !stGradle.HasLombok {
		t.Fatalf("expected gradle freefair plugin detected, got %+v", stGradle)
	}

	// Gradle version catalog
	stToml := Inspect(map[string]string{
		"gradle/libs.versions.toml": `[libraries]
lombok = { module = "org.projectlombok:lombok", version = "1.18.34" }`,
	})
	if !stToml.HasBuildFile || !stToml.HasLombok {
		t.Fatalf("expected version catalog lombok detected, got %+v", stToml)
	}

	// Gradle Groovy & Kotlin map notation
	stGradleMap := Inspect(map[string]string{
		"build.gradle": `dependencies {
			compileOnly group: 'org.projectlombok', name: 'lombok', version: '1.18.34'
		}`,
	})
	if !stGradleMap.HasBuildFile || !stGradleMap.HasLombok {
		t.Fatalf("expected gradle Groovy map notation detected, got %+v", stGradleMap)
	}
	stGradleKtsMap := Inspect(map[string]string{
		"build.gradle.kts": `dependencies {
			annotationProcessor(group = "org.projectlombok", name = "lombok")
		}`,
	})
	if !stGradleKtsMap.HasBuildFile || !stGradleKtsMap.HasLombok {
		t.Fatalf("expected gradle Kotlin map notation detected, got %+v", stGradleKtsMap)
	}

	// No build files at all
	stNone := Inspect(map[string]string{})
	if stNone.HasBuildFile || stNone.HasLombok {
		t.Fatalf("expected empty status, got %+v", stNone)
	}
}
