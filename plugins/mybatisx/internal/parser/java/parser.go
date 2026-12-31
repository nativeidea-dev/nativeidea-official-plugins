package javaparser

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	javagrammar "github.com/odvcencio/gotreesitter/grammars/java"
	kotlingrammar "github.com/odvcencio/gotreesitter/grammars/kotlin"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
)

var (
	javaLangOnce         sync.Once
	javaLang             *gotreesitter.Language
	javaParserPoolOnce   sync.Once
	javaParserPool       *gotreesitter.ParserPool
	kotlinLangOnce       sync.Once
	kotlinLang           *gotreesitter.Language
	kotlinParserPoolOnce sync.Once
	kotlinParserPool     *gotreesitter.ParserPool
)

func getJavaLang() *gotreesitter.Language {
	javaLangOnce.Do(func() {
		javaLang = javagrammar.Language()
	})
	return javaLang
}

func getJavaParserPool() *gotreesitter.ParserPool {
	javaParserPoolOnce.Do(func() {
		javaParserPool = gotreesitter.NewParserPool(getJavaLang())
	})
	return javaParserPool
}

func getKotlinLang() *gotreesitter.Language {
	kotlinLangOnce.Do(func() {
		kotlinLang = kotlingrammar.Language()
	})
	return kotlinLang
}

func getKotlinParserPool() *gotreesitter.ParserPool {
	kotlinParserPoolOnce.Do(func() {
		kotlinParserPool = gotreesitter.NewParserPool(getKotlinLang())
	})
	return kotlinParserPool
}

// DrainPools releases cached gotreesitter arenas held in global pools so the Go GC
// can reclaim parse arena memory after bulk indexing or workspace reset.
func DrainPools() {
	gotreesitter.DrainArenaPools()
}

// BaseMapperBuiltins lists standard MyBatis-Plus 2 and MyBatis-Plus 3 BaseMapper methods
// that do not require an XML statement when inherited (or overridden via BaseMapper<T>).
var BaseMapperBuiltins = map[string]bool{
	"insert":              true,
	"insertAllColumn":     true,
	"insertOrUpdate":      true,
	"deleteById":          true,
	"deleteByIds":         true,
	"deleteByMap":         true,
	"delete":              true,
	"deleteBatchIds":      true,
	"updateById":          true,
	"updateAllColumnById": true,
	"update":              true,
	"selectById":          true,
	"selectByIds":         true,
	"selectBatchIds":      true,
	"selectByMap":         true,
	"selectOne":           true,
	"exists":              true,
	"selectCount":         true,
	"selectList":          true,
	"selectMaps":          true,
	"selectObjs":          true,
	"selectPage":          true,
	"selectMapsPage":      true,
}

// IsBaseMapperBuiltin reports whether methodName is a standard MyBatis-Plus 2/3 BaseMapper method.
func IsBaseMapperBuiltin(methodName string) bool {
	return BaseMapperBuiltins[methodName]
}

// Parse parses a Java or Kotlin source file using pure-Go gotreesitter.
func Parse(filePath, text string) *model.JavaFile {
	return parseSource(filePath, text, false, nil)
}

// ParseForIndex parses a Java or Kotlin source file into a compact representation
// suitable for long-lived workspace indexing: non-interface method lists, raw annotations,
// supertypes, and non-interface import maps are omitted, and all retained strings are
// detached/interned so no substring aliases pin raw source buffers.
func ParseForIndex(filePath, text string, intern *model.StringInterner) *model.JavaFile {
	return parseSource(filePath, text, true, intern)
}

func parseSource(filePath, text string, forIndex bool, intern *model.StringInterner) *model.JavaFile {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == ".kt" || ext == ".kts" {
		return parseKotlin(filePath, text, forIndex, intern)
	}
	return parseJava(filePath, text, forIndex, intern)
}

func containsSQLAnnotationToken(text string) bool {
	return strings.Contains(text, "@Select") ||
		strings.Contains(text, "@Update") ||
		strings.Contains(text, "@Delete") ||
		strings.Contains(text, "@Insert")
}

func parseJava(filePath, text string, forIndex bool, intern *model.StringInterner) *model.JavaFile {
	lang := getJavaLang()
	src := []byte(text)
	li := model.NewLineIndex(text)
	jf := &model.JavaFile{
		FilePath:         intern.Intern(filePath),
		Language:         "java",
		Imports:          make(map[string]string),
		ImportInsertLine: model.FindImportInsertLine(text),
		HasAnnotationSQL: containsSQLAnnotationToken(text),
	}

	tree, err := getJavaParserPool().Parse(src)
	if tree != nil {
		defer tree.Release()
	}
	if err != nil || tree == nil || tree.RootNode() == nil {
		if forIndex {
			jf.Imports = nil
		}
		return jf
	}
	root := tree.RootNode()

	// Pass 1: package and imports.
	for i := 0; i < root.ChildCount(); i++ {
		ch := root.Child(i)
		switch ch.Type(lang) {
		case "package_declaration":
			jf.Package = intern.Intern(extractJavaPackage(ch, lang, src))
		case "import_declaration":
			imp, wildcard := extractJavaImport(ch, lang, src)
			if wildcard && imp != "" {
				jf.WildcardImports = append(jf.WildcardImports, intern.Intern(imp))
			} else if imp != "" {
				if dot := strings.LastIndexByte(imp, '.'); dot >= 0 {
					jf.Imports[intern.Intern(imp[dot+1:])] = intern.Intern(imp)
				}
			}
		}
	}

	// Pass 2: type declarations (including top-level and nested types).
	var walkTypes func(n *gotreesitter.Node, enclosingFQN string)
	walkTypes = func(n *gotreesitter.Node, enclosingFQN string) {
		if n == nil {
			return
		}
		for i := 0; i < n.ChildCount(); i++ {
			ch := n.Child(i)
			typ := ch.Type(lang)
			switch typ {
			case "interface_declaration", "class_declaration", "record_declaration":
				jt := parseJavaType(ch, typ, jf, enclosingFQN, lang, src, li, forIndex, intern)
				if jt != nil {
					jf.Types = append(jf.Types, jt)
					if body := findChildOfType(ch, lang, "interface_body", "class_body", "record_body"); body != nil {
						walkTypes(body, jt.FQN)
					}
				}
			}
		}
	}
	walkTypes(root, "")

	if forIndex {
		compactJavaFileForIndex(jf)
	}
	return jf
}

