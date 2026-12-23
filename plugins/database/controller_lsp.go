package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/sqlengine"
)

func (c *databaseController) registerLanguageProviders() error {
	if _, err := c.client.RegisterCompletionProvider(pluginapi.RegisterCompletionProviderRequest{
		ID:                "nativeidea.database.sql.completion",
		Languages:         []string{"sql"},
		TriggerCharacters: []string{"."},
	}, c.handleSQLCompletion); err != nil {
		return err
	}

	if _, err := c.client.RegisterHoverProvider(pluginapi.RegisterHoverProviderRequest{
		ID:        "nativeidea.database.sql.hover",
		Languages: []string{"sql"},
		Priority:  10,
	}, c.handleSQLHover); err != nil {
		return err
	}

	if _, err := c.client.RegisterFormattingProvider(pluginapi.RegisterFormattingProviderRequest{
		ID:        "nativeidea.database.sql.formatting",
		Languages: []string{"sql"},
		Priority:  10,
	}, c.handleSQLFormatting); err != nil {
		return err
	}

	if _, err := c.client.RegisterDefinitionProvider(pluginapi.RegisterDefinitionProviderRequest{
		ID:        "nativeidea.database.sql.definition",
		Languages: []string{"sql"},
		Priority:  10,
	}, c.handleSQLDefinition); err != nil {
		return err
	}

	return nil
}

func (c *databaseController) catalogAndEngineForPath(path string) (*model.SchemaCatalog, model.Engine, string) {
	dsID := c.resolveDataSourceForDoc("", path)
	c.mu.RLock()
	defer c.mu.RUnlock()
	engine := model.EnginePostgres
	for _, ds := range c.dataSources {
		if ds.ID == dsID {
			engine = ds.Engine
			break
		}
	}
	return c.catalogs[dsID], engine, dsID
}

func (c *databaseController) handleSQLCompletion(req pluginapi.CompletionProviderRequest) (pluginapi.CompletionProviderResponse, error) {
	cat, engine, _ := c.catalogAndEngineForPath(req.Path)
	offset := lineColToByteOffset(req.Text, req.Line, req.Column)
	rawItems := sqlengine.Complete(cat, engine, req.Text, offset)
	items := make([]pluginapi.CompletionItem, 0, len(rawItems))
	for i, it := range rawItems {
		items = append(items, pluginapi.CompletionItem{
			Label:         it.Label,
			Detail:        it.Detail,
			Documentation: it.Documentation,
			Kind:          mapCompletionKind(it.Kind),
			InsertText:    it.InsertText,
			SortText:      fmt.Sprintf("%04d_%s", 9999-it.Score, fmt.Sprintf("%04d", i)),
		})
	}
	return pluginapi.CompletionProviderResponse{Items: items}, nil
}

func (c *databaseController) handleSQLHover(req pluginapi.HoverProviderRequest) (pluginapi.HoverProviderResponse, error) {
	cat, engine, _ := c.catalogAndEngineForPath(req.Path)
	offset := lineColToByteOffset(req.Text, req.Line, req.Column)
	info, ok := sqlengine.Hover(cat, engine, req.Text, offset)
	if !ok || info == nil {
		return pluginapi.HoverProviderResponse{Handled: false}, nil
	}
	return pluginapi.HoverProviderResponse{
		Handled:  true,
		Markdown: info.Markdown,
	}, nil
}

func (c *databaseController) handleSQLFormatting(req pluginapi.FormattingProviderRequest) (pluginapi.FormattingProviderResponse, error) {
	_, engine, _ := c.catalogAndEngineForPath(req.Path)
	if req.Range != nil {
		startOff := lineColToByteOffset(req.Text, req.Range.Start.Line, req.Range.Start.Column)
		endOff := lineColToByteOffset(req.Text, req.Range.End.Line, req.Range.End.Column)
		if startOff > endOff {
			startOff, endOff = endOff, startOff
		}
		if startOff < 0 {
			startOff = 0
		}
		if endOff > len(req.Text) {
			endOff = len(req.Text)
		}
		sub := req.Text[startOff:endOff]
		formatted := sqlengine.FormatSQL(sub, engine)
		if formatted == sub {
			return pluginapi.FormattingProviderResponse{Handled: true}, nil
		}
		return pluginapi.FormattingProviderResponse{
			Handled: true,
			Edits: []pluginapi.LanguageTextEdit{
				{
					StartLine:   req.Range.Start.Line,
					StartColumn: req.Range.Start.Column,
					EndLine:     req.Range.End.Line,
					EndColumn:   req.Range.End.Column,
					NewText:     formatted,
				},
			},
		}, nil
	}

	formatted := sqlengine.FormatSQL(req.Text, engine)
	if formatted == req.Text {
		return pluginapi.FormattingProviderResponse{Handled: true}, nil
	}
	endLine, endCol := endLineColUTF16(req.Text)
	return pluginapi.FormattingProviderResponse{
		Handled: true,
		Edits: []pluginapi.LanguageTextEdit{
			{
				StartLine:   0,
				StartColumn: 0,
				EndLine:     endLine,
				EndColumn:   endCol,
				NewText:     formatted,
			},
		},
	}, nil
}

