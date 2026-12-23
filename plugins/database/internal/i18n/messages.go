package i18n

import (
	"fmt"
	"strings"
)

// Locale constants supported by the Database plugin.
const (
	LocaleEN     = "en"
	LocaleZhHans = "zh-Hans"
)

// Key identifies a localized message string.
type Key string

const (
	// Tool Window & Navigation
	KeyPluginTitle             Key = "plugin.title"
	KeyExplorerTitle           Key = "explorer.title"
	KeyExplorerEmpty           Key = "explorer.empty"
	KeyExplorerRefresh         Key = "explorer.refresh"
	KeyExplorerAddDataSource   Key = "explorer.add_data_source"
	KeyExplorerNewConsole      Key = "explorer.new_console"
	KeyExplorerViewDDL         Key = "explorer.view_ddl"
	KeyExplorerOpenTable       Key = "explorer.open_table"
	KeyExplorerDisconnect      Key = "explorer.disconnect"
	KeyExplorerDelete          Key = "explorer.delete"
	KeyExplorerProperties      Key = "explorer.properties"
	KeyExplorerSectionSchemas  Key = "explorer.section.schemas"
	KeyExplorerSectionTables   Key = "explorer.section.tables"
	KeyExplorerSectionViews    Key = "explorer.section.views"
	KeyExplorerSectionColumns  Key = "explorer.section.columns"
	KeyExplorerSectionKeys     Key = "explorer.section.keys"
	KeyExplorerSectionIndexes  Key = "explorer.section.indexes"
	KeyExplorerSectionRoutines Key = "explorer.section.routines"

	// Data Sources Dialog
	KeyDialogDataSourcesTitle  Key = "dialog.datasources.title"
	KeyDialogFieldName         Key = "dialog.field.name"
	KeyDialogFieldEngine       Key = "dialog.field.engine"
	KeyDialogFieldScope        Key = "dialog.field.scope"
	KeyDialogFieldColorTag     Key = "dialog.field.color_tag"
	KeyDialogFieldHost         Key = "dialog.field.host"
	KeyDialogFieldPort         Key = "dialog.field.port"
	KeyDialogFieldDatabase     Key = "dialog.field.database"
	KeyDialogFieldFilePath     Key = "dialog.field.file_path"
	KeyDialogFieldUsername     Key = "dialog.field.username"
	KeyDialogFieldPassword     Key = "dialog.field.password"
	KeyDialogFieldSavePassword Key = "dialog.field.save_password"
	KeyDialogFieldReadOnly     Key = "dialog.field.read_only"
	KeyDialogFieldTxMode       Key = "dialog.field.tx_mode"
	KeyDialogFieldPageSize     Key = "dialog.field.page_size"
	KeyDialogFieldQueryTimeout Key = "dialog.field.query_timeout"
	KeyDialogFieldStartupSQL   Key = "dialog.field.startup_sql"
	KeyDialogSSLSection        Key = "dialog.ssl.section"
	KeyDialogSSLMode           Key = "dialog.ssl.mode"
	KeyDialogSSLCAPath         Key = "dialog.ssl.ca_path"
	KeyDialogSSLCertPath       Key = "dialog.ssl.cert_path"
	KeyDialogSSLKeyPath        Key = "dialog.ssl.key_path"
	KeyDialogSSHSection        Key = "dialog.ssh.section"
	KeyDialogSSHEnabled        Key = "dialog.ssh.enabled"
	KeyDialogSSHMode           Key = "dialog.ssh.mode"
	KeyDialogSSHProfile        Key = "dialog.ssh.profile"
	KeyDialogSSHHost           Key = "dialog.ssh.host"
	KeyDialogSSHPort           Key = "dialog.ssh.port"
	KeyDialogSSHUser           Key = "dialog.ssh.user"
	KeyDialogSSHKeyPath        Key = "dialog.ssh.key_path"
	KeyDialogSSHKnownHosts     Key = "dialog.ssh.known_hosts"
	KeyDialogBtnTestConnection Key = "dialog.btn.test_connection"
	KeyDialogBtnSave           Key = "dialog.btn.save"
	KeyDialogBtnCancel         Key = "dialog.btn.cancel"
	KeyDialogBtnImportYAML     Key = "dialog.btn.import_yaml"
	KeyDialogBtnExportYAML     Key = "dialog.btn.export_yaml"
	KeyDialogTestSuccess       Key = "dialog.test.success"
	KeyDialogTestFailed        Key = "dialog.test.failed"
	KeyScopeProject            Key = "scope.project"
	KeyScopeGlobal             Key = "scope.global"
	KeyTxModeAuto              Key = "tx_mode.auto"
	KeyTxModeManual            Key = "tx_mode.manual"
	KeyColorTagNone            Key = "color_tag.none"
	KeyColorTagProd            Key = "color_tag.prod"
	KeyColorTagStaging         Key = "color_tag.staging"
	KeyColorTagDev             Key = "color_tag.dev"
	KeyColorTagLocal           Key = "color_tag.local"

	// SQL Query Console & Gutter
	KeyConsoleTitle         Key = "console.title"
	KeyConsoleRun           Key = "console.run"
	KeyConsoleRunStatement  Key = "console.run_statement"
	KeyConsoleRunAll        Key = "console.run_all"
	KeyConsoleCancel        Key = "console.cancel"
	KeyConsoleExplain       Key = "console.explain"
	KeyConsoleFormat        Key = "console.format"
	KeyConsoleHistory       Key = "console.history"
	KeyConsoleCommit        Key = "console.commit"
	KeyConsoleRollback      Key = "console.rollback"
	KeyConsoleGutterRun     Key = "console.gutter.run"
	KeyConsoleRunning       Key = "console.status.running"
	KeyConsoleCompletedRows Key = "console.status.completed_rows"
	KeyConsoleCompletedDML  Key = "console.status.completed_dml"
	KeyConsoleCancelled     Key = "console.status.cancelled"
	KeyConsoleNoStatement   Key = "console.status.no_statement"

	// Data Grid & Inline Editing
	KeyGridFilterPlaceholder Key = "grid.filter.placeholder"
	KeyGridPageSummary       Key = "grid.page.summary"
	KeyGridPrevPage          Key = "grid.page.prev"
	KeyGridNextPage          Key = "grid.page.next"
	KeyGridAddRow            Key = "grid.edit.add_row"
	KeyGridDeleteRow         Key = "grid.edit.delete_row"
	KeyGridSetNull           Key = "grid.edit.set_null"
	KeyGridPreviewDML        Key = "grid.edit.preview_dml"
	KeyGridSubmitEdits       Key = "grid.edit.submit"
	KeyGridRevertEdits       Key = "grid.edit.revert"
	KeyGridValueInspector    Key = "grid.value_inspector"
	KeyGridCellTruncated     Key = "grid.cell.truncated"
	KeyGridExport            Key = "grid.export"
	KeyGridExportCSV         Key = "grid.export.csv"
	KeyGridExportTSV         Key = "grid.export.tsv"
	KeyGridExportJSON        Key = "grid.export.json"
	KeyGridExportSQL         Key = "grid.export.sql"
	KeyGridExportMarkdown    Key = "grid.export.markdown"
	KeyGridExportSuccess     Key = "grid.export.success"

	// Safety Prompts & Guards
	KeySafetyDestructiveTitle   Key = "safety.destructive.title"
	KeySafetyDestructiveBody    Key = "safety.destructive.body"
	KeySafetyDestructiveProd    Key = "safety.destructive.prod_warning"
	KeySafetyReadOnlyBlocked    Key = "safety.readonly.blocked"
	KeySafetyRestrictedMode     Key = "safety.restricted_mode"
	KeySafetySecretStrippedYAML Key = "safety.yaml.secret_stripped"
	KeySafetyDeleteDataSource   Key = "safety.delete_datasource.confirm"

	// Errors & Notifications
	KeyErrConnectionFailed  Key = "error.connection_failed"
	KeyErrQueryFailed       Key = "error.query_failed"
	KeyErrNotEditable       Key = "error.not_editable"
	KeyErrUnsafeFilter      Key = "error.unsafe_filter"
	KeyErrInvalidConfig     Key = "error.invalid_config"
	KeyErrUnsupportedEngine Key = "error.unsupported_engine"
	KeyNotifySaved          Key = "notify.saved"
	KeyNotifyDeleted        Key = "notify.deleted"
	KeyNotifySubmittedDML   Key = "notify.submitted_dml"
	KeyNotifyCommitted      Key = "notify.committed"
	KeyNotifyRolledBack     Key = "notify.rolled_back"
	KeyNotifyYAMLImported   Key = "notify.yaml_imported"
	KeyNotifyYAMLExported   Key = "notify.yaml_exported"

	// Phase 3: Redis Support
	KeyRedisLoadMoreKeys     Key = "redis.explorer.load_more"
	KeyRedisInspectKey       Key = "redis.explorer.inspect_key"
	KeyRedisEditTTL          Key = "redis.explorer.edit_ttl"
	KeyRedisDeleteKey        Key = "redis.explorer.delete_key"
	KeyRedisConfirmDeleteKey Key = "redis.safety.confirm_delete_key"
	KeyRedisTTLDialogTitle   Key = "redis.dialog.ttl.title"
	KeyRedisTTLFieldLabel    Key = "redis.dialog.ttl.field"
	KeyRedisTTLUpdated       Key = "redis.notify.ttl_updated"
	KeyRedisKeyDeleted       Key = "redis.notify.key_deleted"
	KeyRedisConsoleTitle     Key = "redis.console.title"
	KeyRedisGutterRun        Key = "redis.console.gutter.run"
	KeyRedisNoCommand        Key = "redis.console.no_command"
	KeyRedisDestructiveTitle Key = "redis.safety.destructive.title"
	KeyRedisReadOnlyBlocked  Key = "redis.safety.readonly.blocked"

	// Phase 3: Connection URL / JDBC / .env Import
	KeyDialogFieldConnectionURL Key = "dialog.field.connection_url"
	KeyDialogBtnImportURL       Key = "dialog.btn.import_url"
	KeyDialogURLImported        Key = "dialog.url.imported"
	KeyDialogURLImportFailed    Key = "dialog.url.import_failed"

	// Phase 3: Environment Tag Badges
	KeyEnvBadgeProd    Key = "env.badge.prod"
	KeyEnvBadgeStaging Key = "env.badge.staging"
	KeyEnvBadgeDev     Key = "env.badge.dev"
	KeyEnvBadgeLocal   Key = "env.badge.local"
	KeyEnvTooltipProd  Key = "env.tooltip.prod"
)