func compactJavaFileForIndex(jf *model.JavaFile) {
	hasInterface := false
	for _, jt := range jf.Types {
		if jt.Kind == "interface" {
			hasInterface = true
		} else {
			jt.Imports = nil
			jt.WildcardImports = nil
		}
	}
	if !hasInterface {
		jf.Imports = nil
		jf.WildcardImports = nil
	} else if len(jf.Imports) == 0 {
		jf.Imports = nil
		for _, jt := range jf.Types {
			jt.Imports = nil
		}
	}
}

func parseJavaType(node *gotreesitter.Node, nodeKind string, jf *model.JavaFile, enclosingFQN string, lang *gotreesitter.Language, src []byte, li *model.LineIndex, forIndex bool, intern *model.StringInterner) *model.JavaType {
	nameNode := node.ChildByFieldName("name", lang)
	if nameNode == nil {
		nameNode = findChildOfType(node, lang, "identifier")
	}
	if nameNode == nil {
		return nil
	}
	name := intern.Intern(strings.TrimSpace(nameNode.Text(src)))
	if name == "" {
		return nil
	}

	kind := "class"
	switch nodeKind {
	case "interface_declaration":
		kind = "interface"
	case "record_declaration":
		kind = "record"
	}

	fqn := name
	if enclosingFQN != "" {
		fqn = intern.Intern(enclosingFQN + "." + name)
	} else if jf.Package != "" {
		fqn = intern.Intern(jf.Package + "." + name)
	}

	jt := &model.JavaType{
		FilePath:  jf.FilePath,
		Language:  "java",
		Package:   jf.Package,
		Name:      name,
		FQN:       fqn,
		Kind:      kind,
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}
	if !forIndex || kind == "interface" {
		jt.Imports = jf.Imports
		jt.WildcardImports = jf.WildcardImports
	}

	// Annotations & modifiers.
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns := parseJavaAnnotations(mods, lang, src, li, intern)
		applyTypeAnnotations(jt, anns, intern)
		if !forIndex {
			jt.Annotations = anns
		}
	}

	// Supertypes (extends / implements).
	var supertypes []model.SuperTypeRef
	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		switch ch.Type(lang) {
		case "extends_interfaces", "superclass", "super_interfaces":
			extractJavaSupertypes(ch, lang, src, jf, &supertypes, intern)
		}
	}
	classifyMyBatisPlusSupertypes(jt, supertypes, jf.Imports, jf.Package, intern)
	if !forIndex {
		jt.Supertypes = supertypes
	}

	// Record header parameters act as entity fields.
	if nodeKind == "record_declaration" {
		if fp := findChildOfType(node, lang, "formal_parameters"); fp != nil {
			params := parseJavaParams(fp, lang, src, li, jf, intern)
			for _, p := range params {
				jt.Fields = append(jt.Fields, model.JavaField{
					Name:       p.Name,
					TypeName:   p.TypeName,
					TypeSimple: p.TypeSimple,
					TypeFQN:    p.TypeFQN,
					Exist:      true,
					NameRange:  p.NameRange,
				})
			}
		}
	}

	// Body members: methods and fields.
	// In index mode, only interfaces (Mappers / IService) need method metadata; classes/records only need fields & injections.
	parseMethods := !forIndex || kind == "interface"
	body := findChildOfType(node, lang, "interface_body", "class_body")
	if body != nil {
		for i := 0; i < body.ChildCount(); i++ {
			member := body.Child(i)
			switch member.Type(lang) {
			case "method_declaration":
				if !parseMethods {
					continue
				}
				if m, ok := parseJavaMethod(member, lang, src, li, jf, forIndex, intern); ok {
					if m.HasAnnotationSQL {
						jf.HasAnnotationSQL = true
					}
					jt.Methods = append(jt.Methods, m)
				}
			case "field_declaration":
				fields, injections := parseJavaField(member, lang, src, li, jf, forIndex, intern)
				jt.Fields = append(jt.Fields, fields...)
				jt.Injections = append(jt.Injections, injections...)
			}
		}
	}

	return jt
}

