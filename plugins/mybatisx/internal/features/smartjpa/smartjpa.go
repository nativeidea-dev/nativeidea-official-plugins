package smartjpa

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/i18n"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/index"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/model"
	javaparser "github.com/nativeidea-dev/nativeidea-official-plugins/plugins/mybatisx/internal/parser/java"
)

const (
	ActionIDGenerateXML        = "mybatisx.smartjpa.generate_xml"
	ActionIDGenerateAnnotation = "mybatisx.smartjpa.generate_annotation"
	PayloadRestricted          = "restricted_mode"
)

// ActionKind classifies a SmartJPA query operation.
type ActionKind string

const (
	ActionSelect          ActionKind = "select"
	ActionCount           ActionKind = "count"
	ActionExists          ActionKind = "exists"
	ActionDelete          ActionKind = "delete"
	ActionUpdate          ActionKind = "update"
	ActionInsertBatch     ActionKind = "insertBatch"
	ActionInsertSelective ActionKind = "insertSelective"
)

// Operator classifies a SmartJPA WHERE condition operator.
type Operator string

const (
	OpEq               Operator = "Eq"
	OpIn               Operator = "In"
	OpNotIn            Operator = "NotIn"
	OpBetween          Operator = "Between"
	OpLike             Operator = "Like"
	OpNotLike          Operator = "NotLike"
	OpStartingWith     Operator = "StartingWith"
	OpEndingWith       Operator = "EndingWith"
	OpContaining       Operator = "Containing"
	OpIsNull           Operator = "IsNull"
	OpIsNotNull        Operator = "IsNotNull"
	OpGreaterThan      Operator = "GreaterThan"
	OpLessThan         Operator = "LessThan"
	OpGreaterThanEqual Operator = "GreaterThanEqual"
	OpLessThanEqual    Operator = "LessThanEqual"
	OpTrue             Operator = "True"
	OpFalse            Operator = "False"
)

// Ordered longest-first so suffix matching is unambiguous.
var operatorList = []Operator{
	OpGreaterThanEqual,
	OpLessThanEqual,
	OpGreaterThan,
	OpLessThan,
	OpStartingWith,
	OpEndingWith,
	OpContaining,
	OpIsNotNull,
	OpIsNull,
	OpBetween,
	OpNotLike,
	OpNotIn,
	OpLike,
	OpIn,
	OpTrue,
	OpFalse,
}

var actionStarters = []struct {
	prefix string
	action ActionKind
	detail string
}{
	{"selectBy", ActionSelect, "SELECT rows matching criteria"},
	{"findBy", ActionSelect, "SELECT rows/entity matching criteria"},
	{"getBy", ActionSelect, "SELECT entity/rows matching criteria"},
	{"queryBy", ActionSelect, "SELECT rows matching criteria"},
	{"countBy", ActionCount, "SELECT COUNT(*) matching criteria"},
	{"existsBy", ActionExists, "Check whether matching row exists"},
	{"deleteBy", ActionDelete, "DELETE rows matching criteria"},
	{"removeBy", ActionDelete, "DELETE rows matching criteria"},
	{"update", ActionUpdate, "UPDATE <Fields>By<Criteria>"},
	{"insertBatch", ActionInsertBatch, "Batch INSERT collection of entities"},
	{"insertSelective", ActionInsertSelective, "Selective INSERT non-null entity columns"},
}

// ColumnMeta maps one entity field to its database column.
type ColumnMeta struct {
	FieldName  string // Java/Kotlin field name, e.g. "userName"
	PascalName string // PascalCase for method matching, e.g. "UserName"
	ColumnName string // DB column name, e.g. "user_name"
	TypeName   string // Java/Kotlin field type, e.g. "String", "Long"
	TypeFQN    string
	IsTableID  bool
}

// EntityMeta captures table and column metadata resolved from an Entity Java/Kotlin type.
type EntityMeta struct {
	Name      string
	FQN       string
	TableName string
	Columns   []ColumnMeta
}

// Condition represents one predicate in a SmartJPA WHERE clause.
type Condition struct {
	Combinator string // "", "AND", "OR"
	Field      ColumnMeta
	Op         Operator
	ParamNames []string // 0, 1, or 2 parameter names
}

// OrderClause represents one ORDER BY field and direction.
type OrderClause struct {
	Field ColumnMeta
	Desc  bool
}

// MethodParam describes one generated Mapper method parameter.
type MethodParam struct {
	Name       string
	TypeJava   string
	TypeKotlin string
	TypeFQN    string
	NeedsList  bool
}

// ParsedQuery represents a parsed SmartJPA method name ready for signature and SQL generation.
type ParsedQuery struct {
	MethodName      string
	Prefix          string
	Action          ActionKind
	Entity          EntityMeta
	UpdateFields    []ColumnMeta
	UpdateParams    []string
	Conditions      []Condition
	OrderBy         []OrderClause
	Params          []MethodParam
	ReturnJava      string
	ReturnKotlin    string
	NeedsListImport bool
	NeedsOptImport  bool
}

// ExtractEntityMeta builds SmartJPA table/column metadata from a Java/Kotlin Entity type.
func ExtractEntityMeta(jt *model.JavaType, cfg model.ProjectConfig) EntityMeta {
	if jt == nil {
		return EntityMeta{}
	}
	tableName := strings.TrimSpace(jt.TableName)
	if tableName == "" {
		tableName = cfg.TablePrefix + model.CamelToSnake(jt.Name)
	}
	var cols []ColumnMeta
	for _, f := range jt.Fields {
		if !f.Exist || f.Name == "" {
			continue
		}
		if f.Name == "serialVersionUID" {
			continue
		}
		colName := strings.TrimSpace(f.ColumnName)
		if colName == "" {
			colName = model.CamelToSnake(f.Name)
		}
		typeName := strings.TrimSpace(f.TypeName)
		if typeName == "" {
			typeName = "Object"
		}
		cols = append(cols, ColumnMeta{
			FieldName:  f.Name,
			PascalName: upperFirst(f.Name),
			ColumnName: colName,
			TypeName:   typeName,
			TypeFQN:    f.TypeFQN,
			IsTableID:  f.IsTableID || strings.EqualFold(f.Name, "id"),
		})
	}
	return EntityMeta{
		Name:      jt.Name,
		FQN:       jt.FQN,
		TableName: tableName,
		Columns:   cols,
	}
}

