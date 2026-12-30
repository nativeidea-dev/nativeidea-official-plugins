package buildcheck

import (
	"path"
	"regexp"
	"strings"
)

// Status describes whether the workspace has Java build files and whether Lombok is declared.
type Status struct {
	HasBuildFile bool
	HasLombok    bool
	BuildFiles   []string
}

var (
	mavenGroupRe    = regexp.MustCompile(`<groupId>\s*org\.projectlombok\s*</groupId>`)
	mavenArtifactRe = regexp.MustCompile(`<artifactId>\s*lombok(?:-mapstruct-binding)?\s*</artifactId>`)
	gradleLombokRe  = regexp.MustCompile(`(?i)(org\.projectlombok\s*[:'"]\s*lombok|io\.freefair\.lombok|projectlombok\.lombok|libs\.[a-z0-9_.-]*lombok|group\s*[:=]\s*['"]org\.projectlombok['"][^)\n]*name\s*[:=]\s*['"]lombok['"]|name\s*[:=]\s*['"]lombok['"][^)\n]*group\s*[:=]\s*['"]org\.projectlombok['"])`)
	tomlLombokRe    = regexp.MustCompile(`(?i)(org\.projectlombok\s*:\s*lombok|group\s*=\s*["']org\.projectlombok["']|io\.freefair\.lombok)`)
)

// IsBuildFile reports whether relPath is a Maven or Gradle build descriptor.
func IsBuildFile(relPath string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	base := path.Base(norm)
	switch base {
	case "pom.xml", "build.gradle", "build.gradle.kts":
		return true
	case "libs.versions.toml":
		return true
	}
	return false
}

// Inspect analyzes a map of build file path -> file content and returns Lombok dependency status.
func Inspect(files map[string]string) Status {
	var st Status
	for p, content := range files {
		if !IsBuildFile(p) {
			continue
		}
		st.HasBuildFile = true
		st.BuildFiles = append(st.BuildFiles, p)
		if DeclaresLombok(p, content) {
			st.HasLombok = true
		}
	}
	return st
}

// DeclaresLombok reports whether a single Maven/Gradle/version-catalog file declares Project Lombok.
func DeclaresLombok(filePath, content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	base := strings.ToLower(path.Base(strings.ReplaceAll(filePath, "\\", "/")))
	switch base {
	case "pom.xml":
		cleaned := stripXMLComments(content)
		return mavenGroupRe.MatchString(cleaned) && mavenArtifactRe.MatchString(cleaned)
	case "build.gradle", "build.gradle.kts":
		cleaned := stripSlashComments(content)
		return gradleLombokRe.MatchString(cleaned)
	case "libs.versions.toml":
		cleaned := stripHashComments(content)
		return tomlLombokRe.MatchString(cleaned)
	default:
		return false
	}
}

func stripXMLComments(s string) string {
	var sb strings.Builder
	for {
		start := strings.Index(s, "<!--")
		if start < 0 {
			sb.WriteString(s)
			break
		}
		sb.WriteString(s[:start])
		end := strings.Index(s[start+4:], "-->")
		if end < 0 {
			break
		}
		s = s[start+4+end+3:]
	}
	return sb.String()
}

func stripSlashComments(s string) string {
	var sb strings.Builder
	n := len(s)
	i := 0
	for i < n {
		if s[i] == '/' && i+1 < n && s[i+1] == '/' {
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if s[i] == '/' && i+1 < n && s[i+1] == '*' {
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			}
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func stripHashComments(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