func parseJavaMethod(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, forIndex bool, intern *model.StringInterner) (model.JavaMethod, bool) {
	nameNode := node.ChildByFieldName("name", lang)
	if nameNode == nil {
		nameNode = findChildOfType(node, lang, "identifier")
	}
	if nameNode == nil {
		return model.JavaMethod{}, false
	}
	m := model.JavaMethod{
		Name:      intern.Intern(strings.TrimSpace(nameNode.Text(src))),
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}

	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns := parseJavaAnnotations(mods, lang, src, li, intern)
		for i := 0; i < mods.ChildCount(); i++ {
			ch := mods.Child(i)
			ct := ch.Type(lang)
			if ct == "marker_annotation" || ct == "annotation" {
				continue
			}
			switch strings.TrimSpace(ch.Text(src)) {
			case "default":
				m.IsDefault = true
			case "static":
				m.IsStatic = true
			case "private":
				m.IsPrivate = true
			}
		}
		classifyMethodAnnotations(&m, anns)
		if !forIndex {
			m.Annotations = anns
		}
	}

	if retNode := node.ChildByFieldName("type", lang); retNode != nil {
		m.ReturnType = intern.Intern(strings.TrimSpace(retNode.Text(src)))
		m.ReturnInnerType = intern.Intern(extractInnerGenericType(m.ReturnType))
	}

	if bodyNode := node.ChildByFieldName("body", lang); bodyNode != nil {
		m.HasBody = true
	} else if findChildOfType(node, lang, "block") != nil {
		m.HasBody = true
	}

	if paramsNode := node.ChildByFieldName("parameters", lang); paramsNode != nil {
		m.Params = parseJavaParams(paramsNode, lang, src, li, jf, intern)
	} else if fp := findChildOfType(node, lang, "formal_parameters"); fp != nil {
		m.Params = parseJavaParams(fp, lang, src, li, jf, intern)
	}

	return m, m.Name != ""
}

func parseJavaParams(fp *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, intern *model.StringInterner) []model.JavaParam {
	var out []model.JavaParam
	for i := 0; i < fp.ChildCount(); i++ {
		ch := fp.Child(i)
		t := ch.Type(lang)
		if t != "formal_parameter" && t != "spread_parameter" {
			continue
		}
		var typeText string
		var nameNode *gotreesitter.Node
		if tn := ch.ChildByFieldName("type", lang); tn != nil {
			typeText = strings.TrimSpace(tn.Text(src))
		}
		if nn := ch.ChildByFieldName("name", lang); nn != nil {
			nameNode = nn
		} else {
			// Fallback for spread_parameter / unnamed fields: last identifier or variable_declarator.
			for j := ch.ChildCount() - 1; j >= 0; j-- {
				sub := ch.Child(j)
				if sub.Type(lang) == "variable_declarator" {
					if id := findChildOfType(sub, lang, "identifier"); id != nil {
						nameNode = id
						break
					}
				}
				if sub.Type(lang) == "identifier" {
					nameNode = sub
					break
				}
			}
		}
		if typeText == "" {
			for j := 0; j < ch.ChildCount(); j++ {
				sub := ch.Child(j)
				st := sub.Type(lang)
				if st == "type_identifier" || st == "generic_type" || st == "integral_type" ||
					st == "floating_point_type" || st == "boolean_type" || st == "array_type" ||
					st == "scoped_type_identifier" {
					typeText = strings.TrimSpace(sub.Text(src))
					break
				}
			}
		}
		if nameNode == nil {
			continue
		}
		typeText = intern.Intern(typeText)
		p := model.JavaParam{
			Name:        intern.Intern(strings.TrimSpace(nameNode.Text(src))),
			TypeName:    typeText,
			TypeSimple:  intern.Intern(simpleTypeName(typeText)),
			TypeFQN:     intern.Intern(ResolveTypeFQN(typeText, jf.Imports, jf.Package)),
			NameRange:   nodeRange(nameNode, li),
			ParamRange:  nodeRange(ch, li),
			StartOffset: int(ch.StartByte()),
		}
		if mods := findChildOfType(ch, lang, "modifiers"); mods != nil {
			for _, ann := range parseJavaAnnotations(mods, lang, src, li, intern) {
				if ann.Name == "Param" {
					p.HasParamAnnotation = true
					if v := ann.Value; v != "" {
						p.ParamAlias = intern.Intern(v)
					} else if v := ann.Params["value"]; v != "" {
						p.ParamAlias = intern.Intern(v)
					}
				}
			}
		}
		out = append(out, p)
	}
	return out
}

