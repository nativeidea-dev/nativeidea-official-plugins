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
	javaLangOnce   sync.Once
	javaLang       *gotreesitter.Language
	kotlinLangOnce sync.Once
	kotlinLang     *gotreesitter.Language
)

func getJavaLang() *gotreesitter.Language {
	javaLangOnce.Do(func() {
		javaLang = javagrammar.Language()
	})
	return javaLang
}

func getKotlinLang() *gotreesitter.Language {
	kotlinLangOnce.Do(func() {
		kotlinLang = kotlingrammar.Language()
	})
	return kotlinLang
}

// BaseMapperBuiltins lists standard MyBatis-Plus 2 and MyBatis-Plus 3 BaseMapper methods
// that do not require an XML statement when inherited (or overridden via BaseMapper<T>).
var BaseMapperBuiltins = map[string]bool{
	"insert":            true,
	"insertAllColumn":   true,
	"insertOrUpdate":    true,
	"deleteById":        true,
	"deleteByIds":       true,
	"deleteByMap":       true,
	"delete":            true,
	"deleteBatchIds":    true,
	"updateById":        true,
	"updateAllColumnById": true,
	"update":            true,
	"selectById":        true,
	"selectByIds":       true,
	"selectBatchIds":    true,
	"selectByMap":       true,
	"selectOne":         true,
	"exists":            true,
	"selectCount":       true,
	"selectList":        true,
	"selectMaps":        true,
	"selectObjs":        true,
	"selectPage":        true,
	"selectMapsPage":    true,
}

// IsBaseMapperBuiltin reports whether methodName is a standard MyBatis-Plus 2/3 BaseMapper method.
func IsBaseMapperBuiltin(methodName string) bool {
	return BaseMapperBuiltins[methodName]
}

// Parse parses a Java or Kotlin source file using pure-Go gotreesitter.
func Parse(filePath, text string) *model.JavaFile {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == ".kt" || ext == ".kts" {
		return parseKotlin(filePath, text)
	}
	return parseJava(filePath, text)
}