// ParseMethodName parses a SmartJPA method name against entity metadata.
func ParseMethodName(methodName string, entity EntityMeta) (*ParsedQuery, bool) {
	name := strings.TrimSpace(methodName)
	if name == "" || entity.Name == "" || len(entity.Columns) == 0 {
		return nil, false
	}

	q := &ParsedQuery{
		MethodName: name,
		Entity:     entity,
	}

	if name == "insertBatch" {
		q.Prefix = "insertBatch"
		q.Action = ActionInsertBatch
		q.Params = []MethodParam{{
			Name:       "list",
			TypeJava:   fmt.Sprintf("List<%s>", entity.Name),
			TypeKotlin: fmt.Sprintf("List<%s>", entity.Name),
			NeedsList:  true,
		}}
		q.ReturnJava = "int"
		q.ReturnKotlin = "Int"
		q.NeedsListImport = true
		return q, true
	}
	if name == "insertSelective" {
		q.Prefix = "insertSelective"
		q.Action = ActionInsertSelective
		paramName := lowerFirst(entity.Name)
		if paramName == "" {
			paramName = "entity"
		}
		q.Params = []MethodParam{{
			Name:       paramName,
			TypeJava:   entity.Name,
			TypeKotlin: entity.Name,
		}}
		q.ReturnJava = "int"
		q.ReturnKotlin = "Int"
		return q, true
	}

	// Match action prefix.
	rest := ""
	switch {
	case strings.HasPrefix(name, "selectBy"):
		q.Prefix, q.Action, rest = "selectBy", ActionSelect, strings.TrimPrefix(name, "selectBy")
	case strings.HasPrefix(name, "findBy"):
		q.Prefix, q.Action, rest = "findBy", ActionSelect, strings.TrimPrefix(name, "findBy")
	case strings.HasPrefix(name, "getBy"):
		q.Prefix, q.Action, rest = "getBy", ActionSelect, strings.TrimPrefix(name, "getBy")
	case strings.HasPrefix(name, "queryBy"):
		q.Prefix, q.Action, rest = "queryBy", ActionSelect, strings.TrimPrefix(name, "queryBy")
	case strings.HasPrefix(name, "countBy"):
		q.Prefix, q.Action, rest = "countBy", ActionCount, strings.TrimPrefix(name, "countBy")
	case strings.HasPrefix(name, "existsBy"):
		q.Prefix, q.Action, rest = "existsBy", ActionExists, strings.TrimPrefix(name, "existsBy")
	case strings.HasPrefix(name, "deleteBy"):
		q.Prefix, q.Action, rest = "deleteBy", ActionDelete, strings.TrimPrefix(name, "deleteBy")
	case strings.HasPrefix(name, "removeBy"):
		q.Prefix, q.Action, rest = "removeBy", ActionDelete, strings.TrimPrefix(name, "removeBy")
	case strings.HasPrefix(name, "update") && len(name) > len("update") && unicode.IsUpper(rune(name[len("update")])):
		q.Prefix, q.Action = "update", ActionUpdate
		afterUpdate := strings.TrimPrefix(name, "update")
		updFields, condRest, ok := parseUpdateTargets(afterUpdate, entity.Columns)
		if !ok || len(updFields) == 0 {
			return nil, false
		}
		q.UpdateFields = updFields
		rest = condRest
	default:
		return nil, false
	}

	// Split optional OrderBy clause (allowed on Select queries).
	var orderPart string
	if idx := findOrderBySplit(rest); idx >= 0 {
		if q.Action != ActionSelect {
			return nil, false
		}
		orderPart = rest[idx+len("OrderBy"):]
		rest = rest[:idx]
	}

	if rest == "" {
		return nil, false
	}
	conds, ok := parseConditions(rest, entity.Columns)
	if !ok || len(conds) == 0 {
		return nil, false
	}
	q.Conditions = conds

	if orderPart != "" {
		orders, ok := parseOrderBy(orderPart, entity.Columns)
		if !ok || len(orders) == 0 {
			return nil, false
		}
		q.OrderBy = orders
	}

	assignParamsAndReturnType(q)
	return q, true
}

func parseUpdateTargets(s string, cols []ColumnMeta) ([]ColumnMeta, string, bool) {
	var fields []ColumnMeta
	cur := s
	for {
		col, rem, ok := matchLeadingColumn(cur, cols)
		if !ok {
			return nil, "", false
		}
		fields = append(fields, col)
		cur = rem
		if strings.HasPrefix(cur, "By") && len(cur) > 2 {
			return fields, cur[2:], true
		}
		if strings.HasPrefix(cur, "And") && len(cur) > 3 {
			cur = cur[3:]
			continue
		}
		return nil, "", false
	}
}

func parseConditions(s string, cols []ColumnMeta) ([]Condition, bool) {
	var out []Condition
	cur := s
	combinator := ""
	for cur != "" {
		col, rem, ok := matchLeadingColumn(cur, cols)
		if !ok {
			return nil, false
		}
		op := OpEq
		for _, cand := range operatorList {
			cs := string(cand)
			if strings.HasPrefix(rem, cs) {
				after := rem[len(cs):]
				if after == "" || strings.HasPrefix(after, "And") || strings.HasPrefix(after, "Or") {
					op = cand
					rem = after
					break
				}
			}
		}
		out = append(out, Condition{
			Combinator: combinator,
			Field:      col,
			Op:         op,
		})
		if rem == "" {
			return out, true
		}
		switch {
		case strings.HasPrefix(rem, "And") && len(rem) > 3:
			combinator = "AND"
			cur = rem[3:]
		case strings.HasPrefix(rem, "Or") && len(rem) > 2:
			combinator = "OR"
			cur = rem[2:]
		default:
			return nil, false
		}
	}
	return out, len(out) > 0
}

func parseOrderBy(s string, cols []ColumnMeta) ([]OrderClause, bool) {
	var out []OrderClause
	cur := s
	for cur != "" {
		col, rem, ok := matchLeadingColumn(cur, cols)
		if !ok {
			return nil, false
		}
		desc := false
		switch {
		case strings.HasPrefix(rem, "Desc") && (len(rem) == 4 || unicode.IsUpper(rune(rem[4]))):
			desc = true
			rem = rem[4:]
		case strings.HasPrefix(rem, "Asc") && (len(rem) == 3 || unicode.IsUpper(rune(rem[3]))):
			desc = false
			rem = rem[3:]
		}
		out = append(out, OrderClause{Field: col, Desc: desc})
		if rem == "" {
			return out, true
		}
		if strings.HasPrefix(rem, "And") && len(rem) > 3 && unicode.IsUpper(rune(rem[3])) {
			cur = rem[3:]
		} else {
			cur = rem
		}
	}
	return out, len(out) > 0
}

func matchLeadingColumn(s string, cols []ColumnMeta) (ColumnMeta, string, bool) {
	// Longest PascalName match that ends at end-of-string or an uppercase boundary.
	bestIdx := -1
	bestLen := 0
	for i, c := range cols {
		pn := c.PascalName
		if len(pn) > bestLen && strings.HasPrefix(s, pn) {
			if len(s) == len(pn) || unicode.IsUpper(rune(s[len(pn)])) {
				bestIdx = i
				bestLen = len(pn)
			}
		}
	}
	if bestIdx < 0 {
		return ColumnMeta{}, "", false
	}
	return cols[bestIdx], s[bestLen:], true
}

func findOrderBySplit(s string) int {
	for i := 0; i <= len(s)-len("OrderBy"); i++ {
		if strings.HasPrefix(s[i:], "OrderBy") {
			if i == 0 || unicode.IsUpper(rune(s[i])) {
				after := i + len("OrderBy")
				if after < len(s) && unicode.IsUpper(rune(s[after])) {
					return i
				}
			}
		}
	}
	return -1
}

func assignParamsAndReturnType(q *ParsedQuery) {
	used := make(map[string]int)
	allocName := func(base string) string {
		if used[base] == 0 {
			used[base] = 1
			return base
		}
		used[base]++
		return fmt.Sprintf("%s%d", base, used[base])
	}

	// Update SET params come first.
	for _, f := range q.UpdateFields {
		pName := allocName(f.FieldName)
		q.UpdateParams = append(q.UpdateParams, pName)
		q.Params = append(q.Params, MethodParam{
			Name:       pName,
			TypeJava:   javaParamType(f.TypeName),
			TypeKotlin: kotlinParamType(f.TypeName),
			TypeFQN:    f.TypeFQN,
		})
	}

	// WHERE condition params.
	for i := range q.Conditions {
		c := &q.Conditions[i]
		jt := javaParamType(c.Field.TypeName)
		kt := kotlinParamType(c.Field.TypeName)
		switch c.Op {
		case OpIsNull, OpIsNotNull, OpTrue, OpFalse:
			// No parameters required.
		case OpBetween:
			p1 := allocName("begin" + c.Field.PascalName)
			p2 := allocName("end" + c.Field.PascalName)
			c.ParamNames = []string{p1, p2}
			q.Params = append(q.Params,
				MethodParam{Name: p1, TypeJava: jt, TypeKotlin: kt, TypeFQN: c.Field.TypeFQN},
				MethodParam{Name: p2, TypeJava: jt, TypeKotlin: kt, TypeFQN: c.Field.TypeFQN},
			)
		case OpIn, OpNotIn:
			pName := allocName(c.Field.FieldName + "List")
			c.ParamNames = []string{pName}
			boxed := boxedJavaType(jt)
			q.Params = append(q.Params, MethodParam{
				Name:       pName,
				TypeJava:   fmt.Sprintf("List<%s>", boxed),
				TypeKotlin: fmt.Sprintf("List<%s>", kt),
				TypeFQN:    c.Field.TypeFQN,
				NeedsList:  true,
			})
			q.NeedsListImport = true
		default:
			pName := allocName(c.Field.FieldName)
			c.ParamNames = []string{pName}
			q.Params = append(q.Params, MethodParam{
				Name:       pName,
				TypeJava:   jt,
				TypeKotlin: kt,
				TypeFQN:    c.Field.TypeFQN,
			})
		}
	}

	// Return type inference.
	switch q.Action {
	case ActionCount:
		q.ReturnJava = "long"
		q.ReturnKotlin = "Long"
	case ActionExists:
		q.ReturnJava = "boolean"
		q.ReturnKotlin = "Boolean"
	case ActionDelete, ActionUpdate, ActionInsertBatch, ActionInsertSelective:
		q.ReturnJava = "int"
		q.ReturnKotlin = "Int"
	case ActionSelect:
		// Single equality on primary key with getBy/findBy -> Optional<Entity> (Java) / Entity? (Kotlin).
		if len(q.Conditions) == 1 && q.Conditions[0].Op == OpEq && q.Conditions[0].Field.IsTableID &&
			(q.Prefix == "getBy" || q.Prefix == "findBy") {
			q.ReturnJava = fmt.Sprintf("Optional<%s>", q.Entity.Name)
			q.ReturnKotlin = q.Entity.Name + "?"
			q.NeedsOptImport = true
		} else {
			q.ReturnJava = fmt.Sprintf("List<%s>", q.Entity.Name)
			q.ReturnKotlin = fmt.Sprintf("List<%s>", q.Entity.Name)
			q.NeedsListImport = true
		}
	}
}