func (c *databaseController) handleSQLDefinition(req pluginapi.DefinitionProviderRequest) (pluginapi.DefinitionProviderResponse, error) {
	cat, _, dsID := c.catalogAndEngineForPath(req.Path)
	if cat == nil || dsID == "" {
		return pluginapi.DefinitionProviderResponse{Handled: false}, nil
	}
	offset := lineColToByteOffset(req.Text, req.Line, req.Column)
	schema, table, startOff, endOff := sqlTableIdentAtOffset(req.Text, offset)
	if table == "" {
		return pluginapi.DefinitionProviderResponse{Handled: false}, nil
	}
	tbl, resolvedSchema := cat.FindTable(schema, table)
	if tbl == nil {
		return pluginapi.DefinitionProviderResponse{Handled: false}, nil
	}

	startPos := byteOffsetToEditorPos(req.Text, startOff)
	endPos := byteOffsetToEditorPos(req.Text, endOff)
	srcRange := &pluginapi.EditorRange{Start: startPos, End: endPos}

	if !req.HoverOnly {
		tblName := tbl.Name
		c.runWithTrustCheck(dsID, func() {
			c.goAsync(func(ctx context.Context) {
				c.openTableDDL(ctx, dsID, resolvedSchema, tblName)
			})
		})
	}

	return pluginapi.DefinitionProviderResponse{
		Handled:     true,
		SourceRange: srcRange,
	}, nil
}

func mapCompletionKind(k sqlengine.CompletionKind) string {
	switch k {
	case sqlengine.CompletionSchema:
		return "module"
	case sqlengine.CompletionTable:
		return "struct"
	case sqlengine.CompletionColumn:
		return "field"
	case sqlengine.CompletionFunction:
		return "function"
	default:
		return "keyword"
	}
}

func sqlTableIdentAtOffset(text string, offset int) (schema, table string, start, end int) {
	n := len(text)
	if n == 0 {
		return "", "", 0, 0
	}
	if offset >= n {
		offset = n - 1
	}
	if offset < 0 {
		offset = 0
	}
	isIdent := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
	}
	if !isIdent(text[offset]) && offset > 0 && isIdent(text[offset-1]) {
		offset--
	}
	if !isIdent(text[offset]) {
		return "", "", 0, 0
	}
	start = offset
	for start > 0 && isIdent(text[start-1]) {
		start--
	}
	end = offset + 1
	for end < n && isIdent(text[end]) {
		end++
	}
	table = text[start:end]

	// Check for optional schema.table prefix.
	qPos := start
	if qPos > 0 && (text[qPos-1] == '"' || text[qPos-1] == '`') {
		qPos--
	}
	if qPos > 0 && text[qPos-1] == '.' {
		sEnd := qPos - 1
		if sEnd > 0 && (text[sEnd-1] == '"' || text[sEnd-1] == '`') {
			sEnd--
		}
		sStart := sEnd
		for sStart > 0 && isIdent(text[sStart-1]) {
			sStart--
		}
		schema = strings.TrimSpace(text[sStart:sEnd])
	}
	return schema, table, start, end
}

// lineColToByteOffset converts 0-based line and UTF-16 column to a UTF-8 byte offset in text.
func lineColToByteOffset(text string, line, col int) int {
	if line < 0 {
		return 0
	}
	currLine := 0
	i := 0
	n := len(text)
	for i < n && currLine < line {
		if text[i] == '\n' {
			currLine++
		}
		i++
	}
	if currLine < line {
		return n
	}
	// Advance col UTF-16 code units along the target line.
	utf16Units := 0
	for i < n && text[i] != '\n' && utf16Units < col {
		r, size := utf8.DecodeRuneInString(text[i:])
		utf16Units += utf16.RuneLen(r)
		i += size
	}
	return i
}

func byteOffsetToEditorPos(text string, offset int) pluginapi.EditorPosition {
	if offset < 0 {
		offset = 0
	}
	if offset > len(text) {
		offset = len(text)
	}
	line := 0
	lineStart := 0
	for i := 0; i < offset; i++ {
		if text[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	col := 0
	for _, r := range text[lineStart:offset] {
		col += utf16.RuneLen(r)
	}
	return pluginapi.EditorPosition{Line: line, Column: col}
}

func endLineColUTF16(text string) (int, int) {
	pos := byteOffsetToEditorPos(text, len(text))
	return pos.Line, pos.Column
}
