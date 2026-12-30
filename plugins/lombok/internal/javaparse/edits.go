package javaparse

import (
	"slices"
	"sort"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/model"
)

// TextPatch describes a single byte-offset replacement in a source string.
type TextPatch struct {
	Start   int
	End     int
	NewText string
}

// ApplyPatches applies non-overlapping byte-span patches to src cleanly.
// Insertions (Start == End) at the same offset preserve their original slice order.
func ApplyPatches(src string, patches []TextPatch) string {
	if len(patches) == 0 {
		return src
	}
	type indexedPatch struct {
		idx int
		p   TextPatch
	}
	items := make([]indexedPatch, len(patches))
	for i, p := range patches {
		if p.Start < 0 {
			p.Start = 0
		}
		if p.End < p.Start {
			p.End = p.Start
		}
		if p.End > len(src) {
			p.End = len(src)
		}
		if p.Start > len(src) {
			p.Start = len(src)
		}
		items[i] = indexedPatch{idx: i, p: p}
	}
	// Sort descending by Start, then End, then reverse original order so earlier inserts appear first.
	sort.Slice(items, func(i, j int) bool {
		if items[i].p.Start != items[j].p.Start {
			return items[i].p.Start > items[j].p.Start
		}
		if items[i].p.End != items[j].p.End {
			return items[i].p.End > items[j].p.End
		}
		return items[i].idx > items[j].idx
	})
	out := src
	lastStart := len(src) + 1
	for _, it := range items {
		if it.p.End > lastStart {
			// Skip overlapping patch defensively.
			continue
		}
		out = out[:it.p.Start] + it.p.NewText + out[it.p.End:]
		lastStart = it.p.Start
	}
	return out
}

// UpdateImports adds missing imports and removes specified unused imports from src cleanly.
// It re-parses imports on src so it can be called as a clean final pass after structural edits.
func UpdateImports(src string, addFQNs []string, removeFQNs []string) string {
	eol := model.DetectLineEnding(src)
	jf := Parse("", src)

	existingExact := make(map[string]bool, len(jf.Imports))
	existingWildcard := make(map[string]bool)
	for _, imp := range jf.Imports {
		if imp.IsStatic {
			continue
		}
		existingExact[imp.Path] = true
		if imp.Wildcard {
			existingWildcard[strings.TrimSuffix(imp.Path, ".*")] = true
		}
	}

	removeSet := make(map[string]bool, len(removeFQNs))
	for _, r := range removeFQNs {
		if r != "" {
			removeSet[r] = true
		}
	}

	// Filter addFQNs: skip duplicates, java.lang.*, same package, or already covered by wildcard.
	var toAdd []string
	seenAdd := make(map[string]bool)
	for _, fqn := range addFQNs {
		fqn = strings.TrimSpace(fqn)
		if fqn == "" || seenAdd[fqn] || existingExact[fqn] {
			continue
		}
		dot := strings.LastIndex(fqn, ".")
		if dot < 0 {
			continue
		}
		pkg := fqn[:dot]
		if pkg == "java.lang" || (jf.Package != "" && pkg == jf.Package) {
			continue
		}
		if existingWildcard[pkg] {
			continue
		}
		seenAdd[fqn] = true
		toAdd = append(toAdd, fqn)
	}
	sort.Strings(toAdd)

	var patches []TextPatch

	// Remove unneeded imports.
	for _, imp := range jf.Imports {
		if imp.IsStatic {
			continue
		}
		if removeSet[imp.Path] {
			patches = append(patches, TextPatch{
				Start:   imp.Span.Start,
				End:     imp.Span.End,
				NewText: "",
			})
		}
	}

	// Insert new imports at the end of the import block, or after package declaration, or at top of file.
	if len(toAdd) > 0 {
		var ins strings.Builder
		for _, fqn := range toAdd {
			ins.WriteString("import ")
			ins.WriteString(fqn)
			ins.WriteString(";")
			ins.WriteString(eol)
		}

		if len(jf.Imports) > 0 {
			lastImp := jf.Imports[len(jf.Imports)-1]
			insOffset := lastImp.Span.End
			prefix := ""
			if insOffset > 0 && insOffset <= len(src) && src[insOffset-1] != '\n' {
				prefix = eol
			}
			patches = append(patches, TextPatch{
				Start:   insOffset,
				End:     insOffset,
				NewText: prefix + ins.String(),
			})
		} else if jf.PackageSpan.Valid() && jf.PackageSpan.End > 0 {
			insOffset := jf.PackageSpan.End
			for insOffset < len(src) && (src[insOffset] == ' ' || src[insOffset] == '\t') {
				insOffset++
			}
			if insOffset < len(src) && src[insOffset] == '\r' {
				insOffset++
			}
			if insOffset < len(src) && src[insOffset] == '\n' {
				insOffset++
			}
			patches = append(patches, TextPatch{
				Start:   insOffset,
				End:     insOffset,
				NewText: eol + ins.String(),
			})
		} else {
			patches = append(patches, TextPatch{
				Start:   0,
				End:     0,
				NewText: ins.String() + eol,
			})
		}
	}

	if len(patches) == 0 {
		return src
	}
	res := ApplyPatches(src, patches)
	return collapseExcessBlankLines(res, eol)
}