func parseJava(filePath, text string) *model.JavaFile {
	lang := getJavaLang()
	src := []byte(text)
	li := model.NewLineIndex(text)
	jf := &model.JavaFile{
		FilePath: filePath,
		Language: "java",
		Imports:  make(map[string]string),
		Text:     text,
	}

	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(src)
	if err != nil || tree == nil || tree.RootNode() == nil {
		return jf
	}
	root := tree.RootNode()

	// Pass 1: package and imports.
	for i := 0; i < root.ChildCount(); i++ {
		ch := root.Child(i)
		switch ch.Type(lang) {
		case "package_declaration":
			jf.Package = extractJavaPackage(ch, lang, src)
		case "import_declaration":
			imp, wildcard := extractJavaImport(ch, lang, src)
			if wildcard && imp != "" {
				jf.WildcardImports = append(jf.WildcardImports, imp)
			} else if imp != "" {
				if dot := strings.LastIndexByte(imp, '.'); dot >= 0 {
					jf.Imports[imp[dot+1:]] = imp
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
				jt := parseJavaType(ch, typ, jf, enclosingFQN, lang, src, li)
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

	return jf
}

func parseJavaType(node *gotreesitter.Node, nodeKind string, jf *model.JavaFile, enclosingFQN string, lang *gotreesitter.Language, src []byte, li *model.LineIndex) *model.JavaType {
	nameNode := node.ChildByFieldName("name", lang)
	if nameNode == nil {
		nameNode = findChildOfType(node, lang, "identifier")
	}
	if nameNode == nil {
		return nil
	}
	name := strings.TrimSpace(nameNode.Text(src))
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
		fqn = enclosingFQN + "." + name
	} else if jf.Package != "" {
		fqn = jf.Package + "." + name
	}

	jt := &model.JavaType{
		FilePath:        jf.FilePath,
		Language:        "java",
		Package:         jf.Package,
		Name:            name,
		FQN:             fqn,
		Kind:            kind,
		NameRange:       nodeRange(nameNode, li),
		DeclRange:       nodeRange(node, li),
		Imports:         jf.Imports,
		WildcardImports: jf.WildcardImports,
	}

	// Annotations & modifiers.
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		jt.Annotations = parseJavaAnnotations(mods, lang, src, li)
		applyTypeAnnotations(jt)
	}

	// Supertypes (extends / implements).
	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		switch ch.Type(lang) {
		case "extends_interfaces", "superclass", "super_interfaces":
			extractJavaSupertypes(ch, lang, src, jf, jt)
		}
	}
	classifyMyBatisPlusSupertypes(jt)

	// Record header parameters act as entity fields.
	if nodeKind == "record_declaration" {
		if fp := findChildOfType(node, lang, "formal_parameters"); fp != nil {
			params := parseJavaParams(fp, lang, src, li, jf)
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
	body := findChildOfType(node, lang, "interface_body", "class_body")
	if body != nil {
		for i := 0; i < body.ChildCount(); i++ {
			member := body.Child(i)
			switch member.Type(lang) {
			case "method_declaration":
				if m, ok := parseJavaMethod(member, lang, src, li, jf); ok {
					jt.Methods = append(jt.Methods, m)
				}
			case "field_declaration":
				fields, injections := parseJavaField(member, lang, src, li, jf)
				jt.Fields = append(jt.Fields, fields...)
				jt.Injections = append(jt.Injections, injections...)
			}
		}
	}

	return jt
}

func parseJavaMethod(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) (model.JavaMethod, bool) {
	nameNode := node.ChildByFieldName("name", lang)
	if nameNode == nil {
		nameNode = findChildOfType(node, lang, "identifier")
	}
	if nameNode == nil {
		return model.JavaMethod{}, false
	}
	m := model.JavaMethod{
		Name:      strings.TrimSpace(nameNode.Text(src)),
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}

	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		m.Annotations = parseJavaAnnotations(mods, lang, src, li)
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
		classifyMethodAnnotations(&m)
	}

	if retNode := node.ChildByFieldName("type", lang); retNode != nil {
		m.ReturnType = strings.TrimSpace(retNode.Text(src))
		m.ReturnInnerType = extractInnerGenericType(m.ReturnType)
	}

	if bodyNode := node.ChildByFieldName("body", lang); bodyNode != nil {
		m.HasBody = true
	} else if findChildOfType(node, lang, "block") != nil {
		m.HasBody = true
	}

	if paramsNode := node.ChildByFieldName("parameters", lang); paramsNode != nil {
		m.Params = parseJavaParams(paramsNode, lang, src, li, jf)
	} else if fp := findChildOfType(node, lang, "formal_parameters"); fp != nil {
		m.Params = parseJavaParams(fp, lang, src, li, jf)
	}

	return m, m.Name != ""
}

func parseJavaParams(fp *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) []model.JavaParam {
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
		p := model.JavaParam{
			Name:        strings.TrimSpace(nameNode.Text(src)),
			TypeName:    typeText,
			TypeSimple:  simpleTypeName(typeText),
			TypeFQN:     ResolveTypeFQN(typeText, jf.Imports, jf.Package),
			NameRange:   nodeRange(nameNode, li),
			ParamRange:  nodeRange(ch, li),
			StartOffset: int(ch.StartByte()),
		}
		if mods := findChildOfType(ch, lang, "modifiers"); mods != nil {
			for _, ann := range parseJavaAnnotations(mods, lang, src, li) {
				if ann.Name == "Param" {
					p.HasParamAnnotation = true
					if v := ann.Value; v != "" {
						p.ParamAlias = v
					} else if v := ann.Params["value"]; v != "" {
						p.ParamAlias = v
					}
				}
			}
		}
		out = append(out, p)
	}
	return out
}

func parseJavaField(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) ([]model.JavaField, []model.InjectionPoint) {
	var anns []model.JavaAnnotation
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns = parseJavaAnnotations(mods, lang, src, li)
	}
	typeText := ""
	if tn := node.ChildByFieldName("type", lang); tn != nil {
		typeText = strings.TrimSpace(tn.Text(src))
	}
	simple := simpleTypeName(typeText)
	fqn := ResolveTypeFQN(typeText, jf.Imports, jf.Package)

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
				colName = a.Value
			} else if v := a.Params["value"]; v != "" {
				colName = v
			}
		case "TableField":
			if a.Value != "" {
				colName = a.Value
			} else if v := a.Params["value"]; v != "" {
				colName = v
			}
			if strings.EqualFold(a.Params["exist"], "false") {
				exist = false
			}
		}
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
		fname := strings.TrimSpace(nameNode.Text(src))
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
			Annotations: anns,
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