func parseJavaField(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, forIndex bool, intern *model.StringInterner) ([]model.JavaField, []model.InjectionPoint) {
	var anns []model.JavaAnnotation
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns = parseJavaAnnotations(mods, lang, src, li, intern)
	}
	typeText := ""
	if tn := node.ChildByFieldName("type", lang); tn != nil {
		typeText = intern.Intern(strings.TrimSpace(tn.Text(src)))
	}
	simple := intern.Intern(simpleTypeName(typeText))
	fqn := intern.Intern(ResolveTypeFQN(typeText, jf.Imports, jf.Package))

	var fields []model.JavaField
	var injections []model.InjectionPoint

	injAnno := ""
	colName := ""
	exist := true
	isID := false
	for _, a := range anns {
		switch a.Name {
		case "Autowired", "Resource", "Inject":
			injAnno = a.Name
		case "TableId":
			isID = true
			if a.Value != "" {
				colName = intern.Intern(a.Value)
			} else if v := a.Params["value"]; v != "" {
				colName = intern.Intern(v)
			}
		case "TableField":
			if a.Value != "" {
				colName = intern.Intern(a.Value)
			} else if v := a.Params["value"]; v != "" {
				colName = intern.Intern(v)
			}
			if strings.EqualFold(a.Params["exist"], "false") {
				exist = false
			}
		}
	}

	var storedAnns []model.JavaAnnotation
	if !forIndex {
		storedAnns = anns
	}

	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		if ch.Type(lang) != "variable_declarator" {
			continue
		}
		nameNode := ch.ChildByFieldName("name", lang)
		if nameNode == nil {
			nameNode = findChildOfType(ch, lang, "identifier")
		}
		if nameNode == nil {
			continue
		}
		fname := intern.Intern(strings.TrimSpace(nameNode.Text(src)))
		nr := nodeRange(nameNode, li)
		fields = append(fields, model.JavaField{
			Name:        fname,
			TypeName:    typeText,
			TypeSimple:  simple,
			TypeFQN:     fqn,
			ColumnName:  colName,
			Exist:       exist,
			IsTableID:   isID,
			NameRange:   nr,
			Annotations: storedAnns,
		})
		if injAnno != "" && simple != "" {
			injections = append(injections, model.InjectionPoint{
				FieldName:    fname,
				FieldType:    simple,
				FieldTypeFQN: fqn,
				Annotation:   injAnno,
				Line:         nr.Start.Line,
				Range:        nr,
			})
		}
	}
	return fields, injections
}

func parseJavaAnnotations(mods *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, intern *model.StringInterner) []model.JavaAnnotation {
	var out []model.JavaAnnotation
	for i := 0; i < mods.ChildCount(); i++ {
		ch := mods.Child(i)
		t := ch.Type(lang)
		if t != "marker_annotation" && t != "annotation" {
			continue
		}
		raw := strings.TrimSpace(ch.Text(src))
		ann := parseAnnotationText(raw, nodeRange(ch, li), intern)
		if ann.Name != "" {
			out = append(out, ann)
		}
	}
	return out
}

func extractJavaSupertypes(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, jf *model.JavaFile, out *[]model.SuperTypeRef, intern *model.StringInterner) {
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "generic_type", "type_identifier", "scoped_type_identifier":
			ref := parseSuperTypeText(strings.TrimSpace(n.Text(src)), jf, intern)
			if ref.Name != "" {
				*out = append(*out, ref)
			}
			return
		}
		for i := 0; i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(node)
}

func extractJavaPackage(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	raw := strings.TrimSpace(node.Text(src))
	raw = strings.TrimPrefix(raw, "package")
	raw = strings.TrimSuffix(raw, ";")
	return strings.TrimSpace(raw)
}

func extractJavaImport(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (string, bool) {
	raw := strings.TrimSpace(node.Text(src))
	raw = strings.TrimPrefix(raw, "import")
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "static ") {
		return "", false
	}
	raw = strings.TrimSuffix(raw, ";")
	raw = strings.TrimSpace(raw)
	if strings.HasSuffix(raw, ".*") {
		return strings.TrimSuffix(raw, ".*"), true
	}
	return raw, false
}

// --- Kotlin Parser ---

func parseKotlin(filePath, text string, forIndex bool, intern *model.StringInterner) *model.JavaFile {
	lang := getKotlinLang()
	src := []byte(text)
	li := model.NewLineIndex(text)
	jf := &model.JavaFile{
		FilePath:         intern.Intern(filePath),
		Language:         "kotlin",
		Imports:          make(map[string]string),
		ImportInsertLine: model.FindImportInsertLine(text),
		HasAnnotationSQL: containsSQLAnnotationToken(text),
	}

	tree, err := getKotlinParserPool().Parse(src)
	if tree != nil {
		defer tree.Release()
	}
	if err != nil || tree == nil || tree.RootNode() == nil {
		if forIndex {
			jf.Imports = nil
		}
		return jf
	}
	root := tree.RootNode()

	var walkTop func(n *gotreesitter.Node)
	walkTop = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		for i := 0; i < n.ChildCount(); i++ {
			ch := n.Child(i)
			switch ch.Type(lang) {
			case "package_header":
				raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Text(src)), "package"))
				raw = strings.TrimSuffix(raw, ";")
				jf.Package = intern.Intern(strings.TrimSpace(raw))
			case "import_list":
				walkTop(ch)
			case "import_header":
				raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Text(src)), "import"))
				raw = strings.TrimSuffix(raw, ";")
				if asIdx := strings.Index(raw, " as "); asIdx > 0 {
					target := strings.TrimSpace(raw[:asIdx])
					alias := strings.TrimSpace(raw[asIdx+4:])
					if alias != "" && target != "" {
						jf.Imports[intern.Intern(alias)] = intern.Intern(target)
					}
				} else if strings.HasSuffix(raw, ".*") {
					jf.WildcardImports = append(jf.WildcardImports, intern.Intern(strings.TrimSuffix(raw, ".*")))
				} else if dot := strings.LastIndexByte(raw, '.'); dot >= 0 {
					jf.Imports[intern.Intern(raw[dot+1:])] = intern.Intern(raw)
				}
			case "class_declaration", "object_declaration":
				if jt := parseKotlinType(ch, jf, "", lang, src, li, forIndex, intern); jt != nil {
					jf.Types = append(jf.Types, jt)
				}
			}
		}
	}
	walkTop(root)
	if forIndex {
		compactJavaFileForIndex(jf)
	}
	return jf
}