var enCatalog = map[Key]string{
	// Tool Window & Navigation
	KeyPluginTitle:             "Database",
	KeyExplorerTitle:           "Database Explorer",
	KeyExplorerEmpty:           "No data sources configured yet. Click + to add a PostgreSQL, MySQL/MariaDB, SQLite, or Redis connection.",
	KeyExplorerRefresh:         "Refresh",
	KeyExplorerAddDataSource:   "Add Data Source",
	KeyExplorerNewConsole:      "New Query Console",
	KeyExplorerViewDDL:         "View DDL",
	KeyExplorerOpenTable:       "Open Table Data",
	KeyExplorerDisconnect:      "Disconnect",
	KeyExplorerDelete:          "Remove Data Source",
	KeyExplorerProperties:      "Properties",
	KeyExplorerSectionSchemas:  "Schemas",
	KeyExplorerSectionTables:   "Tables",
	KeyExplorerSectionViews:    "Views",
	KeyExplorerSectionColumns:  "Columns",
	KeyExplorerSectionKeys:     "Keys",
	KeyExplorerSectionIndexes:  "Indexes",
	KeyExplorerSectionRoutines: "Routines",

	// Data Sources Dialog
	KeyDialogDataSourcesTitle:  "Data Sources and Drivers",
	KeyDialogFieldName:         "Name",
	KeyDialogFieldEngine:       "Database Engine",
	KeyDialogFieldScope:        "Scope",
	KeyDialogFieldColorTag:     "Environment Tag",
	KeyDialogFieldHost:         "Host",
	KeyDialogFieldPort:         "Port",
	KeyDialogFieldDatabase:     "Database",
	KeyDialogFieldFilePath:     "Database File Path",
	KeyDialogFieldUsername:     "Username",
	KeyDialogFieldPassword:     "Password",
	KeyDialogFieldSavePassword: "Save password in OS Keychain",
	KeyDialogFieldReadOnly:     "Read-only mode",
	KeyDialogFieldTxMode:       "Transaction Mode",
	KeyDialogFieldPageSize:     "Default Page Size",
	KeyDialogFieldQueryTimeout: "Query Timeout (seconds)",
	KeyDialogFieldStartupSQL:   "Startup SQL",
	KeyDialogSSLSection:        "SSL / TLS",
	KeyDialogSSLMode:           "SSL Mode",
	KeyDialogSSLCAPath:         "CA Certificate",
	KeyDialogSSLCertPath:       "Client Certificate",
	KeyDialogSSLKeyPath:        "Client Private Key",
	KeyDialogSSHSection:        "SSH Tunnel",
	KeyDialogSSHEnabled:        "Use SSH Tunnel",
	KeyDialogSSHMode:           "SSH Tunnel Mode",
	KeyDialogSSHProfile:        "IDE SSH Profile",
	KeyDialogSSHHost:           "SSH Host",
	KeyDialogSSHPort:           "SSH Port",
	KeyDialogSSHUser:           "SSH User",
	KeyDialogSSHKeyPath:        "SSH Private Key",
	KeyDialogSSHKnownHosts:     "Known Hosts File",
	KeyDialogBtnTestConnection: "Test Connection",
	KeyDialogBtnSave:           "Save",
	KeyDialogBtnCancel:         "Cancel",
	KeyDialogBtnImportYAML:     "Import YAML",
	KeyDialogBtnExportYAML:     "Export YAML",
	KeyDialogTestSuccess:       "Connected to %s (%s)",
	KeyDialogTestFailed:        "Connection test failed: %s",
	KeyScopeProject:            "Project",
	KeyScopeGlobal:             "Global",
	KeyTxModeAuto:              "Auto-commit",
	KeyTxModeManual:            "Manual",
	KeyColorTagNone:            "None",
	KeyColorTagProd:            "Production",
	KeyColorTagStaging:         "Staging",
	KeyColorTagDev:             "Development",
	KeyColorTagLocal:           "Local",

	// SQL Query Console & Gutter
	KeyConsoleTitle:         "SQL Console — %s",
	KeyConsoleRun:           "Execute",
	KeyConsoleRunStatement:  "Execute Statement at Caret",
	KeyConsoleRunAll:        "Execute All Statements",
	KeyConsoleCancel:        "Cancel Query",
	KeyConsoleExplain:       "Explain Plan",
	KeyConsoleFormat:        "Format SQL",
	KeyConsoleHistory:       "Query History",
	KeyConsoleCommit:        "Commit",
	KeyConsoleRollback:      "Rollback",
	KeyConsoleGutterRun:     "Run SQL statement",
	KeyConsoleRunning:       "Executing query...",
	KeyConsoleCompletedRows: "Fetched %d row(s) in %d ms",
	KeyConsoleCompletedDML:  "Affected %d row(s) in %d ms",
	KeyConsoleCancelled:     "Query execution cancelled",
	KeyConsoleNoStatement:   "No SQL statement found at cursor",

	// Data Grid & Inline Editing
	KeyGridFilterPlaceholder: "WHERE filter expression (e.g. status = 'active')",
	KeyGridPageSummary:       "Rows %d–%d (Total: %s)",
	KeyGridPrevPage:          "Previous Page",
	KeyGridNextPage:          "Next Page",
	KeyGridAddRow:            "Add Row",
	KeyGridDeleteRow:         "Delete Row",
	KeyGridSetNull:           "Set NULL",
	KeyGridPreviewDML:        "Preview DML",
	KeyGridSubmitEdits:       "Submit Changes",
	KeyGridRevertEdits:       "Revert Changes",
	KeyGridValueInspector:    "Value Inspector",
	KeyGridCellTruncated:     "Preview truncated (%d bytes total)",
	KeyGridExport:            "Export Data",
	KeyGridExportCSV:         "Export as CSV",
	KeyGridExportTSV:         "Export as TSV",
	KeyGridExportJSON:        "Export as JSON",
	KeyGridExportSQL:         "Export as SQL INSERT",
	KeyGridExportMarkdown:    "Export as Markdown Table",
	KeyGridExportSuccess:     "Exported %d row(s) to %s",

	// Safety Prompts & Guards
	KeySafetyDestructiveTitle:   "Confirm Destructive SQL Statement",
	KeySafetyDestructiveBody:    "This statement is classified as destructive (%s). Execute against %q?",
	KeySafetyDestructiveProd:    "WARNING: %q is tagged as Production. Review carefully before executing.",
	KeySafetyReadOnlyBlocked:    "Blocked write statement on read-only data source %q",
	KeySafetyRestrictedMode:     "Project is in Restricted Mode; automatic database connections are disabled",
	KeySafetySecretStrippedYAML: "Removed %d secret field(s) while importing credential-free YAML",
	KeySafetyDeleteDataSource:   "Remove data source %q? Stored Keychain credentials will also be deleted.",

	// Errors & Notifications
	KeyErrConnectionFailed:  "Failed to connect to %q: %s",
	KeyErrQueryFailed:       "Query failed: %s",
	KeyErrNotEditable:       "This table or view cannot be edited inline without a primary key or rowid",
	KeyErrUnsafeFilter:      "Invalid WHERE filter: %s",
	KeyErrInvalidConfig:     "Invalid data source configuration: %s",
	KeyErrUnsupportedEngine: "Unsupported database engine: %s",
	KeyNotifySaved:          "Saved data source %q",
	KeyNotifyDeleted:        "Removed data source %q",
	KeyNotifySubmittedDML:   "Submitted %d row change(s)",
	KeyNotifyCommitted:      "Transaction committed",
	KeyNotifyRolledBack:     "Transaction rolled back",
	KeyNotifyYAMLImported:   "Imported %d data source(s) from YAML",
	KeyNotifyYAMLExported:   "Exported %d data source(s) to credential-free YAML",

	// Phase 3: Redis Support
	KeyRedisLoadMoreKeys:     "Load more keys...",
	KeyRedisInspectKey:       "Inspect Key",
	KeyRedisEditTTL:          "Edit TTL...",
	KeyRedisDeleteKey:        "Delete Key",
	KeyRedisConfirmDeleteKey: "Delete Redis key %q from %s? This operation cannot be undone.",
	KeyRedisTTLDialogTitle:   "Edit Key TTL",
	KeyRedisTTLFieldLabel:    "TTL in seconds (-1 to persist / remove expiration)",
	KeyRedisTTLUpdated:       "Updated TTL for key %q",
	KeyRedisKeyDeleted:       "Deleted Redis key %q",
	KeyRedisConsoleTitle:     "Redis Console — %s",
	KeyRedisGutterRun:        "Run Redis command",
	KeyRedisNoCommand:        "No Redis command found at cursor",
	KeyRedisDestructiveTitle: "Confirm Destructive Redis Command",
	KeyRedisReadOnlyBlocked:  "Blocked write Redis command on read-only data source %q",

	// Phase 3: Connection URL / JDBC / .env Import
	KeyDialogFieldConnectionURL: "Connection URL / JDBC / .env",
	KeyDialogBtnImportURL:       "Import URL",
	KeyDialogURLImported:        "Populated connection fields from %s",
	KeyDialogURLImportFailed:    "Failed to parse connection URL: %s",

	// Phase 3: Environment Tag Badges
	KeyEnvBadgeProd:    "PROD",
	KeyEnvBadgeStaging: "STAGING",
	KeyEnvBadgeDev:     "DEV",
	KeyEnvBadgeLocal:   "LOCAL",
	KeyEnvTooltipProd:  "Production environment — review carefully before executing changes",
}