func parseJavaAnnotations(mods *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex) []model.JavaAnnotation {
	var out []model.JavaAnnotation
	for i := 0; i < mods.ChildCount(); i++ {
		ch := mods.Child(i)
		t := ch.Type(lang)
		if t != "marker_annotation" && t != "annotation" {
			continue
		}
		raw := strings.TrimSpace(ch.Text(src))
		ann := parseAnnotationText(raw, nodeRange(ch, li))
		if ann.Name != "" {
			out = append(out, ann)
		}
	}
	return out
}

func extractJavaSupertypes(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, jf *model.JavaFile, jt *model.JavaType) {
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "generic_type", "type_identifier", "scoped_type_identifier":
			ref := parseSuperTypeText(strings.TrimSpace(n.Text(src)), jf)
			if ref.Name != "" {
				jt.Supertypes = append(jt.Supertypes, ref)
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

func parseKotlin(filePath, text string) *model.JavaFile {
	lang := getKotlinLang()
	src := []byte(text)
	li := model.NewLineIndex(text)
	jf := &model.JavaFile{
		FilePath: filePath,
		Language: "kotlin",
		Imports:  make(map[string]string),
		Text:     text,
	}

	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(src)
	if err != nil || tree == nil || tree.RootNode() == nil {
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
				jf.Package = strings.TrimSpace(raw)
			case "import_list":
				walkTop(ch)
			case "import_header":
				raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Text(src)), "import"))
				raw = strings.TrimSuffix(raw, ";")
				if asIdx := strings.Index(raw, " as "); asIdx > 0 {
					target := strings.TrimSpace(raw[:asIdx])
					alias := strings.TrimSpace(raw[asIdx+4:])
					if alias != "" && target != "" {
						jf.Imports[alias] = target
					}
				} else if strings.HasSuffix(raw, ".*") {
					jf.WildcardImports = append(jf.WildcardImports, strings.TrimSuffix(raw, ".*"))
				} else if dot := strings.LastIndexByte(raw, '.'); dot >= 0 {
					jf.Imports[raw[dot+1:]] = raw
				}
			case "class_declaration", "object_declaration":
				if jt := parseKotlinType(ch, jf, "", lang, src, li); jt != nil {
					jf.Types = append(jf.Types, jt)
				}
			}
		}
	}
	walkTop(root)
	return jf
}