func parseKotlinType(node *gotreesitter.Node, jf *model.JavaFile, enclosingFQN string, lang *gotreesitter.Language, src []byte, li *model.LineIndex, forIndex bool, intern *model.StringInterner) *model.JavaType {
	nameNode := findChildOfType(node, lang, "type_identifier", "simple_identifier")
	if nameNode == nil {
		return nil
	}
	name := intern.Intern(strings.TrimSpace(nameNode.Text(src)))
	if name == "" {
		return nil
	}

	kind := "class"
	if node.Type(lang) == "object_declaration" {
		kind = "object"
	} else {
		// Check direct non-modifier AST children before nameNode for the "interface" keyword.
		for i := 0; i < node.ChildCount(); i++ {
			ch := node.Child(i)
			if ch == nameNode {
				break
			}
			ct := ch.Type(lang)
			if ct == "modifiers" || ct == "annotation" {
				continue
			}
			if strings.TrimSpace(ch.Text(src)) == "interface" {
				kind = "interface"
				break
			}
		}
	}

	fqn := name
	if enclosingFQN != "" {
		fqn = intern.Intern(enclosingFQN + "." + name)
	} else if jf.Package != "" {
		fqn = intern.Intern(jf.Package + "." + name)
	}

	jt := &model.JavaType{
		FilePath:  jf.FilePath,
		Language:  "kotlin",
		Package:   jf.Package,
		Name:      name,
		FQN:       fqn,
		Kind:      kind,
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}
	if !forIndex || kind == "interface" {
		jt.Imports = jf.Imports
		jt.WildcardImports = jf.WildcardImports
	}

	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns := parseKotlinAnnotations(mods, lang, src, li, intern)
		applyTypeAnnotations(jt, anns, intern)
		if !forIndex {
			jt.Annotations = anns
		}
	}

	// Supertypes (delegation_specifier).
	var supertypes []model.SuperTypeRef
	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		if ch.Type(lang) == "delegation_specifier" || ch.Type(lang) == "delegation_specifiers" {
			extractKotlinSupertypes(ch, lang, src, jf, &supertypes, intern)
		}
	}
	classifyMyBatisPlusSupertypes(jt, supertypes, jf.Imports, jf.Package, intern)
	if !forIndex {
		jt.Supertypes = supertypes
	}

	// Primary constructor properties (val/var in Kotlin data classes).
	if pc := findChildOfType(node, lang, "primary_constructor"); pc != nil {
		for i := 0; i < pc.ChildCount(); i++ {
			cp := pc.Child(i)
			if cp.Type(lang) == "class_parameter" {
				if f, ok := parseKotlinClassParam(cp, lang, src, li, jf, forIndex, intern); ok {
					jt.Fields = append(jt.Fields, f)
				}
			}
		}
	}

	parseMethods := !forIndex || kind == "interface"
	if body := findChildOfType(node, lang, "class_body"); body != nil {
		for i := 0; i < body.ChildCount(); i++ {
			member := body.Child(i)
			switch member.Type(lang) {
			case "function_declaration":
				if !parseMethods {
					continue
				}
				if m, ok := parseKotlinFunction(member, lang, src, li, jf, forIndex, intern); ok {
					if m.HasAnnotationSQL {
						jf.HasAnnotationSQL = true
					}
					jt.Methods = append(jt.Methods, m)
				}
			case "property_declaration":
				if f, inj, ok := parseKotlinProperty(member, lang, src, li, jf, forIndex, intern); ok {
					jt.Fields = append(jt.Fields, f)
					if inj != nil {
						jt.Injections = append(jt.Injections, *inj)
					}
				}
			}
		}
	}

	return jt
}

func parseKotlinAnnotations(mods *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, intern *model.StringInterner) []model.JavaAnnotation {
	var out []model.JavaAnnotation
	for i := 0; i < mods.ChildCount(); i++ {
		ch := mods.Child(i)
		if ch.Type(lang) != "annotation" {
			continue
		}
		ann := parseAnnotationText(strings.TrimSpace(ch.Text(src)), nodeRange(ch, li), intern)
		if ann.Name != "" {
			out = append(out, ann)
		}
	}
	return out
}

func extractKotlinSupertypes(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, jf *model.JavaFile, out *[]model.SuperTypeRef, intern *model.StringInterner) {
	if node.Type(lang) == "delegation_specifier" {
		raw := strings.TrimSpace(node.Text(src))
		// Strip trailing constructor call "()" if present.
		if paren := strings.IndexByte(raw, '('); paren > 0 {
			raw = strings.TrimSpace(raw[:paren])
		}
		ref := parseSuperTypeText(raw, jf, intern)
		if ref.Name != "" {
			*out = append(*out, ref)
		}
		return
	}
	for i := 0; i < node.ChildCount(); i++ {
		extractKotlinSupertypes(node.Child(i), lang, src, jf, out, intern)
	}
}

