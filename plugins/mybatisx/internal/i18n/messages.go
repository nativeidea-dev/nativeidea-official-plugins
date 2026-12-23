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

// --- Phase 2: SmartJPA ---

func (m Messages) ActionSmartJPAGenerateXML(methodName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX SmartJPA：生成方法签名与 XML SQL (%s)", methodName)
	}
	return fmt.Sprintf("MybatisX SmartJPA: Generate signature & XML SQL for %s", methodName)
}

func (m Messages) ActionSmartJPAGenerateAnnotation(anno, methodName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX SmartJPA：生成 @%s 注解 SQL (%s)", anno, methodName)
	}
	return fmt.Sprintf("MybatisX SmartJPA: Generate @%s annotation SQL for %s", anno, methodName)
}

func (m Messages) NotifySmartJPANoTarget() string {
	if m.zh {
		return "当前光标处未识别到有效的 SmartJPA Mapper 方法名"
	}
	return "No valid SmartJPA Mapper method name detected at cursor"
}

// --- Phase 2: SQL Log ---

func (m Messages) SQLLogTitle() string {
	if m.zh {
		return "MybatisX SQL 日志"
	}
	return "MybatisX SQL Log"
}

func (m Messages) SQLLogEmpty() string {
	if m.zh {
		return "暂无捕获的 MyBatis SQL 日志。运行测试/应用，或点击“从剪贴板还原”/“粘贴日志”。"
	}
	return "No MyBatis SQL logs captured yet. Run your app/tests, or click Restore from Clipboard / Paste Log."
}

func (m Messages) SQLLogEmptyFiltered(filter string) string {
	if m.zh {
		return fmt.Sprintf("没有匹配关键字 %q 的 SQL 记录。", filter)
	}
	return fmt.Sprintf("No SQL entries match filter %q.", filter)
}

func (m Messages) SQLLogCopied() string {
	if m.zh {
		return "已复制可执行 SQL 到剪贴板"
	}
	return "Executable SQL copied to clipboard"
}

func (m Messages) SQLLogRestoredCount(n int) string {
	if m.zh {
		return fmt.Sprintf("已还原 %d 条可执行 SQL 并复制到剪贴板", n)
	}
	return fmt.Sprintf("Restored %d executable SQL statement(s) and copied to clipboard", n)
}

func (m Messages) SQLLogNoMatch() string {
	if m.zh {
		return "未在输入文本中检测到 MyBatis Preparing:/Parameters: 日志"
	}
	return "No MyBatis Preparing:/Parameters: log pairs found in input text"
}

func (m Messages) SQLLogDialogTitle() string {
	if m.zh {
		return "粘贴 MyBatis 日志还原 SQL"
	}
	return "Restore Executable SQL from MyBatis Log"
}

func (m Messages) SQLLogFilterDialogTitle() string {
	if m.zh {
		return "过滤 MyBatis SQL 日志"
	}
	return "Filter MyBatis SQL Log"
}

func (m Messages) SQLLogBtnFilter() string {
	if m.zh {
		return "过滤"
	}
	return "Filter"
}

func (m Messages) SQLLogBtnClearFilter() string {
	if m.zh {
		return "清除过滤"
	}
	return "Clear Filter"
}

func (m Messages) SQLLogBtnPaste() string {
	if m.zh {
		return "粘贴日志"
	}
	return "Paste Log"
}

func (m Messages) SQLLogBtnClipboard() string {
	if m.zh {
		return "从剪贴板还原"
	}
	return "From Clipboard"
}

func (m Messages) SQLLogBtnCopyLatest() string {
	if m.zh {
		return "复制最新 SQL"
	}
	return "Copy Latest"
}

func (m Messages) SQLLogBtnClear() string {
	if m.zh {
		return "清空"
	}
	return "Clear"
}

func (m Messages) SQLLogBtnOpenInConsole() string {
	if m.zh {
		return "在数据库控制台打开"
	}
	return "Open in Database Console"
}

func (m Messages) SQLLogMenuCopySQL() string {
	if m.zh {
		return "复制 SQL"
	}
	return "Copy SQL"
}

func (m Messages) SQLLogDatabasePluginUnavailable() string {
	if m.zh {
		return "未安装官方 Database 插件，无法打开数据库控制台"
	}
	return "Official Database plugin is not installed"
}

// --- Phase 2: Offline Code Generator ---

func (m Messages) GenDialogDDLTitle() string {
	if m.zh {
		return "MybatisX：从 DDL SQL 生成代码"
	}
	return "MybatisX: Generate Code from DDL SQL"
}

func (m Messages) GenDialogEntityTitle(entityName string) string {
	if m.zh {
		return fmt.Sprintf("MybatisX：从实体 %s 生成代码", entityName)
	}
	return fmt.Sprintf("MybatisX: Generate Code from Entity %s", entityName)
}

func (m Messages) GenNoEntityAtCursor() string {
	if m.zh {
		return "当前打开的文件中未找到可用的 Java/Kotlin 实体类"
	}
	return "No Java/Kotlin entity class found in the active editor"
}

func (m Messages) GenSuccess(count int, table string) string {
	if m.zh {
		return fmt.Sprintf("已为表 %s 生成 %d 个文件", table, count)
	}
	return fmt.Sprintf("Generated %d file(s) for table %s", count, table)
}

func (m Messages) GenInvalidDDL(errMsg string) string {
	if m.zh {
		return fmt.Sprintf("DDL SQL 解析失败：%s", errMsg)
	}
	return fmt.Sprintf("Failed to parse DDL SQL: %s", errMsg)
}

func (m Messages) GenInvalidPath(errMsg string) string {
	if m.zh {
		return fmt.Sprintf("输出路径校验失败：%s", errMsg)
	}
	return fmt.Sprintf("Invalid output path: %s", errMsg)
}
