package model

import (
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

// Position identifies a zero-based line and UTF-16 column.
type Position struct {
	Line   int
	Column int
}

// Range identifies a half-open range [Start, End) in UTF-16 line/column coordinates.
type Range struct {
	Start Position
	End   Position
}

// ToEditorRange converts Range into the SDK wire type.
func (r Range) ToEditorRange() pluginapi.EditorRange {
	return pluginapi.EditorRange{
		Start: pluginapi.EditorPosition{Line: r.Start.Line, Column: r.Start.Column},
		End:   pluginapi.EditorPosition{Line: r.End.Line, Column: r.End.Column},
	}
}

// Contains reports whether pos lies within [Start, End] (inclusive on end for cursor checks).
func (r Range) Contains(line, col int) bool {
	if line < r.Start.Line || line > r.End.Line {
		return false
	}
	if line == r.Start.Line && col < r.Start.Column {
		return false
	}
	if line == r.End.Line && col > r.End.Column {
		return false
	}
	return true
}

// LineIndex maps between UTF-8 byte offsets and zero-based (line, UTF-16 column) positions.
type LineIndex struct {
	text       string
	lineStarts []int
}

// NewLineIndex builds a fast line index over text.
func NewLineIndex(text string) *LineIndex {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &LineIndex{text: text, lineStarts: starts}
}

// LineCount returns the number of lines in text.
func (li *LineIndex) LineCount() int {
	return len(li.lineStarts)
}

// LineStart returns the UTF-8 byte offset where line starts (clamped).
func (li *LineIndex) LineStart(line int) int {
	if line <= 0 {
		return 0
	}
	if line >= len(li.lineStarts) {
		return len(li.text)
	}
	return li.lineStarts[line]
}

// OffsetToPos converts a UTF-8 byte offset into a zero-based (line, UTF-16 column).
func (li *LineIndex) OffsetToPos(offset int) Position {
	if offset < 0 {
		offset = 0
	}
	if offset > len(li.text) {
		offset = len(li.text)
	}
	// Binary search largest lineStarts[lo] <= offset
	lo, hi := 0, len(li.lineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if li.lineStarts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	start := li.lineStarts[lo]
	col := 0
	for i := start; i < offset; {
		r, sz := utf8.DecodeRuneInString(li.text[i:offset])
		if sz == 0 {
			break
		}
		if r == '\r' || r == '\n' {
			break
		}
		if r > 0xFFFF {
			col += 2
		} else {
			col++
		}
		i += sz
	}
	return Position{Line: lo, Column: col}
}

// PosToOffset converts a zero-based (line, UTF-16 column) into a UTF-8 byte offset.
func (li *LineIndex) PosToOffset(line, col int) int {
	if line < 0 {
		return 0
	}
	if line >= len(li.lineStarts) {
		return len(li.text)
	}
	start := li.lineStarts[line]
	end := len(li.text)
	if line+1 < len(li.lineStarts) {
		end = li.lineStarts[line+1] - 1
		if end > start && li.text[end-1] == '\r' {
			end--
		}
	}
	if col <= 0 {
		return start
	}
	curCol := 0
	for i := start; i < end; {
		if curCol >= col {
			return i
		}
		r, sz := utf8.DecodeRuneInString(li.text[i:end])
		if sz == 0 {
			break
		}
		if r > 0xFFFF {
			curCol += 2
		} else {
			curCol++
		}
		i += sz
	}
	return end
}

// RangeFromOffsets returns a UTF-16 Range for [startOff, endOff).
func (li *LineIndex) RangeFromOffsets(startOff, endOff int) Range {
	return Range{
		Start: li.OffsetToPos(startOff),
		End:   li.OffsetToPos(endOff),
	}
}

// UTF16Len returns the UTF-16 code unit length of s.
func UTF16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// Settings holds user-configurable MybatisX preferences.
type Settings struct {
	IconStyle                 string
	SelectPrefixes            []string
	InsertPrefixes            []string
	UpdatePrefixes            []string
	DeletePrefixes            []string
	DefaultXMLDir             string
	EnableDiagnostics         bool
	EnableLiveDBSQLValidation bool
	Locale                    string
	SQLDialect                string
	SmartJPAMode              string
	JDK17TextBlock            bool
	EnableSQLFormatter        bool
	EnableFileIcons           bool
}

// DefaultSettings returns default MybatisX settings matching nativeidea-plugin.yaml.
func DefaultSettings() Settings {
	return Settings{
		IconStyle:                 "bird",
		SelectPrefixes:            []string{"select", "get", "find", "list", "query", "count", "exists"},
		InsertPrefixes:            []string{"insert", "add", "save", "create", "batchInsert"},
		UpdatePrefixes:            []string{"update", "modify", "edit", "set"},
		DeletePrefixes:            []string{"delete", "remove", "del", "drop"},
		DefaultXMLDir:             "src/main/resources/mapper",
		EnableDiagnostics:         true,
		EnableLiveDBSQLValidation: true,
		Locale:                    "en",
		SQLDialect:                "mysql",
		SmartJPAMode:              "xml",
		JDK17TextBlock:            false,
		EnableSQLFormatter:        true,
		EnableFileIcons:           true,
	}
}

// CamelToSnake converts a CamelCase or lowerCamelCase identifier into snake_case
// (e.g. "userName" -> "user_name", "userID" -> "user_id", "HTTPCode" -> "http_code").
func CamelToSnake(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if prev != '_' && (unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextIsLower)) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SnakeToCamel converts a snake_case or kebab-case identifier to CamelCase or lowerCamelCase.
func SnakeToCamel(name string, upperFirst bool) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	capNext := upperFirst
	firstWritten := false
	for _, r := range s {
		if r == '_' || r == '-' || r == ' ' {
			if firstWritten {
				capNext = true
			}
			continue
		}
		if capNext {
			b.WriteRune(unicode.ToUpper(r))
			capNext = false
		} else if !firstWritten && !upperFirst {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
		firstWritten = true
	}
	return b.String()
}

// ParsePrefixList splits a semicolon- or comma-separated prefix rule string.
func ParsePrefixList(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// InferStatementTag infers the XML statement tag ("select", "insert", "update", "delete")
// from a Java/Kotlin mapper method name using configured prefix rules.
func (s Settings) InferStatementTag(methodName string) string {
	lower := strings.ToLower(strings.TrimSpace(methodName))
	matchAny := func(prefixes []string) bool {
		for _, p := range prefixes {
			pl := strings.ToLower(strings.TrimSpace(p))
			if pl != "" && strings.HasPrefix(lower, pl) {
				return true
			}
		}
		return false
	}
	switch {
	case matchAny(s.InsertPrefixes):
		return "insert"
	case matchAny(s.UpdatePrefixes):
		return "update"
	case matchAny(s.DeletePrefixes):
		return "delete"
	case matchAny(s.SelectPrefixes):
		return "select"
	default:
		return "select"
	}
}

// JavaAnnotation captures a parsed Java or Kotlin annotation and its key/value arguments.
type JavaAnnotation struct {
	Name   string            // simple name without '@', e.g. "Param", "TableField", "Select"
	Value  string            // default value argument if string literal
	Params map[string]string // named arguments (string/bool/ident raw text)
	Range  Range
}

// JavaParam describes one method parameter on a Mapper method.
type JavaParam struct {
	Name               string
	ParamAlias         string // value from @Param("...")
	HasParamAnnotation bool
	TypeName           string // raw type text, e.g. "UserQuery" or "List<Long>"
	TypeSimple         string // primary simple type name
	TypeFQN            string // best-effort resolved FQN
	NameRange          Range
	ParamRange         Range
	StartOffset        int // byte offset of parameter start (for inserting @Param)
}

// EffectiveName returns the MyBatis parameter name (@Param value when present, else parameter name).
func (p JavaParam) EffectiveName() string {
	if p.ParamAlias != "" {
		return p.ParamAlias
	}
	return p.Name
}

// JavaMethod describes a method declared on a Java/Kotlin class or interface.
type JavaMethod struct {
	Name             string
	NameRange        Range
	DeclRange        Range
	ReturnType       string
	ReturnInnerType  string // inner element type for List<T>/IPage<T>/Optional<T>/Set<T>
	Params           []JavaParam
	Annotations      []JavaAnnotation
	HasBody          bool
	IsDefault        bool
	IsStatic         bool
	IsPrivate        bool
	HasAnnotationSQL bool // @Select / @Insert / @Update / @Delete
	HasProviderSQL   bool // @SelectProvider / @InsertProvider / @UpdateProvider / @DeleteProvider
}

// RequiresXMLStatement reports whether this mapper interface method expects a corresponding XML statement.
func (m JavaMethod) RequiresXMLStatement() bool {
	if m.IsDefault || m.IsStatic || m.IsPrivate || m.HasBody {
		return false
	}
	if m.HasAnnotationSQL || m.HasProviderSQL {
		return false
	}
	return true
}

// JavaField describes a field on an Entity/DTO class or Service class.
type JavaField struct {
	Name        string
	TypeName    string
	TypeSimple  string
	TypeFQN     string
	ColumnName  string // from @TableField / @TableId
	Exist       bool   // false if @TableField(exist = false)
	IsTableID   bool
	NameRange   Range
	Annotations []JavaAnnotation
}

// InjectionPoint describes an @Autowired or @Resource injected Mapper field in a Service/Controller class.
type InjectionPoint struct {
	FieldName    string
	FieldType    string
	FieldTypeFQN string
	Annotation   string // "Autowired" or "Resource"
	Line         int
	Range        Range
}

// SuperTypeRef describes an extended or implemented supertype with optional generic type arguments.
type SuperTypeRef struct {
	Name     string   // raw simple or qualified name
	FQN      string   // best-effort resolved FQN
	TypeArgs []string // simple or qualified generic type arguments
}

// JavaType represents a parsed Java/Kotlin interface, class, or record.
type JavaType struct {
	FilePath        string
	Language        string // "java" or "kotlin"
	Package         string
	Name            string
	FQN             string
	Kind            string // "interface", "class", "record", "object"
	NameRange       Range
	DeclRange       Range
	Annotations     []JavaAnnotation
	Supertypes      []SuperTypeRef
	Methods         []JavaMethod
	Fields          []JavaField
	Injections      []InjectionPoint
	HasMapperAnno   bool   // @Mapper
	Alias           string // @Alias("...")
	TableName       string // @TableName("...")
	HasLombok       bool   // @Data, @Getter, @Setter, @Value
	ExtendsBaseMP   bool   // extends MP2/MP3 BaseMapper<T>
	EntityType      string // T from BaseMapper<T> or IService<T> or ServiceImpl<M,T>
	EntityTypeFQN   string
	ExtendsIService bool   // extends IService<T>
	ExtendsSvcImpl  bool   // extends ServiceImpl<M, T>
	MapperType      string // M from ServiceImpl<M, T>
	MapperTypeFQN   string
	Imports         map[string]string // simpleName -> FQN
	WildcardImports []string          // package prefixes like "com.example.entity"
}

// StringInterner deduplicates and detaches retained strings during bulk indexing.
// Discard the interner after bulk indexing so its lookup table is garbage-collected.
type StringInterner struct {
	m map[string]string
}

// NewStringInterner creates a StringInterner with an initial capacity hint.
func NewStringInterner(capHint int) *StringInterner {
	if capHint < 64 {
		capHint = 64
	}
	return &StringInterner{m: make(map[string]string, capHint)}
}

// Intern returns a detached copy of s (sharing storage with prior identical strings
// when in != nil) so no retained string ever pins a larger source file buffer.
func (in *StringInterner) Intern(s string) string {
	if s == "" {
		return ""
	}
	if in == nil {
		return strings.Clone(s)
	}
	if cached, ok := in.m[s]; ok {
		return cached
	}
	cloned := strings.Clone(s)
	in.m[cloned] = cloned
	return cloned
}

// FindImportInsertLine returns the zero-based line where a new import statement
// should be inserted in a Java or Kotlin source file.
func FindImportInsertLine(text string) int {
	lastImport := -1
	pkgLine := -1
	lineNum := 0
	for start := 0; start <= len(text); {
		end := strings.IndexByte(text[start:], '\n')
		var raw string
		if end < 0 {
			raw = text[start:]
			start = len(text) + 1
		} else {
			raw = text[start : start+end]
			start += end + 1
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			lineNum++
			continue
		}
		if strings.HasPrefix(trimmed, "package ") {
			pkgLine = lineNum
			lineNum++
			continue
		}
		if strings.HasPrefix(trimmed, "import ") {
			lastImport = lineNum
			lineNum++
			continue
		}
		// Stop before the first top-level annotation or type declaration so strings
		// inside class/method bodies are never mistaken for import statements.
		if strings.HasPrefix(trimmed, "@") ||
			strings.HasPrefix(trimmed, "public ") ||
			strings.HasPrefix(trimmed, "interface ") ||
			strings.HasPrefix(trimmed, "class ") ||
			strings.HasPrefix(trimmed, "record ") ||
			strings.HasPrefix(trimmed, "enum ") ||
			strings.HasPrefix(trimmed, "abstract ") ||
			strings.HasPrefix(trimmed, "final ") ||
			strings.HasPrefix(trimmed, "sealed ") ||
			strings.HasPrefix(trimmed, "internal ") ||
			strings.HasPrefix(trimmed, "data ") ||
			strings.HasPrefix(trimmed, "object ") {
			break
		}
		lineNum++
	}
	if lastImport >= 0 {
		return lastImport + 1
	}
	if pkgLine >= 0 {
		return pkgLine + 1
	}
	return 0
}

// ExtractInnerSnippet returns a trimmed, detached preview snippet of text[start:end]
// truncated safely to at most maxRunes Unicode runes.
func ExtractInnerSnippet(text string, start, end, maxRunes int) string {
	if start <= 0 || end <= start || end > len(text) {
		return ""
	}
	raw := strings.TrimSpace(text[start:end])
	if raw == "" {
		return ""
	}
	var b strings.Builder
	if maxRunes > 0 {
		b.Grow(min(len(raw), maxRunes*4))
	} else {
		b.Grow(len(raw))
	}
	first := true
	for s := raw; len(s) > 0; {
		nl := strings.IndexByte(s, '\n')
		var line string
		if nl < 0 {
			line = strings.TrimSpace(s)
			s = ""
		} else {
			line = strings.TrimSpace(s[:nl])
			s = s[nl+1:]
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(line)
		// Early stop once we clearly exceed maxRunes (ASCII fast bound: maxRunes*4 bytes).
		if maxRunes > 0 && b.Len() > maxRunes*4+16 {
			break
		}
	}
	out := b.String()
	if maxRunes > 0 {
		runes := []rune(out)
		if len(runes) > maxRunes {
			if maxRunes <= 3 {
				return string(runes[:maxRunes])
			}
			return string(runes[:maxRunes-3]) + "..."
		}
	}
	return strings.Clone(out)
}

// JavaFile holds all types parsed from one .java or .kt source file.
// Raw source text is intentionally not retained to keep workspace index memory compact.
type JavaFile struct {
	FilePath         string
	Language         string
	Package          string
	Imports          map[string]string
	WildcardImports  []string
	Types            []*JavaType
	ImportInsertLine int
	HasAnnotationSQL bool
}

// XMLAttr captures an attribute's value and exact range.
type XMLAttr struct {
	Name       string
	Value      string
	ValueRange Range
	ValueStart int
	ValueEnd   int
}

// XMLPlaceholder describes a #{...} or ${...} expression inside an XML statement.
type XMLPlaceholder struct {
	Kind        string            // "#" or "$"
	Raw         string            // full inner content inside #{...}
	Expr        string            // expression before first ','
	Root        string            // first path segment before '.'
	Props       []string          // subsequent path segments after '.'
	FullRange   Range             // range of #{...}
	ExprRange   Range             // range of expr inside #{...}
	RootRange   Range             // range of root identifier
	PropRanges  []Range           // ranges of each nested property segment
	StartOffset int               // byte offset of '#' or '$'
	EndOffset   int               // byte offset after '}' (or end of token if unclosed)
	Attrs       map[string]string // jdbcType, mode, typeHandler, etc.
	StatementID string
}

// XMLOgnlTest describes a test="..." attribute on <if> or <when>.
type XMLOgnlTest struct {
	Tag         string // "if" or "when"
	Expr        string
	ExprRange   Range
	StartOffset int
	EndOffset   int
	StatementID string
}

// XMLForeach describes a <foreach> block inside a statement.
type XMLForeach struct {
	Collection      string
	CollectionRange Range
	Item            string
	Index           string
	OpenOffset      int
	CloseOffset     int
	StatementID     string
}

// XMLBind describes a <bind name="..." value="..."/> variable inside a statement.
type XMLBind struct {
	Name        string
	Value       string
	Offset      int
	StatementID string
}

// XMLIncludeRef describes an <include refid="..."/> reference.
type XMLIncludeRef struct {
	RefID       string
	RefIDRange  Range
	StatementID string
}

// XMLResultProp describes an <id> or <result> mapping inside <resultMap>.
type XMLResultProp struct {
	Property      string
	PropertyRange Range
	Column        string
	ColumnRange   Range
	JavaType      string
	JavaTypeRange Range
	JdbcType      string
}

// XMLResultMap describes a <resultMap id="..." type="..."> declaration.
type XMLResultMap struct {
	ID          string
	IDRange     Range
	Type        string
	TypeRange   Range
	TagRange    Range
	StartOffset int
	EndOffset   int
	Properties  []XMLResultProp
}

// XMLSqlFragment describes a <sql id="..."> reusable fragment.
type XMLSqlFragment struct {
	ID             string
	IDRange        Range
	TagRange       Range
	StartOffset    int
	InnerStart     int
	InnerEnd       int
	EndOffset      int
	PreviewSnippet string
}

// XMLStatement describes a <select|insert|update|delete> statement inside <mapper>.
type XMLStatement struct {
	Tag                string // "select", "insert", "update", "delete"
	ID                 string
	IDRange            Range
	TagRange           Range
	StartOffset        int
	InnerStart         int
	InnerEnd           int
	EndOffset          int
	ResultType         string
	ResultTypeRange    Range
	ResultMap          string
	ResultMapRange     Range
	ParameterType      string
	ParameterTypeRange Range
	PreviewSnippet     string
	OfTypeRefs         []XMLAttr
	JavaTypeRefs       []XMLAttr
	Placeholders       []XMLPlaceholder
	OgnlTests          []XMLOgnlTest
	ForeachBlocks      []XMLForeach
	BindVars           []XMLBind
	Includes           []XMLIncludeRef
}

// XMLMapper represents a parsed MyBatis Mapper XML file.
// Raw source text is intentionally not retained to keep workspace index memory compact.
type XMLMapper struct {
	FilePath        string
	IsMapper        bool
	Namespace       string
	NamespaceRange  Range
	MapperTagRange  Range
	CloseTagOffset  int // byte offset of "</mapper>" for inserting new statements
	CloseTagPos     Position
	HasCloseTag     bool
	EndsWithNewline bool
	Statements      []*XMLStatement
	SQLFragments    []*XMLSqlFragment
	ResultMaps      []*XMLResultMap
	Includes        []XMLIncludeRef
	OgnlTests       []XMLOgnlTest // OGNL tests outside statements only; statement tests live on XMLStatement.OgnlTests
}

// ProjectConfig holds merged MyBatis / MyBatis-Plus configuration discovered from
// mybatis-config.xml and application.yml/yaml/properties.
type ProjectConfig struct {
	MapperLocations          []string
	TypeAliasesPackages      []string
	ExplicitAliases          map[string]string // lowercase alias -> FQN
	TablePrefix              string
	MapUnderscoreToCamelCase bool
}

// NewProjectConfig returns an initialized ProjectConfig.
func NewProjectConfig() ProjectConfig {
	return ProjectConfig{
		ExplicitAliases: make(map[string]string),
	}
}