func parseKotlinClassParam(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, forIndex bool, intern *model.StringInterner) (model.JavaField, bool) {
	nameNode := findChildOfType(node, lang, "simple_identifier")
	if nameNode == nil {
		return model.JavaField{}, false
	}
	typeNode := findChildOfType(node, lang, "user_type", "nullable_type")
	typeText := ""
	if typeNode != nil {
		typeText = intern.Intern(strings.TrimSuffix(strings.TrimSpace(typeNode.Text(src)), "?"))
	}
	simple := intern.Intern(simpleTypeName(typeText))
	f := model.JavaField{
		Name:       intern.Intern(strings.TrimSpace(nameNode.Text(src))),
		TypeName:   typeText,
		TypeSimple: simple,
		TypeFQN:    intern.Intern(ResolveTypeFQN(typeText, jf.Imports, jf.Package)),
		Exist:      true,
		NameRange:  nodeRange(nameNode, li),
	}
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns := parseKotlinAnnotations(mods, lang, src, li, intern)
		if !forIndex {
			f.Annotations = anns
		}
		for _, a := range anns {
			if a.Name == "TableId" {
				f.IsTableID = true
				f.ColumnName = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
			} else if a.Name == "TableField" {
				f.ColumnName = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
				if strings.EqualFold(a.Params["exist"], "false") {
					f.Exist = false
				}
			}
		}
	}
	return f, f.Name != ""
}

func parseKotlinProperty(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, forIndex bool, intern *model.StringInterner) (model.JavaField, *model.InjectionPoint, bool) {
	var anns []model.JavaAnnotation
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns = parseKotlinAnnotations(mods, lang, src, li, intern)
	}
	vd := findChildOfType(node, lang, "variable_declaration")
	if vd == nil {
		return model.JavaField{}, nil, false
	}
	nameNode := findChildOfType(vd, lang, "simple_identifier")
	if nameNode == nil {
		return model.JavaField{}, nil, false
	}
	typeNode := findChildOfType(vd, lang, "user_type", "nullable_type")
	typeText := ""
	if typeNode != nil {
		typeText = intern.Intern(strings.TrimSuffix(strings.TrimSpace(typeNode.Text(src)), "?"))
	}
	simple := intern.Intern(simpleTypeName(typeText))
	fqn := intern.Intern(ResolveTypeFQN(typeText, jf.Imports, jf.Package))
	nr := nodeRange(nameNode, li)

	f := model.JavaField{
		Name:       intern.Intern(strings.TrimSpace(nameNode.Text(src))),
		TypeName:   typeText,
		TypeSimple: simple,
		TypeFQN:    fqn,
		Exist:      true,
		NameRange:  nr,
	}
	if !forIndex {
		f.Annotations = anns
	}
	var inj *model.InjectionPoint
	for _, a := range anns {
		switch a.Name {
		case "Autowired", "Resource", "Inject":
			inj = &model.InjectionPoint{
				FieldName:    f.Name,
				FieldType:    simple,
				FieldTypeFQN: fqn,
				Annotation:   a.Name,
				Line:         nr.Start.Line,
				Range:        nr,
			}
		case "TableId":
			f.IsTableID = true
			f.ColumnName = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
		case "TableField":
			f.ColumnName = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
			if strings.EqualFold(a.Params["exist"], "false") {
				f.Exist = false
			}
		}
	}
	return f, inj, f.Name != ""
}

func parseKotlinFunction(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile, forIndex bool, intern *model.StringInterner) (model.JavaMethod, bool) {
	nameNode := findChildOfType(node, lang, "simple_identifier")
	if nameNode == nil {
		return model.JavaMethod{}, false
	}
	m := model.JavaMethod{
		Name:      intern.Intern(strings.TrimSpace(nameNode.Text(src))),
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns := parseKotlinAnnotations(mods, lang, src, li, intern)
		for i := 0; i < mods.ChildCount(); i++ {
			ch := mods.Child(i)
			if ch.Type(lang) == "annotation" {
				continue
			}
			if strings.TrimSpace(ch.Text(src)) == "private" {
				m.IsPrivate = true
			}
		}
		classifyMethodAnnotations(&m, anns)
		if !forIndex {
			m.Annotations = anns
		}
	}
	if findChildOfType(node, lang, "function_body") != nil {
		m.HasBody = true
	}
	// Return type is the user_type/nullable_type child directly on function_declaration after parameters.
	if ret := findChildOfType(node, lang, "user_type", "nullable_type"); ret != nil {
		m.ReturnType = intern.Intern(strings.TrimSuffix(strings.TrimSpace(ret.Text(src)), "?"))
		m.ReturnInnerType = intern.Intern(extractInnerGenericType(m.ReturnType))
	}
	if vp := findChildOfType(node, lang, "function_value_parameters"); vp != nil {
		for i := 0; i < vp.ChildCount(); i++ {
			ch := vp.Child(i)
			if ch.Type(lang) != "parameter" && ch.Type(lang) != "function_value_parameter" {
				continue
			}
			// In Kotlin tree-sitter, function_value_parameter may wrap parameter + parameter_modifiers.
			paramNode := ch
			if inner := findChildOfType(ch, lang, "parameter"); inner != nil {
				paramNode = inner
			}
			pn := findChildOfType(paramNode, lang, "simple_identifier")
			if pn == nil {
				continue
			}
			pt := findChildOfType(paramNode, lang, "user_type", "nullable_type")
			typeText := ""
			if pt != nil {
				typeText = intern.Intern(strings.TrimSuffix(strings.TrimSpace(pt.Text(src)), "?"))
			}
			p := model.JavaParam{
				Name:        intern.Intern(strings.TrimSpace(pn.Text(src))),
				TypeName:    typeText,
				TypeSimple:  intern.Intern(simpleTypeName(typeText)),
				TypeFQN:     intern.Intern(ResolveTypeFQN(typeText, jf.Imports, jf.Package)),
				NameRange:   nodeRange(pn, li),
				ParamRange:  nodeRange(ch, li),
				StartOffset: int(ch.StartByte()),
			}
			for _, modHolder := range []*gotreesitter.Node{ch, paramNode} {
				if pm := findChildOfType(modHolder, lang, "parameter_modifiers", "modifiers"); pm != nil {
					for _, ann := range parseKotlinAnnotations(pm, lang, src, li, intern) {
						if ann.Name == "Param" {
							p.HasParamAnnotation = true
							p.ParamAlias = intern.Intern(firstNonEmpty(ann.Value, ann.Params["value"]))
						}
					}
				}
			}
			m.Params = append(m.Params, p)
		}
	}
	return m, m.Name != ""
}