// PruneUnusedLombokImports removes lombok.* imports that are no longer referenced anywhere in src.
// It scans all non-comment, non-string tokens after the import block (including method/constructor/
// parameter annotations and method bodies such as val, var, @Cleanup, @SneakyThrows, @NonNull, etc.).
func PruneUnusedLombokImports(src string, candidates []string) string {
	jf := Parse("", src)
	if len(jf.Imports) == 0 {
		return src
	}

	bodyStart := jf.Imports[len(jf.Imports)-1].Span.End
	if bodyStart > len(src) {
		bodyStart = len(src)
	}
	bodyToks := tokenize(src[bodyStart:])
	usedIdents := make(map[string]bool, len(bodyToks))
	usedAnnoNames := make(map[string]bool)
	for i := 0; i < len(bodyToks); i++ {
		t := bodyToks[i]
		if t.kind == tokIdent {
			usedIdents[t.text] = true
		}
		if t.text == "@" && i+1 < len(bodyToks) && bodyToks[i+1].kind == tokIdent {
			usedAnnoNames[bodyToks[i+1].text] = true
		}
	}

	// Symbols belonging to each lombok wildcard package.
	wildcardUsed := func(pkg string) bool {
		switch pkg {
		case "lombok":
			for _, sym := range []string{
				"val", "var", "AccessLevel", "Generated",
				"Getter", "Setter", "Data", "Value", "ToString", "EqualsAndHashCode",
				"NoArgsConstructor", "AllArgsConstructor", "RequiredArgsConstructor",
				"Builder", "Singular", "NonNull", "With", "SneakyThrows", "Cleanup",
				"Synchronized", "CustomLog",
			} {
				if usedIdents[sym] || usedAnnoNames[sym] {
					return true
				}
			}
			return false
		case "lombok.experimental":
			for _, sym := range []string{
				"Accessors", "FieldDefaults", "NonFinal", "PackagePrivate",
				"UtilityClass", "Delegate", "SuperBuilder", "StandardException",
				"Helper", "ExtensionMethod", "Tolerate", "Wither", "Locked",
			} {
				if usedIdents[sym] || usedAnnoNames[sym] {
					return true
				}
			}
			return false
		case "lombok.extern.slf4j":
			return usedAnnoNames["Slf4j"] || usedAnnoNames["XSlf4j"]
		case "lombok.extern.log4j":
			return usedAnnoNames["Log4j2"] || usedAnnoNames["Log4j"]
		case "lombok.extern.java":
			return usedAnnoNames["Log"]
		case "lombok.extern.apachecommons":
			return usedAnnoNames["CommonsLog"]
		case "lombok.extern.jbosslog":
			return usedAnnoNames["JBossLog"]
		case "lombok.extern.flogger":
			return usedAnnoNames["Flogger"]
		case "lombok.extern.jackson":
			return usedAnnoNames["Jacksonized"]
		default:
			// Unknown lombok subpackage wildcard: be conservative and keep it if any identifier exists.
			return len(usedIdents) > 0
		}
	}

	var toRemove []string
	for _, imp := range jf.Imports {
		if imp.IsStatic || !strings.HasPrefix(imp.Path, "lombok.") {
			continue
		}
		if imp.Wildcard {
			pkg := strings.TrimSuffix(imp.Path, ".*")
			if !wildcardUsed(pkg) {
				toRemove = append(toRemove, imp.Path)
			}
			continue
		}
		if len(candidates) > 0 && !slices.Contains(candidates, imp.Path) {
			if imp.Path != "lombok.AccessLevel" {
				continue
			}
		}
		simple := imp.Path[strings.LastIndex(imp.Path, ".")+1:]
		if !usedIdents[simple] && !usedAnnoNames[simple] {
			toRemove = append(toRemove, imp.Path)
		}
	}
	if len(toRemove) == 0 {
		return src
	}
	return UpdateImports(src, nil, toRemove)
}

func collapseExcessBlankLines(s, eol string) string {
	triple := eol + eol + eol
	double := eol + eol
	for strings.Contains(s, triple) {
		s = strings.ReplaceAll(s, triple, double)
	}
	return s
}
