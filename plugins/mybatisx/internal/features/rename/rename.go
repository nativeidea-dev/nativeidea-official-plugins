package rename

import (
	"strings"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
	xmlparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/xml"
)

// Rename computes augmented rename edits (Mode: "augment") so renaming a Java/Kotlin
// Mapper interface or method automatically updates matching XML namespace and statement IDs,
// and renaming an XML statement id updates the Java/Kotlin Mapper method.
func Rename(store *index.Store, req pluginapi.RenameProviderRequest) pluginapi.RenameProviderResponse {
	newName := strings.TrimSpace(req.NewName)
	if newName == "" || !store.Trusted() {
		return pluginapi.RenameProviderResponse{}
	}
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)

	if strings.HasSuffix(lower, ".xml") || req.LanguageID == "xml" {
		return renameFromXML(store, norm, req, newName)
	}
	if strings.HasSuffix(lower, ".java") || strings.HasSuffix(lower, ".kt") || req.LanguageID == "java" || req.LanguageID == "kotlin" {
		return renameFromJava(store, norm, req, newName)
	}
	return pluginapi.RenameProviderResponse{}
}

func renameFromJava(store *index.Store, normPath string, req pluginapi.RenameProviderRequest, newName string) pluginapi.RenameProviderResponse {
	jf := store.JavaFile(normPath)
	if req.Text != "" {
		jf = javaparser.Parse(normPath, req.Text)
	}
	if jf == nil {
		return pluginapi.RenameProviderResponse{}
	}

	edits := make(map[string][]pluginapi.LanguageTextEdit)
	for _, jt := range jf.Types {
		if !store.IsMapper(jt.FQN) {
			continue
		}
		// 1. Renaming Mapper interface -> update XML namespace="..." in all bound XMLs.
		if jt.NameRange.Contains(req.Line, req.Column) {
			newFQN := newName
			if jt.Package != "" {
				newFQN = jt.Package + "." + newName
			}
			for _, xm := range store.XMLsForNamespace(jt.FQN) {
				if xm.Namespace != "" {
					edits[xm.FilePath] = append(edits[xm.FilePath], pluginapi.LanguageTextEdit{
						StartLine:   xm.NamespaceRange.Start.Line,
						StartColumn: xm.NamespaceRange.Start.Column,
						EndLine:     xm.NamespaceRange.End.Line,
						EndColumn:   xm.NamespaceRange.End.Column,
						NewText:     newFQN,
					})
				}
			}
			if len(edits) > 0 {
				return pluginapi.RenameProviderResponse{
					Handled: true,
					Mode:    pluginapi.RenameModeAugment,
					Edits:   edits,
				}
			}
		}

		// 2. Renaming Mapper method -> update XML <select|insert|update|delete id="...">.
		for _, m := range jt.Methods {
			if m.NameRange.Contains(req.Line, req.Column) {
				for _, match := range store.StatementsForMethod(jt.FQN, m.Name) {
					edits[match.XML.FilePath] = append(edits[match.XML.FilePath], pluginapi.LanguageTextEdit{
						StartLine:   match.Stmt.IDRange.Start.Line,
						StartColumn: match.Stmt.IDRange.Start.Column,
						EndLine:     match.Stmt.IDRange.End.Line,
						EndColumn:   match.Stmt.IDRange.End.Column,
						NewText:     newName,
					})
				}
				if len(edits) > 0 {
					return pluginapi.RenameProviderResponse{
						Handled: true,
						Mode:    pluginapi.RenameModeAugment,
						Edits:   edits,
					}
				}
			}
		}
	}
	return pluginapi.RenameProviderResponse{}
}

func renameFromXML(store *index.Store, normPath string, req pluginapi.RenameProviderRequest, newName string) pluginapi.RenameProviderResponse {
	xm := store.XMLMapper(normPath)
	if req.Text != "" {
		xm = xmlparser.Parse(normPath, req.Text)
	}
	if xm == nil || !xm.IsMapper || xm.Namespace == "" {
		return pluginapi.RenameProviderResponse{}
	}

	edits := make(map[string][]pluginapi.LanguageTextEdit)
	for _, st := range xm.Statements {
		if st.ID != "" && st.IDRange.Contains(req.Line, req.Column) {
			mapper, method := store.MethodForStatement(xm.Namespace, st.ID)
			if mapper == nil || method == nil {
				continue
			}
			// Update XML statement id(s) and Java/Kotlin method name.
			for _, match := range store.StatementsForMethod(xm.Namespace, st.ID) {
				edits[match.XML.FilePath] = append(edits[match.XML.FilePath], pluginapi.LanguageTextEdit{
					StartLine:   match.Stmt.IDRange.Start.Line,
					StartColumn: match.Stmt.IDRange.Start.Column,
					EndLine:     match.Stmt.IDRange.End.Line,
					EndColumn:   match.Stmt.IDRange.End.Column,
					NewText:     newName,
				})
			}
			edits[mapper.FilePath] = append(edits[mapper.FilePath], pluginapi.LanguageTextEdit{
				StartLine:   method.NameRange.Start.Line,
				StartColumn: method.NameRange.Start.Column,
				EndLine:     method.NameRange.End.Line,
				EndColumn:   method.NameRange.End.Column,
				NewText:     newName,
			})
			return pluginapi.RenameProviderResponse{
				Handled: true,
				Mode:    pluginapi.RenameModeAugment,
				Edits:   edits,
			}
		}
	}
	return pluginapi.RenameProviderResponse{}
}