// --- Shared helpers ---

func applyTypeAnnotations(jt *model.JavaType, anns []model.JavaAnnotation, intern *model.StringInterner) {
	for _, a := range anns {
		switch a.Name {
		case "Mapper":
			jt.HasMapperAnno = true
		case "Alias":
			jt.Alias = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
		case "TableName":
			jt.TableName = intern.Intern(firstNonEmpty(a.Value, a.Params["value"]))
		case "Data", "Getter", "Setter", "Value":
			jt.HasLombok = true
		}
	}
}

func classifyMethodAnnotations(m *model.JavaMethod, anns []model.JavaAnnotation) {
	for _, a := range anns {
		switch a.Name {
		case "Select", "Insert", "Update", "Delete":
			m.HasAnnotationSQL = true
		case "SelectProvider", "InsertProvider", "UpdateProvider", "DeleteProvider":
			m.HasProviderSQL = true
		}
	}
}

func classifyMyBatisPlusSupertypes(jt *model.JavaType, supertypes []model.SuperTypeRef, imports map[string]string, pkg string, intern *model.StringInterner) {
	for _, st := range supertypes {
		simple := simpleTypeName(st.Name)
		switch {
		case simple == "BaseMapper" ||
			st.FQN == "com.baomidou.mybatisplus.core.mapper.BaseMapper" ||
			st.FQN == "com.baomidou.mybatisplus.mapper.BaseMapper":
			jt.ExtendsBaseMP = true
			if len(st.TypeArgs) >= 1 {
				jt.EntityType = intern.Intern(simpleTypeName(st.TypeArgs[0]))
				jt.EntityTypeFQN = intern.Intern(ResolveTypeFQN(st.TypeArgs[0], imports, pkg))
			}
		case simple == "IService" ||
			st.FQN == "com.baomidou.mybatisplus.extension.service.IService" ||
			st.FQN == "com.baomidou.mybatisplus.service.IService":
			jt.ExtendsIService = true
			if len(st.TypeArgs) >= 1 {
				jt.EntityType = intern.Intern(simpleTypeName(st.TypeArgs[0]))
				jt.EntityTypeFQN = intern.Intern(ResolveTypeFQN(st.TypeArgs[0], imports, pkg))
			}
		case simple == "ServiceImpl" ||
			st.FQN == "com.baomidou.mybatisplus.extension.service.impl.ServiceImpl" ||
			st.FQN == "com.baomidou.mybatisplus.service.impl.ServiceImpl":
			jt.ExtendsSvcImpl = true
			if len(st.TypeArgs) >= 1 {
				jt.MapperType = intern.Intern(simpleTypeName(st.TypeArgs[0]))
				jt.MapperTypeFQN = intern.Intern(ResolveTypeFQN(st.TypeArgs[0], imports, pkg))
			}
			if len(st.TypeArgs) >= 2 {
				jt.EntityType = intern.Intern(simpleTypeName(st.TypeArgs[1]))
				jt.EntityTypeFQN = intern.Intern(ResolveTypeFQN(st.TypeArgs[1], imports, pkg))
			}
		}
	}
}

func parseSuperTypeText(raw string, jf *model.JavaFile, intern *model.StringInterner) model.SuperTypeRef {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return model.SuperTypeRef{}
	}
	base := raw
	var typeArgs []string
	if lt := strings.IndexByte(raw, '<'); lt >= 0 {
		base = strings.TrimSpace(raw[:lt])
		if gt := strings.LastIndexByte(raw, '>'); gt > lt {
			rawArgs := splitTopLevelArgs(raw[lt+1 : gt])
			typeArgs = make([]string, len(rawArgs))
			for i, arg := range rawArgs {
				typeArgs[i] = intern.Intern(arg)
			}
		}
	}
	return model.SuperTypeRef{
		Name:     intern.Intern(base),
		FQN:      intern.Intern(ResolveTypeFQN(base, jf.Imports, jf.Package)),
		TypeArgs: typeArgs,
	}
}