var zhHansCatalog = map[Key]string{
	// Tool Window & Navigation
	KeyPluginTitle:             "数据库",
	KeyExplorerTitle:           "数据库浏览器",
	KeyExplorerEmpty:           "尚未配置数据源。点击 + 添加 PostgreSQL、MySQL/MariaDB、SQLite 或 Redis 连接。",
	KeyExplorerRefresh:         "刷新",
	KeyExplorerAddDataSource:   "添加数据源",
	KeyExplorerNewConsole:      "新建查询控制台",
	KeyExplorerViewDDL:         "查看 DDL",
	KeyExplorerOpenTable:       "打开表数据",
	KeyExplorerDisconnect:      "断开连接",
	KeyExplorerDelete:          "移除数据源",
	KeyExplorerProperties:      "属性",
	KeyExplorerSectionSchemas:  "模式",
	KeyExplorerSectionTables:   "表",
	KeyExplorerSectionViews:    "视图",
	KeyExplorerSectionColumns:  "列",
	KeyExplorerSectionKeys:     "键",
	KeyExplorerSectionIndexes:  "索引",
	KeyExplorerSectionRoutines: "存储过程与函数",

	// Data Sources Dialog
	KeyDialogDataSourcesTitle:  "数据源与驱动",
	KeyDialogFieldName:         "名称",
	KeyDialogFieldEngine:       "数据库引擎",
	KeyDialogFieldScope:        "作用域",
	KeyDialogFieldColorTag:     "环境标签",
	KeyDialogFieldHost:         "主机",
	KeyDialogFieldPort:         "端口",
	KeyDialogFieldDatabase:     "数据库",
	KeyDialogFieldFilePath:     "数据库文件路径",
	KeyDialogFieldUsername:     "用户名",
	KeyDialogFieldPassword:     "密码",
	KeyDialogFieldSavePassword: "将密码保存到系统钥匙串",
	KeyDialogFieldReadOnly:     "只读模式",
	KeyDialogFieldTxMode:       "事务模式",
	KeyDialogFieldPageSize:     "默认分页大小",
	KeyDialogFieldQueryTimeout: "查询超时（秒）",
	KeyDialogFieldStartupSQL:   "连接初始化 SQL",
	KeyDialogSSLSection:        "SSL / TLS",
	KeyDialogSSLMode:           "SSL 模式",
	KeyDialogSSLCAPath:         "CA 证书",
	KeyDialogSSLCertPath:       "客户端证书",
	KeyDialogSSLKeyPath:        "客户端私钥",
	KeyDialogSSHSection:        "SSH 隧道",
	KeyDialogSSHEnabled:        "启用 SSH 隧道",
	KeyDialogSSHMode:           "SSH 隧道模式",
	KeyDialogSSHProfile:        "IDE SSH 配置",
	KeyDialogSSHHost:           "SSH 主机",
	KeyDialogSSHPort:           "SSH 端口",
	KeyDialogSSHUser:           "SSH 用户",
	KeyDialogSSHKeyPath:        "SSH 私钥",
	KeyDialogSSHKnownHosts:     "Known Hosts 文件",
	KeyDialogBtnTestConnection: "测试连接",
	KeyDialogBtnSave:           "保存",
	KeyDialogBtnCancel:         "取消",
	KeyDialogBtnImportYAML:     "导入 YAML",
	KeyDialogBtnExportYAML:     "导出 YAML",
	KeyDialogTestSuccess:       "已连接到 %s（%s）",
	KeyDialogTestFailed:        "连接测试失败：%s",
	KeyScopeProject:            "当前项目",
	KeyScopeGlobal:             "全局",
	KeyTxModeAuto:              "自动提交",
	KeyTxModeManual:            "手动事务",
	KeyColorTagNone:            "无",
	KeyColorTagProd:            "生产环境",
	KeyColorTagStaging:         "预发环境",
	KeyColorTagDev:             "开发环境",
	KeyColorTagLocal:           "本地环境",

	// SQL Query Console & Gutter
	KeyConsoleTitle:         "SQL 控制台 — %s",
	KeyConsoleRun:           "执行",
	KeyConsoleRunStatement:  "执行光标处语句",
	KeyConsoleRunAll:        "执行全部语句",
	KeyConsoleCancel:        "取消查询",
	KeyConsoleExplain:       "执行计划",
	KeyConsoleFormat:        "格式化 SQL",
	KeyConsoleHistory:       "查询历史",
	KeyConsoleCommit:        "提交事务",
	KeyConsoleRollback:      "回滚事务",
	KeyConsoleGutterRun:     "运行此 SQL 语句",
	KeyConsoleRunning:       "正在执行查询...",
	KeyConsoleCompletedRows: "已获取 %d 行，耗时 %d 毫秒",
	KeyConsoleCompletedDML:  "已影响 %d 行，耗时 %d 毫秒",
	KeyConsoleCancelled:     "已取消查询执行",
	KeyConsoleNoStatement:   "当前光标处未找到 SQL 语句",

	// Data Grid & Inline Editing
	KeyGridFilterPlaceholder: "WHERE 过滤条件（例如 status = 'active'）",
	KeyGridPageSummary:       "第 %d–%d 行（共 %s 行）",
	KeyGridPrevPage:          "上一页",
	KeyGridNextPage:          "下一页",
	KeyGridAddRow:            "新增行",
	KeyGridDeleteRow:         "删除行",
	KeyGridSetNull:           "设为 NULL",
	KeyGridPreviewDML:        "预览 DML",
	KeyGridSubmitEdits:       "提交更改",
	KeyGridRevertEdits:       "撤销更改",
	KeyGridValueInspector:    "值查看器",
	KeyGridCellTruncated:     "预览已截断（总计 %d 字节）",
	KeyGridExport:            "导出数据",
	KeyGridExportCSV:         "导出为 CSV",
	KeyGridExportTSV:         "导出为 TSV",
	KeyGridExportJSON:        "导出为 JSON",
	KeyGridExportSQL:         "导出为 SQL INSERT",
	KeyGridExportMarkdown:    "导出为 Markdown 表格",
	KeyGridExportSuccess:     "已导出 %d 行到 %s",

	// Safety Prompts & Guards
	KeySafetyDestructiveTitle:   "确认执行破坏性 SQL 语句",
	KeySafetyDestructiveBody:    "该语句被识别为破坏性操作（%s）。确定在 %q 上执行吗？",
	KeySafetyDestructiveProd:    "警告：%q 已标记为生产环境，请在执行前仔细核对。",
	KeySafetyReadOnlyBlocked:    "已阻止在只读数据源 %q 上执行写入语句",
	KeySafetyRestrictedMode:     "当前项目处于受限模式（Restricted Mode），已禁用自动连接数据库",
	KeySafetySecretStrippedYAML: "导入无凭据 YAML 时已移除 %d 个敏感字段",
	KeySafetyDeleteDataSource:   "确定移除数据源 %q 吗？系统钥匙串中保存的凭据也将一并删除。",

	// Errors & Notifications
	KeyErrConnectionFailed:  "连接 %q 失败：%s",
	KeyErrQueryFailed:       "查询失败：%s",
	KeyErrNotEditable:       "该表或视图缺少主键或 rowid，不支持行内编辑",
	KeyErrUnsafeFilter:      "WHERE 过滤条件无效：%s",
	KeyErrInvalidConfig:     "数据源配置无效：%s",
	KeyErrUnsupportedEngine: "不支持的数据库引擎：%s",
	KeyNotifySaved:          "已保存数据源 %q",
	KeyNotifyDeleted:        "已移除数据源 %q",
	KeyNotifySubmittedDML:   "已提交 %d 行更改",
	KeyNotifyCommitted:      "事务已提交",
	KeyNotifyRolledBack:     "事务已回滚",
	KeyNotifyYAMLImported:   "已从 YAML 导入 %d 个数据源",
	KeyNotifyYAMLExported:   "已导出 %d 个数据源到无凭据 YAML",

	// Phase 3: Redis Support
	KeyRedisLoadMoreKeys:     "加载更多键...",
	KeyRedisInspectKey:       "查看键值",
	KeyRedisEditTTL:          "编辑过期时间 (TTL)...",
	KeyRedisDeleteKey:        "删除键",
	KeyRedisConfirmDeleteKey: "确定删除 Redis 键 %q（所在库 %s）吗？此操作无法撤销。",
	KeyRedisTTLDialogTitle:   "编辑键过期时间 (TTL)",
	KeyRedisTTLFieldLabel:    "过期时间（秒，输入 -1 移除过期时间使其持久化）",
	KeyRedisTTLUpdated:       "已更新键 %q 的过期时间",
	KeyRedisKeyDeleted:       "已删除 Redis 键 %q",
	KeyRedisConsoleTitle:     "Redis 控制台 — %s",
	KeyRedisGutterRun:        "运行此 Redis 命令",
	KeyRedisNoCommand:        "当前光标处未找到 Redis 命令",
	KeyRedisDestructiveTitle: "确认执行破坏性 Redis 命令",
	KeyRedisReadOnlyBlocked:  "已阻止在只读数据源 %q 上执行写入 Redis 命令",

	// Phase 3: Connection URL / JDBC / .env Import
	KeyDialogFieldConnectionURL: "连接 URL / JDBC / .env",
	KeyDialogBtnImportURL:       "解析导入 URL",
	KeyDialogURLImported:        "已从 %s 自动填充连接配置",
	KeyDialogURLImportFailed:    "解析连接 URL 失败：%s",

	// Phase 3: Environment Tag Badges
	KeyEnvBadgeProd:    "PROD 生产",
	KeyEnvBadgeStaging: "STAGING 预发",
	KeyEnvBadgeDev:     "DEV 开发",
	KeyEnvBadgeLocal:   "LOCAL 本地",
	KeyEnvTooltipProd:  "生产环境 — 执行变更前请务必谨慎核对",
}