// RenderMethodSignature generates the Java or Kotlin Mapper method signature with @Param annotations.
func RenderMethodSignature(q *ParsedQuery, lang string) string {
	if q == nil {
		return ""
	}
	if strings.EqualFold(lang, "kotlin") {
		params := make([]string, 0, len(q.Params))
		for _, p := range q.Params {
			params = append(params, fmt.Sprintf(`@Param("%s") %s: %s`, p.Name, p.Name, p.TypeKotlin))
		}
		return fmt.Sprintf("fun %s(%s): %s", q.MethodName, strings.Join(params, ", "), q.ReturnKotlin)
	}
	params := make([]string, 0, len(q.Params))
	for _, p := range q.Params {
		params = append(params, fmt.Sprintf(`@Param("%s") %s %s`, p.Name, p.TypeJava, p.Name))
	}
	return fmt.Sprintf("%s %s(%s);", q.ReturnJava, q.MethodName, strings.Join(params, ", "))
}

// RenderSQL generates the dialect-aware MyBatis SQL body (may include <foreach>/<trim>/<if> dynamic tags).
func RenderSQL(q *ParsedQuery, dialect string) (sqlBody string, hasDynamicTags bool) {
	d := normalizeDialect(dialect)
	switch q.Action {
	case ActionSelect:
		cols := columnList(q.Entity.Columns)
		where, dyn := renderWhereClause(q.Conditions, d)
		var b strings.Builder
		b.WriteString("SELECT ")
		b.WriteString(cols)
		b.WriteString("\nFROM ")
		b.WriteString(q.Entity.TableName)
		if where != "" {
			b.WriteString("\nWHERE ")
			b.WriteString(where)
		}
		if len(q.OrderBy) > 0 {
			b.WriteString("\nORDER BY ")
			parts := make([]string, 0, len(q.OrderBy))
			for _, o := range q.OrderBy {
				dir := "ASC"
				if o.Desc {
					dir = "DESC"
				}
				parts = append(parts, o.Field.ColumnName+" "+dir)
			}
			b.WriteString(strings.Join(parts, ", "))
		}
		return b.String(), dyn

	case ActionCount:
		where, dyn := renderWhereClause(q.Conditions, d)
		var b strings.Builder
		b.WriteString("SELECT COUNT(*)\nFROM ")
		b.WriteString(q.Entity.TableName)
		if where != "" {
			b.WriteString("\nWHERE ")
			b.WriteString(where)
		}
		return b.String(), dyn

	case ActionExists:
		where, dyn := renderWhereClause(q.Conditions, d)
		var b strings.Builder
		switch d {
		case "oracle":
			b.WriteString("SELECT CASE WHEN EXISTS (\n    SELECT 1 FROM ")
			b.WriteString(q.Entity.TableName)
			if where != "" {
				b.WriteString(" WHERE ")
				b.WriteString(where)
			}
			b.WriteString("\n) THEN 1 ELSE 0 END FROM DUAL")
		default: // mysql, postgresql
			b.WriteString("SELECT CASE WHEN EXISTS (\n    SELECT 1 FROM ")
			b.WriteString(q.Entity.TableName)
			if where != "" {
				b.WriteString(" WHERE ")
				b.WriteString(where)
			}
			b.WriteString("\n) THEN 1 ELSE 0 END")
		}
		return b.String(), dyn

	case ActionDelete:
		where, dyn := renderWhereClause(q.Conditions, d)
		var b strings.Builder
		b.WriteString("DELETE FROM ")
		b.WriteString(q.Entity.TableName)
		if where != "" {
			b.WriteString("\nWHERE ")
			b.WriteString(where)
		}
		return b.String(), dyn

	case ActionUpdate:
		where, dyn := renderWhereClause(q.Conditions, d)
		setParts := make([]string, 0, len(q.UpdateFields))
		for i, f := range q.UpdateFields {
			setParts = append(setParts, fmt.Sprintf("%s = #{%s}", f.ColumnName, q.UpdateParams[i]))
		}
		var b strings.Builder
		b.WriteString("UPDATE ")
		b.WriteString(q.Entity.TableName)
		b.WriteString("\nSET ")
		b.WriteString(strings.Join(setParts, ", "))
		if where != "" {
			b.WriteString("\nWHERE ")
			b.WriteString(where)
		}
		return b.String(), dyn

	case ActionInsertBatch:
		cols := make([]string, 0, len(q.Entity.Columns))
		vals := make([]string, 0, len(q.Entity.Columns))
		for _, c := range q.Entity.Columns {
			cols = append(cols, c.ColumnName)
			vals = append(vals, fmt.Sprintf("#{item.%s}", c.FieldName))
		}
		colCSV := strings.Join(cols, ", ")
		valCSV := strings.Join(vals, ", ")
		if d == "oracle" {
			return fmt.Sprintf(
				"INSERT ALL\n<foreach collection=\"list\" item=\"item\">\n    INTO %s (%s) VALUES (%s)\n</foreach>\nSELECT 1 FROM DUAL",
				q.Entity.TableName, colCSV, valCSV,
			), true
		}
		return fmt.Sprintf(
			"INSERT INTO %s (%s)\nVALUES\n<foreach collection=\"list\" item=\"item\" separator=\",\">\n    (%s)\n</foreach>",
			q.Entity.TableName, colCSV, valCSV,
		), true

	case ActionInsertSelective:
		prefix := q.Params[0].Name + "."
		var colIfs, valIfs strings.Builder
		for _, c := range q.Entity.Columns {
			colIfs.WriteString(fmt.Sprintf("    <if test=\"%s%s != null\">%s,</if>\n", prefix, c.FieldName, c.ColumnName))
			valIfs.WriteString(fmt.Sprintf("    <if test=\"%s%s != null\">#{%s%s},</if>\n", prefix, c.FieldName, prefix, c.FieldName))
		}
		return fmt.Sprintf(
			"INSERT INTO %s\n<trim prefix=\"(\" suffix=\")\" suffixOverrides=\",\">\n%s</trim>\n<trim prefix=\"VALUES (\" suffix=\")\" suffixOverrides=\",\">\n%s</trim>",
			q.Entity.TableName, colIfs.String(), valIfs.String(),
		), true
	}
	return "", false
}