func parseAnnotationText(raw string, rng model.Range, intern *model.StringInterner) model.JavaAnnotation {
	ann := model.JavaAnnotation{
		Range: rng,
	}
	s := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	// Strip Kotlin use-site targets like "field:" or "param:"
	if colon := strings.IndexByte(s, ':'); colon > 0 {
		prefix := s[:colon]
		if !strings.ContainsAny(prefix, "(. ") {
			s = strings.TrimSpace(s[colon+1:])
		}
	}
	namePart := s
	argsPart := ""
	if lp := strings.IndexByte(s, '('); lp >= 0 {
		namePart = strings.TrimSpace(s[:lp])
		if rp := strings.LastIndexByte(s, ')'); rp > lp {
			argsPart = strings.TrimSpace(s[lp+1 : rp])
		}
	}
	if dot := strings.LastIndexByte(namePart, '.'); dot >= 0 {
		namePart = namePart[dot+1:]
	}
	ann.Name = intern.Intern(namePart)
	if argsPart == "" {
		return ann
	}
	for _, item := range splitTopLevelArgs(argsPart) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if eq := indexOutsideQuotes(item, '='); eq > 0 {
			k := intern.Intern(strings.TrimSpace(item[:eq]))
			v := intern.Intern(unquoteJavaString(strings.TrimSpace(item[eq+1:])))
			if ann.Params == nil {
				ann.Params = make(map[string]string, 2)
			}
			ann.Params[k] = v
			if k == "value" && ann.Value == "" {
				ann.Value = v
			}
		} else if ann.Value == "" {
			ann.Value = intern.Intern(unquoteJavaString(item))
		}
	}
	return ann
}

// ResolveTypeFQN resolves a simple or qualified Java/Kotlin type name against imports and package.
func ResolveTypeFQN(name string, imports map[string]string, pkg string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if lt := strings.IndexByte(name, '<'); lt >= 0 {
		name = strings.TrimSpace(name[:lt])
	}
	name = strings.TrimSuffix(name, "[]")
	name = strings.TrimSuffix(name, "...")
	if strings.ContainsRune(name, '.') {
		return name
	}
	if isPrimitiveOrJavaLang(name) {
		return name
	}
	if imp, ok := imports[name]; ok {
		return imp
	}
	if pkg != "" {
		return pkg + "." + name
	}
	return name
}

func simpleTypeName(raw string) string {
	s := strings.TrimSpace(raw)
	if lt := strings.IndexByte(s, '<'); lt >= 0 {
		s = strings.TrimSpace(s[:lt])
	}
	s = strings.TrimSuffix(s, "[]")
	s = strings.TrimSuffix(s, "...")
	s = strings.TrimSuffix(s, "?")
	if dot := strings.LastIndexByte(s, '.'); dot >= 0 {
		return s[dot+1:]
	}
	return s
}

func extractInnerGenericType(raw string) string {
	s := strings.TrimSpace(raw)
	lt := strings.IndexByte(s, '<')
	gt := strings.LastIndexByte(s, '>')
	if lt < 0 || gt <= lt {
		return simpleTypeName(s)
	}
	outer := simpleTypeName(s[:lt])
	args := splitTopLevelArgs(s[lt+1 : gt])
	switch outer {
	case "List", "Set", "Collection", "Iterable", "Optional", "IPage", "Page", "ResponseEntity":
		if len(args) >= 1 {
			inner := strings.TrimSpace(args[0])
			if inner == "?" || strings.HasPrefix(inner, "? ") {
				return ""
			}
			return simpleTypeName(inner)
		}
	}
	return outer
}

func splitTopLevelArgs(s string) []string {
	var out []string
	depthAngle, depthParen, depthBrace := 0, 0, 0
	inQuote := byte(0)
	start := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inQuote = ch
		case '<':
			depthAngle++
		case '>':
			if depthAngle > 0 {
				depthAngle--
			}
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '{':
			depthBrace++
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
		case ',':
			if depthAngle == 0 && depthParen == 0 && depthBrace == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

func indexOutsideQuotes(s string, target byte) int {
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == target {
			return i
		}
	}
	return -1
}

func unquoteJavaString(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func isPrimitiveOrJavaLang(name string) bool {
	switch name {
	case "byte", "short", "int", "long", "float", "double", "boolean", "char", "void",
		"Byte", "Short", "Integer", "Long", "Float", "Double", "Boolean", "Character",
		"String", "Object", "Number", "BigDecimal", "BigInteger", "Date", "LocalDate", "LocalDateTime",
		"Int", "Unit", "Any":
		return true
	}
	return false
}

func findChildOfType(node *gotreesitter.Node, lang *gotreesitter.Language, types ...string) *gotreesitter.Node {
	if node == nil {
		return nil
	}
	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		ct := ch.Type(lang)
		for _, want := range types {
			if ct == want {
				return ch
			}
		}
	}
	return nil
}

func nodeRange(n *gotreesitter.Node, li *model.LineIndex) model.Range {
	if n == nil {
		return model.Range{}
	}
	return li.RangeFromOffsets(int(n.StartByte()), int(n.EndByte()))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