func parseKotlinType(node *gotreesitter.Node, jf *model.JavaFile, enclosingFQN string, lang *gotreesitter.Language, src []byte, li *model.LineIndex) *model.JavaType {
	nameNode := findChildOfType(node, lang, "type_identifier", "simple_identifier")
	if nameNode == nil {
		return nil
	}
	name := strings.TrimSpace(nameNode.Text(src))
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
		fqn = enclosingFQN + "." + name
	} else if jf.Package != "" {
		fqn = jf.Package + "." + name
	}

	jt := &model.JavaType{
		FilePath:        jf.FilePath,
		Language:        "kotlin",
		Package:         jf.Package,
		Name:            name,
		FQN:             fqn,
		Kind:            kind,
		NameRange:       nodeRange(nameNode, li),
		DeclRange:       nodeRange(node, li),
		Imports:         jf.Imports,
		WildcardImports: jf.WildcardImports,
	}

	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		jt.Annotations = parseKotlinAnnotations(mods, lang, src, li)
		applyTypeAnnotations(jt)
	}

	// Supertypes (delegation_specifier).
	for i := 0; i < node.ChildCount(); i++ {
		ch := node.Child(i)
		if ch.Type(lang) == "delegation_specifier" || ch.Type(lang) == "delegation_specifiers" {
			extractKotlinSupertypes(ch, lang, src, jf, jt)
		}
	}
	classifyMyBatisPlusSupertypes(jt)

	// Primary constructor properties (val/var in Kotlin data classes).
	if pc := findChildOfType(node, lang, "primary_constructor"); pc != nil {
		for i := 0; i < pc.ChildCount(); i++ {
			cp := pc.Child(i)
			if cp.Type(lang) == "class_parameter" {
				if f, ok := parseKotlinClassParam(cp, lang, src, li, jf); ok {
					jt.Fields = append(jt.Fields, f)
				}
			}
		}
	}

	if body := findChildOfType(node, lang, "class_body"); body != nil {
		for i := 0; i < body.ChildCount(); i++ {
			member := body.Child(i)
			switch member.Type(lang) {
			case "function_declaration":
				if m, ok := parseKotlinFunction(member, lang, src, li, jf); ok {
					jt.Methods = append(jt.Methods, m)
				}
			case "property_declaration":
				if f, inj, ok := parseKotlinProperty(member, lang, src, li, jf); ok {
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

func parseKotlinAnnotations(mods *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex) []model.JavaAnnotation {
	var out []model.JavaAnnotation
	for i := 0; i < mods.ChildCount(); i++ {
		ch := mods.Child(i)
		if ch.Type(lang) != "annotation" {
			continue
		}
		ann := parseAnnotationText(strings.TrimSpace(ch.Text(src)), nodeRange(ch, li))
		if ann.Name != "" {
			out = append(out, ann)
		}
	}
	return out
}

func extractKotlinSupertypes(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, jf *model.JavaFile, jt *model.JavaType) {
	if node.Type(lang) == "delegation_specifier" {
		raw := strings.TrimSpace(node.Text(src))
		// Strip trailing constructor call "()" if present.
		if paren := strings.IndexByte(raw, '('); paren > 0 {
			raw = strings.TrimSpace(raw[:paren])
		}
		ref := parseSuperTypeText(raw, jf)
		if ref.Name != "" {
			jt.Supertypes = append(jt.Supertypes, ref)
		}
		return
	}
	for i := 0; i < node.ChildCount(); i++ {
		extractKotlinSupertypes(node.Child(i), lang, src, jf, jt)
	}
}

func parseKotlinClassParam(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) (model.JavaField, bool) {
	nameNode := findChildOfType(node, lang, "simple_identifier")
	if nameNode == nil {
		return model.JavaField{}, false
	}
	typeNode := findChildOfType(node, lang, "user_type", "nullable_type")
	typeText := ""
	if typeNode != nil {
		typeText = strings.TrimSuffix(strings.TrimSpace(typeNode.Text(src)), "?")
	}
	simple := simpleTypeName(typeText)
	f := model.JavaField{
		Name:       strings.TrimSpace(nameNode.Text(src)),
		TypeName:   typeText,
		TypeSimple: simple,
		TypeFQN:    ResolveTypeFQN(typeText, jf.Imports, jf.Package),
		Exist:      true,
		NameRange:  nodeRange(nameNode, li),
	}
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		f.Annotations = parseKotlinAnnotations(mods, lang, src, li)
		for _, a := range f.Annotations {
			if a.Name == "TableId" {
				f.IsTableID = true
				f.ColumnName = firstNonEmpty(a.Value, a.Params["value"])
			} else if a.Name == "TableField" {
				f.ColumnName = firstNonEmpty(a.Value, a.Params["value"])
				if strings.EqualFold(a.Params["exist"], "false") {
					f.Exist = false
				}
			}
		}
	}
	return f, f.Name != ""
}

func parseKotlinProperty(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) (model.JavaField, *model.InjectionPoint, bool) {
	var anns []model.JavaAnnotation
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		anns = parseKotlinAnnotations(mods, lang, src, li)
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
		typeText = strings.TrimSuffix(strings.TrimSpace(typeNode.Text(src)), "?")
	}
	simple := simpleTypeName(typeText)
	fqn := ResolveTypeFQN(typeText, jf.Imports, jf.Package)
	nr := nodeRange(nameNode, li)

	f := model.JavaField{
		Name:        strings.TrimSpace(nameNode.Text(src)),
		TypeName:    typeText,
		TypeSimple:  simple,
		TypeFQN:     fqn,
		Exist:       true,
		NameRange:   nr,
		Annotations: anns,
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
			f.ColumnName = firstNonEmpty(a.Value, a.Params["value"])
		case "TableField":
			f.ColumnName = firstNonEmpty(a.Value, a.Params["value"])
			if strings.EqualFold(a.Params["exist"], "false") {
				f.Exist = false
			}
		}
	}
	return f, inj, f.Name != ""
}

func parseKotlinFunction(node *gotreesitter.Node, lang *gotreesitter.Language, src []byte, li *model.LineIndex, jf *model.JavaFile) (model.JavaMethod, bool) {
	nameNode := findChildOfType(node, lang, "simple_identifier")
	if nameNode == nil {
		return model.JavaMethod{}, false
	}
	m := model.JavaMethod{
		Name:      strings.TrimSpace(nameNode.Text(src)),
		NameRange: nodeRange(nameNode, li),
		DeclRange: nodeRange(node, li),
	}
	if mods := findChildOfType(node, lang, "modifiers"); mods != nil {
		m.Annotations = parseKotlinAnnotations(mods, lang, src, li)
		for i := 0; i < mods.ChildCount(); i++ {
			ch := mods.Child(i)
			if ch.Type(lang) == "annotation" {
				continue
			}
			if strings.TrimSpace(ch.Text(src)) == "private" {
				m.IsPrivate = true
			}
		}
		classifyMethodAnnotations(&m)
	}
	if findChildOfType(node, lang, "function_body") != nil {
		m.HasBody = true
	}
	// Return type is the user_type/nullable_type child directly on function_declaration after parameters.
	if ret := findChildOfType(node, lang, "user_type", "nullable_type"); ret != nil {
		m.ReturnType = strings.TrimSuffix(strings.TrimSpace(ret.Text(src)), "?")
		m.ReturnInnerType = extractInnerGenericType(m.ReturnType)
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
				typeText = strings.TrimSuffix(strings.TrimSpace(pt.Text(src)), "?")
			}
			p := model.JavaParam{
				Name:        strings.TrimSpace(pn.Text(src)),
				TypeName:    typeText,
				TypeSimple:  simpleTypeName(typeText),
				TypeFQN:     ResolveTypeFQN(typeText, jf.Imports, jf.Package),
				NameRange:   nodeRange(pn, li),
				ParamRange:  nodeRange(ch, li),
				StartOffset: int(ch.StartByte()),
			}
			for _, modHolder := range []*gotreesitter.Node{ch, paramNode} {
				if pm := findChildOfType(modHolder, lang, "parameter_modifiers", "modifiers"); pm != nil {
					for _, ann := range parseKotlinAnnotations(pm, lang, src, li) {
						if ann.Name == "Param" {
							p.HasParamAnnotation = true
							p.ParamAlias = firstNonEmpty(ann.Value, ann.Params["value"])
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

func applyTypeAnnotations(jt *model.JavaType) {
	for _, a := range jt.Annotations {
		switch a.Name {
		case "Mapper":
			jt.HasMapperAnno = true
		case "Alias":
			jt.Alias = firstNonEmpty(a.Value, a.Params["value"])
		case "TableName":
			jt.TableName = firstNonEmpty(a.Value, a.Params["value"])
		case "Data", "Getter", "Setter", "Value":
			jt.HasLombok = true
		}
	}
}

func classifyMethodAnnotations(m *model.JavaMethod) {
	for _, a := range m.Annotations {
		switch a.Name {
		case "Select", "Insert", "Update", "Delete":
			m.HasAnnotationSQL = true
		case "SelectProvider", "InsertProvider", "UpdateProvider", "DeleteProvider":
			m.HasProviderSQL = true
		}
	}
}

func classifyMyBatisPlusSupertypes(jt *model.JavaType) {
	for _, st := range jt.Supertypes {
		simple := simpleTypeName(st.Name)
		switch {
		case simple == "BaseMapper" ||
			st.FQN == "com.baomidou.mybatisplus.core.mapper.BaseMapper" ||
			st.FQN == "com.baomidou.mybatisplus.mapper.BaseMapper":
			jt.ExtendsBaseMP = true
			if len(st.TypeArgs) >= 1 {
				jt.EntityType = simpleTypeName(st.TypeArgs[0])
				jt.EntityTypeFQN = ResolveTypeFQN(st.TypeArgs[0], jt.Imports, jt.Package)
			}
		case simple == "IService" ||
			st.FQN == "com.baomidou.mybatisplus.extension.service.IService" ||
			st.FQN == "com.baomidou.mybatisplus.service.IService":
			jt.ExtendsIService = true
			if len(st.TypeArgs) >= 1 {
				jt.EntityType = simpleTypeName(st.TypeArgs[0])
				jt.EntityTypeFQN = ResolveTypeFQN(st.TypeArgs[0], jt.Imports, jt.Package)
			}
		case simple == "ServiceImpl" ||
			st.FQN == "com.baomidou.mybatisplus.extension.service.impl.ServiceImpl" ||
			st.FQN == "com.baomidou.mybatisplus.service.impl.ServiceImpl":
			jt.ExtendsSvcImpl = true
			if len(st.TypeArgs) >= 1 {
				jt.MapperType = simpleTypeName(st.TypeArgs[0])
				jt.MapperTypeFQN = ResolveTypeFQN(st.TypeArgs[0], jt.Imports, jt.Package)
			}
			if len(st.TypeArgs) >= 2 {
				jt.EntityType = simpleTypeName(st.TypeArgs[1])
				jt.EntityTypeFQN = ResolveTypeFQN(st.TypeArgs[1], jt.Imports, jt.Package)
			}
		}
	}
}

func parseSuperTypeText(raw string, jf *model.JavaFile) model.SuperTypeRef {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return model.SuperTypeRef{}
	}
	base := raw
	var typeArgs []string
	if lt := strings.IndexByte(raw, '<'); lt >= 0 {
		base = strings.TrimSpace(raw[:lt])
		if gt := strings.LastIndexByte(raw, '>'); gt > lt {
			typeArgs = splitTopLevelArgs(raw[lt+1 : gt])
		}
	}
	return model.SuperTypeRef{
		Name:     base,
		FQN:      ResolveTypeFQN(base, jf.Imports, jf.Package),
		TypeArgs: typeArgs,
	}
}

func parseAnnotationText(raw string, rng model.Range) model.JavaAnnotation {
	ann := model.JavaAnnotation{
		Params: make(map[string]string),
		Range:  rng,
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
	ann.Name = namePart
	if argsPart == "" {
		return ann
	}
	for _, item := range splitTopLevelArgs(argsPart) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if eq := indexOutsideQuotes(item, '='); eq > 0 {
			k := strings.TrimSpace(item[:eq])
			v := unquoteJavaString(strings.TrimSpace(item[eq+1:]))
			ann.Params[k] = v
			if k == "value" && ann.Value == "" {
				ann.Value = v
			}
		} else if ann.Value == "" {
			ann.Value = unquoteJavaString(item)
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