// Messages provides localized Database plugin strings in English ("en") and Simplified Chinese ("zh-Hans").
type Messages struct {
	locale string
}

// New creates a Messages bundle for locale ("zh-Hans", "zh", or default "en").
func New(locale string) Messages {
	l := strings.ToLower(strings.TrimSpace(locale))
	if strings.HasPrefix(l, "zh") {
		return Messages{locale: LocaleZhHans}
	}
	return Messages{locale: LocaleEN}
}

// Locale returns the normalized active locale ("en" or "zh-Hans").
func (m Messages) Locale() string {
	if m.locale == LocaleZhHans {
		return LocaleZhHans
	}
	return LocaleEN
}

// T resolves key in the active locale and formats it with optional fmt args.
func (m Messages) T(key Key, args ...any) string {
	catalog := enCatalog
	if m.locale == LocaleZhHans {
		catalog = zhHansCatalog
	}
	tmpl, ok := catalog[key]
	if !ok {
		tmpl = enCatalog[key]
	}
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

// Catalog returns a shallow copy of the raw key/value catalog for locale ("en" or "zh-Hans").
func Catalog(locale string) map[Key]string {
	src := enCatalog
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh") {
		src = zhHansCatalog
	}
	cp := make(map[Key]string, len(src))
	for k, v := range src {
		cp[k] = v
	}
	return cp
}