func renderWhereClause(conds []Condition, dialect string) (string, bool) {
	var b strings.Builder
	hasDynamic := false
	for i, c := range conds {
		if i > 0 {
			b.WriteString("\n    ")
			b.WriteString(c.Combinator)
			b.WriteByte(' ')
		}
		expr, dyn := renderConditionExpr(c, dialect)
		if dyn {
			hasDynamic = true
		}
		b.WriteString(expr)
	}
	return b.String(), hasDynamic
}

func renderConditionExpr(c Condition, dialect string) (string, bool) {
	col := c.Field.ColumnName
	switch c.Op {
	case OpEq:
		return fmt.Sprintf("%s = #{%s}", col, c.ParamNames[0]), false
	case OpIn:
		return fmt.Sprintf(
			"%s IN\n    <foreach collection=\"%s\" item=\"item\" open=\"(\" separator=\",\" close=\")\">#{item}</foreach>",
			col, c.ParamNames[0],
		), true
	case OpNotIn:
		return fmt.Sprintf(
			"%s NOT IN\n    <foreach collection=\"%s\" item=\"item\" open=\"(\" separator=\",\" close=\")\">#{item}</foreach>",
			col, c.ParamNames[0],
		), true
	case OpBetween:
		return fmt.Sprintf("%s BETWEEN #{%s} AND #{%s}", col, c.ParamNames[0], c.ParamNames[1]), false
	case OpLike:
		return fmt.Sprintf("%s LIKE #{%s}", col, c.ParamNames[0]), false
	case OpNotLike:
		return fmt.Sprintf("%s NOT LIKE #{%s}", col, c.ParamNames[0]), false
	case OpStartingWith:
		if dialect == "mysql" {
			return fmt.Sprintf("%s LIKE CONCAT(#{%s}, '%%')", col, c.ParamNames[0]), false
		}
		return fmt.Sprintf("%s LIKE (#{%s} || '%%')", col, c.ParamNames[0]), false
	case OpEndingWith:
		if dialect == "mysql" {
			return fmt.Sprintf("%s LIKE CONCAT('%%', #{%s})", col, c.ParamNames[0]), false
		}
		return fmt.Sprintf("%s LIKE ('%%' || #{%s})", col, c.ParamNames[0]), false
	case OpContaining:
		if dialect == "mysql" {
			return fmt.Sprintf("%s LIKE CONCAT('%%', #{%s}, '%%')", col, c.ParamNames[0]), false
		}
		return fmt.Sprintf("%s LIKE ('%%' || #{%s} || '%%')", col, c.ParamNames[0]), false
	case OpIsNull:
		return fmt.Sprintf("%s IS NULL", col), false
	case OpIsNotNull:
		return fmt.Sprintf("%s IS NOT NULL", col), false
	case OpGreaterThan:
		return fmt.Sprintf("%s &gt; #{%s}", col, c.ParamNames[0]), false
	case OpLessThan:
		return fmt.Sprintf("%s &lt; #{%s}", col, c.ParamNames[0]), false
	case OpGreaterThanEqual:
		return fmt.Sprintf("%s &gt;= #{%s}", col, c.ParamNames[0]), false
	case OpLessThanEqual:
		return fmt.Sprintf("%s &lt;= #{%s}", col, c.ParamNames[0]), false
	case OpTrue:
		if dialect == "oracle" {
			return fmt.Sprintf("%s = 1", col), false
		}
		return fmt.Sprintf("%s = TRUE", col), false
	case OpFalse:
		if dialect == "oracle" {
			return fmt.Sprintf("%s = 0", col), false
		}
		return fmt.Sprintf("%s = FALSE", col), false
	default:
		return fmt.Sprintf("%s = #{%s}", col, c.ParamNames[0]), false
	}
}

// RenderXMLStatement renders a complete <select|insert|update|delete> XML element.
func RenderXMLStatement(q *ParsedQuery, dialect string) (tag string, snippet string) {
	tag = xmlTagForAction(q.Action)
	attrs := fmt.Sprintf(`id="%s"`, escapeXMLAttr(q.MethodName))
	switch q.Action {
	case ActionSelect:
		attrs += fmt.Sprintf(` resultType="%s"`, escapeXMLAttr(q.Entity.FQN))
	case ActionCount:
		attrs += ` resultType="java.lang.Long"`
	case ActionExists:
		attrs += ` resultType="java.lang.Boolean"`
	}
	sqlBody, _ := RenderSQL(q, dialect)
	indented := indentLines(sqlBody, "        ")
	return tag, fmt.Sprintf("    <%s %s>\n%s\n    </%s>", tag, attrs, indented, tag)
}

