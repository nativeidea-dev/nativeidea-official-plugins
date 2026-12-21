package i18n

import (
	"fmt"
	"strings"
)

// Messages provides localized strings in English ("en") and Simplified Chinese ("zh-Hans").
type Messages struct {
	zh bool
}

// New creates a Messages bundle for locale ("zh-Hans", "zh", or default "en").
func New(locale string) Messages {
	l := strings.ToLower(strings.TrimSpace(locale))
	return Messages{zh: strings.HasPrefix(l, "zh")}
}

func (m Messages) GutterJumpToXML(target string) string {
	if m.zh {
		return fmt.Sprintf("跳转到 XML：%s", target)
	}
	return fmt.Sprintf("Navigate to XML: %s", target)
}

func (m Messages) GutterJumpToXMLMulti(count int) string {
	if m.zh {
		return fmt.Sprintf("跳转到 XML（共 %d 个目标）", count)
	}
	return fmt.Sprintf("Navigate to XML (%d targets)", count)
}

func (m Messages) GutterJumpToJava(target string) string {
	if m.zh {
		return fmt.Sprintf("跳转到 Mapper：%s", target)
	}
	return fmt.Sprintf("Navigate to Mapper: %s", target)
}

func (m Messages) GutterJumpToMapper(target string) string {
	if m.zh {
		return fmt.Sprintf("跳转到注入的 Mapper：%s", target)
	}
	return fmt.Sprintf("Navigate to injected Mapper: %s", target)
}

func (m Messages) ChooserTitleXML() string {
	if m.zh {
		return "选择目标 Mapper XML"
	}
	return "Select Target Mapper XML"
}

func (m Messages) ChooserTitleMapper() string {
	if m.zh {
		return "选择目标 Mapper"
	}
	return "Select Target Mapper"
}

func (m Messages) DiagMissingStatement(methodName, namespace string) string {
	if m.zh {
		return fmt.Sprintf("未找到方法 %q 对应的 XML Statement（namespace: %s）", methodName, namespace)
	}
	return fmt.Sprintf("Statement with id=%q not found in Mapper XML for namespace %q", methodName, namespace)
}

func (m Messages) DiagInvalidNamespace(ns string) string {
	if m.zh {
		return fmt.Sprintf("找不到 namespace %q 对应的 Mapper 接口", ns)
	}
	return fmt.Sprintf("Mapper interface not found for namespace %q", ns)
}

func (m Messages) DiagInvalidStatementID(id, ns string) string {
	if m.zh {
		return fmt.Sprintf("在 Mapper %q 中找不到方法 %q", ns, id)
	}
	return fmt.Sprintf("Method %q not found in Mapper interface %q", id, ns)
}

func (m Messages) DiagInvalidResultMap(id string) string {
	if m.zh {
		return fmt.Sprintf("未定义的 resultMap：%q", id)
	}
	return fmt.Sprintf("Unresolved resultMap reference %q", id)
}

func (m Messages) DiagInvalidRefID(refID string) string {
	if m.zh {
		return fmt.Sprintf("未定义的 <sql> 片段引用：%q", refID)
	}
	return fmt.Sprintf("Unresolved <sql> fragment refid %q", refID)
}

func (m Messages) DiagInvalidTypeAlias(name string) string {
	if m.zh {
		return fmt.Sprintf("无法解析类型或别名：%q", name)
	}
	return fmt.Sprintf("Unresolved type or alias %q", name)
}

func (m Messages) DiagOgnlTripleEquals() string {
	if m.zh {
		return "OGNL 表达式不支持 '===' 或 '!=='，请使用 '==' 或 '!='"
	}
	return "Invalid OGNL operator '===' or '!=='; use '==' or '!='"
}

func (m Messages) DiagOgnlAssignment() string {
	if m.zh {
		return "OGNL 条件表达式中疑似使用了赋值运算符 '='，请确认是否应为 '=='"
	}
	return "Suspicious assignment operator '=' in OGNL test expression; did you mean '=='?"
}

func (m Messages) DiagOgnlEmpty() string {
	if m.zh {
		return "OGNL test 属性不能为空"
	}
	return "OGNL test expression must not be empty"
}

func (m Messages) DiagOgnlUnbalanced() string {
	if m.zh {
		return "OGNL 表达式括号或引号未闭合"
	}
	return "Unbalanced parentheses or quotes in OGNL test expression"
}

func (m Messages) ActionGenerateStatement(tag, methodName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX：在 XML 中生成 <%s id=\"%s\">", tag, methodName)
	}
	return fmt.Sprintf("MybatisX: Generate <%s id=\"%s\"> in XML", tag, methodName)
}

func (m Messages) ActionCreateMapperXML(fileName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX：创建 %s", fileName)
	}
	return fmt.Sprintf("MybatisX: Create %s", fileName)
}

func (m Messages) ActionAddParam(paramName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX：为参数 %q 添加 @Param 注解", paramName)
	}
	return fmt.Sprintf("MybatisX: Add @Param(%q) annotation", paramName)
}

func (m Messages) ActionAddAllParams() string {
	if m.zh {
		return "MybatisX：为方法全部参数添加 @Param 注解"
	}
	return "MybatisX: Add @Param annotations to all parameters"
}

func (m Messages) NotifyNoNavigationTarget() string {
	if m.zh {
		return "当前位置未找到对应的 Mapper 或 XML 跳转目标"
	}
	return "No corresponding Mapper or XML navigation target found at cursor"
}

func (m Messages) NotifyRestrictedMode() string {
	if m.zh {
		return "当前项目处于受限模式（Restricted Mode），已阻止写入或创建文件"
	}
	return "Project is in Restricted Mode; file edits and creations are blocked"
}

func (m Messages) NotifyReindexed(mappers, xmls int) string {
	if m.zh {
		return fmt.Sprintf("MybatisX 索引重建完成：%d 个 Mapper，%d 个 XML", mappers, xmls)
	}
	return fmt.Sprintf("MybatisX reindexed %d mappers and %d XML files", mappers, xmls)
}