// RenderAnnotationSQL renders @Select/@Update/@Delete/@Insert annotation code for Java or Kotlin.
func RenderAnnotationSQL(q *ParsedQuery, dialect, lang string, jdk17TextBlock bool) (annoName string, code string) {
	annoName = annotationNameForAction(q.Action)
	sqlBody, hasDynamic := RenderSQL(q, dialect)
	// For non-dynamic plain annotation SQL, decode XML entities (&lt;, &gt;) back to < / >.
	if !hasDynamic {
		sqlBody = strings.ReplaceAll(sqlBody, "&gt;", ">")
		sqlBody = strings.ReplaceAll(sqlBody, "&lt;", "<")
	} else {
		sqlBody = "<script>\n" + indentLines(sqlBody, "    ") + "\n</script>"
	}

	isKotlin := strings.EqualFold(lang, "kotlin")
	if isKotlin || jdk17TextBlock {
		body := sqlBody
		if isKotlin {
			// Escape '$' (Kotlin string template) and triple quotes inside raw strings.
			body = strings.ReplaceAll(body, "$", "${'$'}")
			body = strings.ReplaceAll(body, `"""`, `${"\"\"\""}`)
		} else {
			// Escape triple quotes inside Java 17 text blocks.
			body = strings.ReplaceAll(body, `"""`, `\"""`)
		}
		var b strings.Builder
		b.WriteString("    @")
		b.WriteString(annoName)
		b.WriteString("(\"\"\"\n")
		b.WriteString(indentLines(body, "        "))
		b.WriteString("\n        \"\"\")")
		return annoName, b.String()
	}

	lines := strings.Split(sqlBody, "\n")
	if len(lines) == 1 {
		return annoName, fmt.Sprintf("    @%s(%q)", annoName, lines[0])
	}
	var b strings.Builder
	b.WriteString("    @")
	b.WriteString(annoName)
	b.WriteString("({\n")
	for i, ln := range lines {
		b.WriteString("        ")
		b.WriteString(fmt.Sprintf("%q", ln))
		if i < len(lines)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("    })")
	return annoName, b.String()
}

// Complete provides chained SmartJPA method-name completion inside Java/Kotlin Mapper interfaces.
func Complete(store *index.Store, req pluginapi.CompletionProviderRequest, settings model.Settings) pluginapi.CompletionProviderResponse {
	norm := index.NormalizePath(req.Path)
	lower := strings.ToLower(norm)
	isJava := strings.HasSuffix(lower, ".java") || req.LanguageID == "java"
	isKotlin := strings.HasSuffix(lower, ".kt") || req.LanguageID == "kotlin"
	if !isJava && !isKotlin {
		return pluginapi.CompletionProviderResponse{}
	}
	jf := javaparser.Parse(norm, req.Text)
	if jf == nil {
		return pluginapi.CompletionProviderResponse{}
	}

	li := model.NewLineIndex(req.Text)
	cursorOff := li.PosToOffset(req.Line, req.Column)

	// Find enclosing Mapper or IService interface containing cursor.
	var targetMapper *model.JavaType
	for _, jt := range jf.Types {
		if jt.Kind != "interface" {
			continue
		}
		if !jt.DeclRange.Contains(req.Line, req.Column) {
			continue
		}
		if store.IsMapper(jt.FQN) || jt.HasMapperAnno || jt.ExtendsBaseMP || jt.ExtendsIService {
			targetMapper = jt
			break
		}
	}
	if targetMapper == nil {
		return pluginapi.CompletionProviderResponse{}
	}

	entityType := store.ResolveEntityForMapper(targetMapper)
	if entityType == nil {
		return pluginapi.CompletionProviderResponse{}
	}
	entity := ExtractEntityMeta(entityType, store.ProjectConfig())
	if len(entity.Columns) == 0 {
		return pluginapi.CompletionProviderResponse{}
	}

	// Ensure cursor sits directly in the interface member declaration slot:
	// skip comments, annotations, method bodies, parameter lists, and interface header before '{'.
	if !isInterfaceMemberDeclContext(req.Text, li, targetMapper, cursorOff) {
		return pluginapi.CompletionProviderResponse{}
	}

	// Extract identifier prefix immediately before cursor.
	tokStart := cursorOff
	for tokStart > 0 && isIdentByte(req.Text[tokStart-1]) {
		tokStart--
	}
	prefix := req.Text[tokStart:cursorOff]
	replaceRange := li.RangeFromOffsets(tokStart, cursorOff).ToEditorRange()
	lang := "java"
	if isKotlin {
		lang = "kotlin"
	}

	// Detect if user already typed a return type or Kotlin 'fun ' before the method name on this line.
	hasLeadingDecl := hasLeadingMethodDeclOnLine(req.Text, tokStart)

	items := suggestChainedItems(prefix, entity, lang, settings.SQLDialect, replaceRange, hasLeadingDecl)
	return pluginapi.CompletionProviderResponse{Items: items}
}

func isInterfaceMemberDeclContext(text string, li *model.LineIndex, jt *model.JavaType, cursorOff int) bool {
	declStart := li.PosToOffset(jt.DeclRange.Start.Line, jt.DeclRange.Start.Column)
	if cursorOff <= declStart || cursorOff > len(text) {
		return false
	}
	// Find opening '{' of the interface body.
	bodyOpen := strings.IndexByte(text[declStart:], '{')
	if bodyOpen < 0 {
		return false
	}
	bodyStart := declStart + bodyOpen + 1
	if cursorOff < bodyStart {
		return false
	}
	// Walk from bodyStart to cursorOff tracking comments, strings, braces, parens, and annotations.
	braceDepth := 0
	parenDepth := 0
	inLineComment := false
	inBlockComment := false
	inString := byte(0)
	for i := bodyStart; i < cursorOff; i++ {
		ch := text[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < cursorOff && text[i+1] == '/' {
				i++
				inBlockComment = false
			}
			continue
		}
		if inString != 0 {
			if ch == '\\' && i+1 < cursorOff {
				i++
				continue
			}
			if ch == inString {
				inString = 0
			}
			continue
		}
		if ch == '/' && i+1 < cursorOff && text[i+1] == '/' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < cursorOff && text[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inString = ch
			continue
		}
		switch ch {
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		}
	}
	if inLineComment || inBlockComment || inString != 0 || braceDepth > 0 || parenDepth > 0 {
		return false
	}
	// Reject if current line starts with '@' (typing an annotation like @Select / @Mapper).
	lineStart := cursorOff
	for lineStart > 0 && text[lineStart-1] != '\n' {
		lineStart--
	}
	linePrefix := strings.TrimSpace(text[lineStart:cursorOff])
	if strings.HasPrefix(linePrefix, "@") {
		return false
	}
	return true
}

func hasLeadingMethodDeclOnLine(text string, tokStart int) bool {
	lineStart := tokStart
	for lineStart > 0 && text[lineStart-1] != '\n' {
		lineStart--
	}
	beforeTok := strings.TrimSpace(text[lineStart:tokStart])
	return beforeTok != ""
}

func suggestChainedItems(prefix string, entity EntityMeta, lang, dialect string, rr pluginapi.EditorRange, hasLeadingDecl bool) []pluginapi.CompletionItem {
	var out []pluginapi.CompletionItem
	seen := make(map[string]bool)
	add := func(label, insertText, detail, doc, kind, sortKey string) {
		if label == "" || seen[label] {
			return
		}
		seen[label] = true
		r := rr
		out = append(out, pluginapi.CompletionItem{
			Label:         label,
			InsertText:    insertText,
			Detail:        detail,
			Documentation: doc,
			Kind:          kind,
			SortText:      sortKey,
			ReplaceRange:  &r,
		})
	}

	// 1. If prefix already parses as a complete SmartJPA query, offer signature expansion first
	// (only methodName(params) if return type / 'fun' is already present on the line).
	if q, ok := ParseMethodName(prefix, entity); ok {
		sig := RenderMethodSignature(q, lang)
		insert := sig
		if hasLeadingDecl {
			insert = renderMethodNameAndParams(q, lang)
		}
		sqlPreview, _ := RenderSQL(q, dialect)
		add(sig, insert, fmt.Sprintf("SmartJPA (%s)", entity.TableName), "```sql\n"+sqlPreview+"\n```", "method", "00_"+prefix)
	}

	// 2. Starter prefixes (when prefix is empty or partially matches a starter).
	pl := strings.ToLower(prefix)
	for _, st := range actionStarters {
		if pl == "" || strings.HasPrefix(strings.ToLower(st.prefix), pl) {
			insert := st.prefix
			if st.action == ActionInsertBatch || st.action == ActionInsertSelective {
				if q, ok := ParseMethodName(st.prefix, entity); ok {
					if hasLeadingDecl {
						insert = renderMethodNameAndParams(q, lang)
					} else {
						insert = RenderMethodSignature(q, lang)
					}
				}
			}
			add(st.prefix, insert, st.detail, "", "keyword", "10_"+st.prefix)
		}
	}

	// 3. Chained state machine after a recognized prefix.
	chainItems := nextChainedTokens(prefix, entity)
	for _, ci := range chainItems {
		add(ci.full, ci.full, ci.detail, "", ci.kind, ci.sortKey)
	}

	slices.SortFunc(out, func(a, b pluginapi.CompletionItem) int {
		if a.SortText != b.SortText {
			return strings.Compare(a.SortText, b.SortText)
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out
}

type chainCandidate struct {
	full    string
	detail  string
	kind    string
	sortKey string
}

func nextChainedTokens(prefix string, entity EntityMeta) []chainCandidate {
	var out []chainCandidate
	addFields := func(base, partial string) {
		pLower := strings.ToLower(partial)
		for _, c := range entity.Columns {
			if pLower == "" || strings.HasPrefix(strings.ToLower(c.PascalName), pLower) {
				out = append(out, chainCandidate{
					full:    base + c.PascalName,
					detail:  fmt.Sprintf("column %s (%s)", c.ColumnName, c.TypeName),
					kind:    "field",
					sortKey: "20_" + c.PascalName,
				})
			}
		}
	}
	addWords := func(base, partial string, words []string, detail, kind, sortPfx string) {
		pLower := strings.ToLower(partial)
		for _, w := range words {
			if pLower == "" || strings.HasPrefix(strings.ToLower(w), pLower) {
				out = append(out, chainCandidate{
					full:    base + w,
					detail:  detail,
					kind:    kind,
					sortKey: sortPfx + w,
				})
			}
		}
	}

	// Handle update<Fields>By<Conditions>
	if strings.HasPrefix(prefix, "update") && len(prefix) >= len("update") {
		rest := prefix[len("update"):]
		if rest == "" {
			addFields("update", "")
			return out
		}
		// Walk update target fields until "By" or partial tail.
		pos := len("update")
		cur := rest
		inWhere := false
		for {
			col, rem, ok := matchLeadingColumn(cur, entity.Columns)
			if !ok {
				addFields(prefix[:pos], cur)
				return out
			}
			pos += len(col.PascalName)
			cur = rem
			if cur == "" {
				addWords(prefix[:pos], "", []string{"By", "And"}, "SmartJPA update clause", "keyword", "25_")
				return out
			}
			if strings.HasPrefix(cur, "By") {
				pos += 2
				cur = cur[2:]
				inWhere = true
				break
			}
			if strings.HasPrefix(cur, "And") {
				pos += 3
				cur = cur[3:]
				if cur == "" {
					addFields(prefix[:pos], "")
					return out
				}
				continue
			}
			// Partial "By" or "And"
			addWords(prefix[:pos], cur, []string{"By", "And"}, "SmartJPA update clause", "keyword", "25_")
			return out
		}
		if inWhere {
			return nextWhereTokens(prefix[:pos], cur, false, entity)
		}
	}

	// Handle *By prefixes.
	for _, st := range actionStarters {
		if st.action == ActionUpdate || st.action == ActionInsertBatch || st.action == ActionInsertSelective {
			continue
		}
		if strings.HasPrefix(prefix, st.prefix) {
			allowOrder := st.action == ActionSelect
			return nextWhereTokens(st.prefix, prefix[len(st.prefix):], allowOrder, entity)
		}
	}
	return nil
}

func nextWhereTokens(basePrefix, rest string, allowOrderBy bool, entity EntityMeta) []chainCandidate {
	var out []chainCandidate
	addFields := func(base, partial string) {
		pLower := strings.ToLower(partial)
		for _, c := range entity.Columns {
			if pLower == "" || strings.HasPrefix(strings.ToLower(c.PascalName), pLower) {
				out = append(out, chainCandidate{
					full:    base + c.PascalName,
					detail:  fmt.Sprintf("column %s (%s)", c.ColumnName, c.TypeName),
					kind:    "field",
					sortKey: "20_" + c.PascalName,
				})
			}
		}
	}
	addWords := func(base, partial string, words []string, detail, kind, sortPfx string) {
		pLower := strings.ToLower(partial)
		for _, w := range words {
			if pLower == "" || strings.HasPrefix(strings.ToLower(w), pLower) {
				out = append(out, chainCandidate{
					full:    base + w,
					detail:  detail,
					kind:    kind,
					sortKey: sortPfx + w,
				})
			}
		}
	}

	if rest == "" {
		addFields(basePrefix, "")
		return out
	}

	// Check if OrderBy already began.
	if allowOrderBy {
		if idx := strings.Index(rest, "OrderBy"); idx >= 0 {
			orderBase := basePrefix + rest[:idx+len("OrderBy")]
			orderRest := rest[idx+len("OrderBy"):]
			return nextOrderByTokens(orderBase, orderRest, entity)
		}
	}

	opNames := make([]string, 0, len(operatorList))
	for _, op := range operatorList {
		opNames = append(opNames, string(op))
	}

	curBase := basePrefix
	cur := rest
	for {
		col, rem, ok := matchLeadingColumn(cur, entity.Columns)
		if !ok {
			addFields(curBase, cur)
			return out
		}
		curBase += col.PascalName
		cur = rem
		if cur == "" {
			addWords(curBase, "", opNames, "SmartJPA operator", "operator", "30_")
			comb := []string{"And", "Or"}
			if allowOrderBy {
				comb = append(comb, "OrderBy")
			}
			addWords(curBase, "", comb, "SmartJPA combinator", "keyword", "25_")
			return out
		}

		// Try matching a complete operator.
		matchedOp := false
		for _, op := range operatorList {
			os := string(op)
			if strings.HasPrefix(cur, os) {
				after := cur[len(os):]
				if after == "" || unicode.IsUpper(rune(after[0])) {
					curBase += os
					cur = after
					matchedOp = true
					break
				}
			}
		}

		if cur == "" {
			comb := []string{"And", "Or"}
			if allowOrderBy {
				comb = append(comb, "OrderBy")
			}
			addWords(curBase, "", comb, "SmartJPA combinator", "keyword", "25_")
			return out
		}
		if strings.HasPrefix(cur, "And") {
			curBase += "And"
			cur = cur[3:]
			if cur == "" {
				addFields(curBase, "")
				return out
			}
			continue
		}
		if strings.HasPrefix(cur, "Or") && !strings.HasPrefix(cur, "Order") {
			curBase += "Or"
			cur = cur[2:]
			if cur == "" {
				addFields(curBase, "")
				return out
			}
			continue
		}

		// Partial operator or combinator.
		if !matchedOp {
			addWords(curBase, cur, opNames, "SmartJPA operator", "operator", "30_")
		}
		comb := []string{"And", "Or"}
		if allowOrderBy {
			comb = append(comb, "OrderBy")
		}
		addWords(curBase, cur, comb, "SmartJPA combinator", "keyword", "25_")
		return out
	}
}

func nextOrderByTokens(base, rest string, entity EntityMeta) []chainCandidate {
	var out []chainCandidate
	addFields := func(b, partial string) {
		pLower := strings.ToLower(partial)
		for _, c := range entity.Columns {
			if pLower == "" || strings.HasPrefix(strings.ToLower(c.PascalName), pLower) {
				out = append(out, chainCandidate{
					full:    b + c.PascalName,
					detail:  fmt.Sprintf("order by %s", c.ColumnName),
					kind:    "field",
					sortKey: "20_" + c.PascalName,
				})
			}
		}
	}
	if rest == "" {
		addFields(base, "")
		return out
	}
	curBase := base
	cur := rest
	for {
		col, rem, ok := matchLeadingColumn(cur, entity.Columns)
		if !ok {
			addFields(curBase, cur)
			return out
		}
		curBase += col.PascalName
		cur = rem
		if cur == "" {
			out = append(out,
				chainCandidate{full: curBase + "Asc", detail: "ORDER BY ASC", kind: "keyword", sortKey: "25_Asc"},
				chainCandidate{full: curBase + "Desc", detail: "ORDER BY DESC", kind: "keyword", sortKey: "25_Desc"},
			)
			return out
		}
		if strings.HasPrefix(cur, "Asc") && (len(cur) == 3 || unicode.IsUpper(rune(cur[3]))) {
			curBase += "Asc"
			cur = cur[3:]
			if cur == "" {
				addFields(curBase, "")
				return out
			}
			continue
		}
		if strings.HasPrefix(cur, "Desc") && (len(cur) == 4 || unicode.IsUpper(rune(cur[4]))) {
			curBase += "Desc"
			cur = cur[4:]
			if cur == "" {
				addFields(curBase, "")
				return out
			}
			continue
		}
		pLower := strings.ToLower(cur)
		for _, dir := range []string{"Asc", "Desc"} {
			if strings.HasPrefix(strings.ToLower(dir), pLower) {
				out = append(out, chainCandidate{
					full:    curBase + dir,
					detail:  "ORDER BY " + strings.ToUpper(dir),
					kind:    "keyword",
					sortKey: "25_" + dir,
				})
			}
		}
		return out
	}
}

// CodeActions returns SmartJPA Quick Fixes / CodeActions for the cursor inside a Java/Kotlin Mapper.
func CodeActions(store *index.Store, jf *model.JavaFile, req pluginapi.CodeActionProviderRequest, settings model.Settings) []pluginapi.CodeAction {
	if jf == nil {
		return nil
	}
	msg := i18n.New(settings.Locale)
	trusted := store.Trusted()
	line := req.Range.Start.Line
	col := req.Range.Start.Column

	for _, jt := range jf.Types {
		if jt.Kind != "interface" || !jt.DeclRange.Contains(line, col) {
			continue
		}
		// Only Mapper interfaces (not IService<Entity> service interfaces) receive Mapper XML / @Select generation.
		isMapper := store.IsMapper(jt.FQN) || jt.HasMapperAnno || jt.ExtendsBaseMP
		if !isMapper {
			continue
		}
		entityType := store.ResolveEntityForMapper(jt)
		if entityType == nil {
			continue
		}
		entity := ExtractEntityMeta(entityType, store.ProjectConfig())
		if len(entity.Columns) == 0 {
			continue
		}

		// Case A: cursor is on a parsed method declaration.
		var activeMethod *model.JavaMethod
		for i := range jt.Methods {
			if jt.Methods[i].DeclRange.Contains(line, col) {
				activeMethod = &jt.Methods[i]
				break
			}
		}

		var q *ParsedQuery
		var replaceDeclRange *model.Range
		var isStubLine bool

		if activeMethod != nil {
			if !activeMethod.RequiresXMLStatement() {
				continue
			}
			parsed, ok := ParseMethodName(activeMethod.Name, entity)
			if !ok {
				continue
			}
			q = parsed
			r := activeMethod.DeclRange
			replaceDeclRange = &r
		} else {
			// Case B: cursor is on a bare stub line like "    selectByUserNameAndAgeGreaterThan"
			token, stubRange := extractStubMethodTokenOnLine(jf.Text, line)
			if token == "" {
				continue
			}
			parsed, ok := ParseMethodName(token, entity)
			if !ok {
				continue
			}
			q = parsed
			r := stubRange
			replaceDeclRange = &r
			isStubLine = true
		}

		preferAnnotation := strings.EqualFold(strings.TrimSpace(settings.SmartJPAMode), "annotation")
		xmlEdit := buildSmartJPAXMLEdit(store, jf, jt, q, replaceDeclRange, isStubLine, settings)
		annoName, annoEdit := buildSmartJPAAnnotationEdit(jf, jt, q, replaceDeclRange, isStubLine, settings)

		var actions []pluginapi.CodeAction
		if xmlEdit != nil {
			act := pluginapi.CodeAction{
				ID:        ActionIDGenerateXML,
				Title:     msg.ActionSmartJPAGenerateXML(q.MethodName),
				Kind:      pluginapi.CodeActionKindQuickFix,
				Preferred: !preferAnnotation,
			}
			if trusted {
				act.Edit = xmlEdit
			} else {
				act.CommandPayload = PayloadRestricted
			}
			actions = append(actions, act)
		}
		if annoEdit != nil {
			act := pluginapi.CodeAction{
				ID:        ActionIDGenerateAnnotation,
				Title:     msg.ActionSmartJPAGenerateAnnotation(annoName, q.MethodName),
				Kind:      pluginapi.CodeActionKindRefactor,
				Preferred: preferAnnotation,
			}
			if trusted {
				act.Edit = annoEdit
			} else {
				act.CommandPayload = PayloadRestricted
			}
			actions = append(actions, act)
		}
		if preferAnnotation && len(actions) == 2 {
			actions[0], actions[1] = actions[1], actions[0]
		}
		return actions
	}
	return nil
}

// BuildCommand builds an ApplyWorkspaceEditRequest for the SmartJPA generate command.
func BuildCommand(store *index.Store, doc *pluginapi.EditorDocumentSnapshot, settings model.Settings) (*pluginapi.ApplyWorkspaceEditRequest, string) {
	if doc == nil || doc.Path == "" {
		return nil, ""
	}
	norm := index.NormalizePath(doc.Path)
	jf := javaparser.Parse(norm, doc.Text)
	actions := CodeActions(store, jf, pluginapi.CodeActionProviderRequest{
		Phase:      pluginapi.CodeActionPhaseProvide,
		Path:       doc.Path,
		LanguageID: doc.LanguageID,
		Version:    doc.Version,
		Range: pluginapi.EditorRange{
			Start: doc.Caret,
			End:   doc.Caret,
		},
		Text: doc.Text,
	}, settings)
	for _, act := range actions {
		if act.Edit != nil {
			return &pluginapi.ApplyWorkspaceEditRequest{
				Title:       act.Title,
				CreateFiles: act.Edit.CreateFiles,
				Edits:       act.Edit.Edits,
				OpenFirst:   true,
			}, act.Title
		}
	}
	return nil, ""
}

func buildSmartJPAXMLEdit(
	store *index.Store,
	jf *model.JavaFile,
	mapper *model.JavaType,
	q *ParsedQuery,
	declRange *model.Range,
	isStubLine bool,
	settings model.Settings,
) *pluginapi.WorkspaceEdit {
	wsEdit := &pluginapi.WorkspaceEdit{
		Edits: make(map[string][]pluginapi.LanguageTextEdit),
	}

	// Update/expand Java or Kotlin signature and imports.
	sig := RenderMethodSignature(q, jf.Language)
	javaEdits := buildMissingImports(jf, q, "")
	if declRange != nil {
		newText := sig
		if isStubLine {
			newText = "    " + sig
		}
		javaEdits = append(javaEdits, pluginapi.LanguageTextEdit{
			StartLine:   declRange.Start.Line,
			StartColumn: declRange.Start.Column,
			EndLine:     declRange.End.Line,
			EndColumn:   declRange.End.Column,
			NewText:     newText,
		})
	}
	if len(javaEdits) > 0 {
		wsEdit.Edits[jf.FilePath] = javaEdits
	}

	// Skip appending duplicate XML statement if an XML statement with the same ID already exists.
	if len(store.StatementsForMethod(mapper.FQN, q.MethodName)) > 0 {
		if len(wsEdit.Edits) == 0 {
			return nil
		}
		return wsEdit
	}

	// Insert into existing XML (preferring <MapperName>.xml when multiple XMLs share a namespace) or create new *Mapper.xml.
	_, stmtSnippet := RenderXMLStatement(q, settings.SQLDialect)
	xmls := store.XMLsForNamespace(mapper.FQN)
	if len(xmls) > 0 {
		xm := xmls[0]
		preferredBase := mapper.Name + ".xml"
		for _, cand := range xmls {
			if strings.EqualFold(path.Base(cand.FilePath), preferredBase) {
				xm = cand
				break
			}
		}
		pos := xm.CloseTagPos
		insertText := stmtSnippet + "\n"
		// If </mapper> is missing (CloseTagOffset at EOF), append closing </mapper> cleanly.
		if xm.CloseTagOffset >= len(xm.Text) {
			prefixNL := ""
			if len(xm.Text) > 0 && !strings.HasSuffix(xm.Text, "\n") {
				prefixNL = "\n"
			}
			insertText = prefixNL + stmtSnippet + "\n</mapper>\n"
		}
		wsEdit.Edits[xm.FilePath] = append(wsEdit.Edits[xm.FilePath], pluginapi.LanguageTextEdit{
			StartLine:   pos.Line,
			StartColumn: pos.Column,
			EndLine:     pos.Line,
			EndColumn:   pos.Column,
			NewText:     insertText,
		})
		return wsEdit
	}

	xmlPath := store.DefaultXMLPathForMapper(mapper, settings.DefaultXMLDir)
	if xmlPath == "" {
		return nil
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE mapper PUBLIC "-//mybatis.org//DTD Mapper 3.0//EN" "http://mybatis.org/dtd/mybatis-3-mapper.dtd">` + "\n")
	b.WriteString(fmt.Sprintf(`<mapper namespace="%s">`+"\n\n", escapeXMLAttr(mapper.FQN)))
	b.WriteString(stmtSnippet)
	b.WriteString("\n</mapper>\n")
	wsEdit.CreateFiles = append(wsEdit.CreateFiles, pluginapi.WorkspaceCreateFile{
		Path:             xmlPath,
		Text:             b.String(),
		OverwriteIfEmpty: true,
	})
	return wsEdit
}

func buildSmartJPAAnnotationEdit(
	jf *model.JavaFile,
	_ *model.JavaType,
	q *ParsedQuery,
	declRange *model.Range,
	isStubLine bool,
	settings model.Settings,
) (string, *pluginapi.WorkspaceEdit) {
	annoName, annoCode := RenderAnnotationSQL(q, settings.SQLDialect, jf.Language, settings.JDK17TextBlock)
	sig := RenderMethodSignature(q, jf.Language)
	javaEdits := buildMissingImports(jf, q, annoName)
	if declRange != nil {
		replacement := strings.TrimPrefix(annoCode, "    ") + "\n    " + sig
		if isStubLine {
			replacement = annoCode + "\n    " + sig
		}
		javaEdits = append(javaEdits, pluginapi.LanguageTextEdit{
			StartLine:   declRange.Start.Line,
			StartColumn: declRange.Start.Column,
			EndLine:     declRange.End.Line,
			EndColumn:   declRange.End.Column,
			NewText:     replacement,
		})
	}
	if len(javaEdits) == 0 {
		return annoName, nil
	}
	return annoName, &pluginapi.WorkspaceEdit{
		Edits: map[string][]pluginapi.LanguageTextEdit{
			jf.FilePath: javaEdits,
		},
	}
}

func renderMethodNameAndParams(q *ParsedQuery, lang string) string {
	if strings.EqualFold(lang, "kotlin") {
		params := make([]string, 0, len(q.Params))
		for _, p := range q.Params {
			params = append(params, fmt.Sprintf(`@Param("%s") %s: %s`, p.Name, p.Name, p.TypeKotlin))
		}
		return fmt.Sprintf("%s(%s): %s", q.MethodName, strings.Join(params, ", "), q.ReturnKotlin)
	}
	params := make([]string, 0, len(q.Params))
	for _, p := range q.Params {
		params = append(params, fmt.Sprintf(`@Param("%s") %s %s`, p.Name, p.TypeJava, p.Name))
	}
	return fmt.Sprintf("%s(%s);", q.MethodName, strings.Join(params, ", "))
}

var wellKnownJavaTypeFQNs = map[string]string{
	"BigDecimal":    "java.math.BigDecimal",
	"BigInteger":    "java.math.BigInteger",
	"LocalDateTime": "java.time.LocalDateTime",
	"LocalDate":     "java.time.LocalDate",
	"LocalTime":     "java.time.LocalTime",
	"Instant":       "java.time.Instant",
	"OffsetDateTime": "java.time.OffsetDateTime",
	"ZonedDateTime": "java.time.ZonedDateTime",
	"Date":          "java.util.Date",
	"UUID":          "java.util.UUID",
}

func buildMissingImports(jf *model.JavaFile, q *ParsedQuery, sqlAnno string) []pluginapi.LanguageTextEdit {
	needed := []string{}
	addNeeded := func(fqn string) {
		fqn = strings.TrimSpace(fqn)
		if fqn == "" || !strings.ContainsRune(fqn, '.') {
			return
		}
		pkg := fqn[:strings.LastIndexByte(fqn, '.')]
		if pkg == "java.lang" || pkg == jf.Package {
			return
		}
		if !slices.Contains(needed, fqn) {
			needed = append(needed, fqn)
		}
	}

	if q.Entity.FQN != "" {
		addNeeded(q.Entity.FQN)
	}
	if len(q.Params) > 0 {
		addNeeded("org.apache.ibatis.annotations.Param")
	}
	if sqlAnno != "" {
		addNeeded("org.apache.ibatis.annotations." + sqlAnno)
	}
	if jf.Language != "kotlin" {
		if q.NeedsListImport {
			addNeeded("java.util.List")
		}
		if q.NeedsOptImport {
			addNeeded("java.util.Optional")
		}
	}
	for _, p := range q.Params {
		if p.TypeFQN != "" && strings.ContainsRune(p.TypeFQN, '.') {
			addNeeded(p.TypeFQN)
		} else if fqn, ok := wellKnownJavaTypeFQNs[p.TypeJava]; ok {
			addNeeded(fqn)
		}
	}

	var toAdd []string
	for _, fqn := range needed {
		simple := fqn[strings.LastIndexByte(fqn, '.')+1:]
		pkg := fqn[:strings.LastIndexByte(fqn, '.')]
		if _, ok := jf.Imports[simple]; ok {
			continue
		}
		if slices.Contains(jf.WildcardImports, pkg) {
			continue
		}
		toAdd = append(toAdd, fqn)
	}
	if len(toAdd) == 0 {
		return nil
	}
	slices.Sort(toAdd)
	insertLine := findImportInsertLine(jf.Text)
	var b strings.Builder
	for _, fqn := range toAdd {
		if jf.Language == "kotlin" {
			b.WriteString("import " + fqn + "\n")
		} else {
			b.WriteString("import " + fqn + ";\n")
		}
	}
	return []pluginapi.LanguageTextEdit{{
		StartLine:   insertLine,
		StartColumn: 0,
		EndLine:     insertLine,
		EndColumn:   0,
		NewText:     b.String(),
	}}
}

func extractStubMethodTokenOnLine(text string, line int) (string, model.Range) {
	lines := strings.Split(text, "\n")
	if line < 0 || line >= len(lines) {
		return "", model.Range{}
	}
	raw := strings.TrimRight(lines[line], "\r")
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", model.Range{}
	}
	// Strip trailing semicolon or empty parens "()" if typed as a stub.
	cand := strings.TrimSuffix(trimmed, ";")
	cand = strings.TrimSuffix(cand, "()")
	cand = strings.TrimSpace(cand)
	for i := 0; i < len(cand); i++ {
		if !isIdentByte(cand[i]) {
			return "", model.Range{}
		}
	}
	return cand, model.Range{
		Start: model.Position{Line: line, Column: 0},
		End:   model.Position{Line: line, Column: model.UTF16Len(raw)},
	}
}

func findImportInsertLine(text string) int {
	lines := strings.Split(text, "\n")
	lastImport := -1
	pkgLine := -1
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if strings.HasPrefix(trimmed, "package ") {
			pkgLine = i
			continue
		}
		if strings.HasPrefix(trimmed, "import ") {
			lastImport = i
			continue
		}
		if strings.HasPrefix(trimmed, "@") ||
			strings.HasPrefix(trimmed, "public ") ||
			strings.HasPrefix(trimmed, "interface ") ||
			strings.HasPrefix(trimmed, "class ") ||
			strings.HasPrefix(trimmed, "data ") {
			break
		}
	}
	if lastImport >= 0 {
		return lastImport + 1
	}
	if pkgLine >= 0 {
		return pkgLine + 1
	}
	return 0
}

func xmlTagForAction(a ActionKind) string {
	switch a {
	case ActionInsertBatch, ActionInsertSelective:
		return "insert"
	case ActionUpdate:
		return "update"
	case ActionDelete:
		return "delete"
	default:
		return "select"
	}
}

func annotationNameForAction(a ActionKind) string {
	switch a {
	case ActionInsertBatch, ActionInsertSelective:
		return "Insert"
	case ActionUpdate:
		return "Update"
	case ActionDelete:
		return "Delete"
	default:
		return "Select"
	}
}

func normalizeDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "postgresql", "postgres", "pg":
		return "postgresql"
	case "oracle":
		return "oracle"
	default:
		return "mysql"
	}
}

func columnList(cols []ColumnMeta) string {
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		names = append(names, c.ColumnName)
	}
	return strings.Join(names, ", ")
}

func javaParamType(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return "Object"
	}
	return t
}

func kotlinParamType(t string) string {
	switch strings.TrimSpace(t) {
	case "int", "Integer":
		return "Int"
	case "long", "Long":
		return "Long"
	case "short", "Short":
		return "Short"
	case "byte", "Byte":
		return "Byte"
	case "double", "Double":
		return "Double"
	case "float", "Float":
		return "Float"
	case "boolean", "Boolean":
		return "Boolean"
	case "Object", "":
		return "Any"
	default:
		return strings.TrimSpace(t)
	}
}

func boxedJavaType(t string) string {
	switch t {
	case "int":
		return "Integer"
	case "long":
		return "Long"
	case "short":
		return "Short"
	case "byte":
		return "Byte"
	case "double":
		return "Double"
	case "float":
		return "Float"
	case "boolean":
		return "Boolean"
	case "char":
		return "Character"
	default:
		return t
	}
}

func indentLines(s, indent string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			lines[i] = indent + l
		}
	}
	return strings.Join(lines, "\n")
}

func upperFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

var xmlAttrEscaper = strings.NewReplacer(
	"&", "&amp;",
	`"`, "&quot;",
	"'", "&apos;",
	"<", "&lt;",
	">", "&gt;",
)

func escapeXMLAttr(s string) string {
	return xmlAttrEscaper.Replace(s)
}

// Keep path import available if needed for future display formatting.
var _ = path.Base
