# MybatisX for NativeIDEA

Official MyBatis & MyBatis-Plus productivity plugin for NativeIDEA (`nativeidea.mybatisx`), powered by a 100% pure-Go parser, incremental index, live `nativeidea.database.v1` schema integration, and native NSGo workbench services over `nativeidea-plugin-sdk` v0.5.0 (requires NativeIDEA `>= 0.1.7`).

## Features

### Phase 1
- **Bidirectional Gutter Navigation & Actions**: Java/Kotlin Mapper interfaces & methods <-> XML `<mapper>` / `<select|insert|update|delete>`, Service `@Autowired`/`@Resource` -> Mapper, multi-target XML chooser, and `Jump Between Mapper and XML` (`Ctrl+Alt+M`).
- **Bidirectional Go to Definition**: Navigate between Mapper interfaces/methods and XML, plus XML `namespace`, `id`, `resultMap`, `<include refid>`, `resultType`/`parameterType`/`ofType` (including built-in, `@Alias`, `mybatis-config.xml`, and Spring Boot `type-aliases-package` aliases), `#{param.prop}`, and `<if test>` references back to Java/Kotlin.
- **Smart XML & Placeholder Completion**: XML tags/attributes, TypeAlias completion, `#{...}` / `${...}` parameters & nested entity properties plus `jdbcType`/`mode`/`typeHandler`, and `<if test>` / `<foreach collection>` variable suggestions.
- **MyBatis & MyBatis-Plus Diagnostics**: Missing XML statement detection with automatic exemptions for MyBatis-Plus 2/3 `BaseMapper` inherited methods, annotation SQL (`@Select`/`@Insert`/`@Update`/`@Delete`), `@*Provider`, and `default`/`static`/`private` methods; broken XML `namespace`/`id`/`resultMap`/`refid`/`typeAlias` validation; and OGNL `<if|when test>` invalid `===` / assignment `=` checks.
- **Quick Fixes & Intentions**: Generate XML Statement (configurable method prefix rules), create `*Mapper.xml`, and add `@Param` annotations.
- **Rename Augmentation**: Renaming a Mapper interface or method augments the host rename plan with matching XML `namespace` and statement `id` edits.

### Phase 2 (v0.2.0)
- **SmartJPA Method Completion & One-Click SQL Generation**: Chained method name completion (`selectBy`, `findBy`, `getBy`, `queryBy`, `countBy`, `existsBy`, `deleteBy`, `removeBy`, `update...By`, `insertBatch`, `insertSelective`, `And`/`Or`, `In`/`NotIn`/`Between`/`Like`/`NotLike`/`StartingWith`/`EndingWith`/`Containing`/`IsNull`/`IsNotNull`/`GreaterThan`/`LessThan`/`GreaterThanEqual`/`LessThanEqual`/`True`/`False`, `OrderBy...Asc/Desc`) and one-click signature + XML or annotation SQL generation (with JDK 17 text block & MySQL/PostgreSQL/Oracle dialect support).
- **MyBatis SQL Log Restoration Actions**: Clipboard and manual paste actions (`MybatisX: Restore SQL from Clipboard` / `MybatisX: Restore SQL from Log Text...`) that pair interleaved multi-thread `Preparing:` / `Parameters:` / `Total:` / `Updates:` logs into executable SQL with safe escaping and truncation protection, copying the restored SQL directly to the clipboard.
- **Offline Code Generator**: Pure-Go DDL SQL parser (MySQL / PostgreSQL / Oracle / H2) and Java/Kotlin Entity extractor feeding a unified `TableMeta`/`ColumnMeta` model, with native modal wizard and 4 built-in templates (`mybatis-plus3`, `mybatis-plus2`, `default-all`, `mybatis-plus3-kotlin`) supporting Lombok, Swagger2/OpenAPI3, and Restricted Mode / relative path safety checks.
- **MyBatis Dynamic Tag-Preserving SQL Formatter**: Formats Mapper XML and Java/Kotlin annotation SQL (`<script>`, text blocks, string arrays) while preserving all MyBatis dynamic tags (`<if>`, `<where>`, `<set>`, `<choose>`, `<when>`, `<otherwise>`, `<foreach>`, `<trim>`, `<bind>`, `<include>`), `<![CDATA[...]]>`, and `#{...}`/`${...}` placeholders, honoring project-root `.sqlformat` / `.sqlformat.yml` / `.sqlformat.json`.
- **XML / Placeholder / Mapper Hover**: Markdown hover tooltips for XML `namespace`, `resultMap`, `<include refid>`, `resultType` (with TypeAlias FQN resolution), `#{param.prop}` (Java type & `@TableField` column), and Mapper interface/method XML summaries.
- **Project View & Editor Tab Bird Icons**: Idempotent `projectview.v1.setFileIconOverrides` applying sanitized red/blue bird or classic icons to recognized Mapper interfaces and Mapper XML files.

### v0.3.0
- **Database Query Console Handoff**: Detects the optional `nativeidea.database` plugin (`nativeidea.database.openConsoleWithSql`) and adds toolbar/context-menu actions in the MybatisX SQL Log tool window to open restored SQL directly in a Database Query Console (requires NativeIDEA `>= 0.1.4`).

### v0.3.1
- **Tool Window Stripe Icon & Manifest Compatibility**: Uses the named `code` stripe icon for the MybatisX SQL Log tool window and enforces strict `v0.1.4`/`v0.1.5` `KnownFields(true)` manifest compatibility.

### v0.3.2
- **Remove Standalone SQL Log Tool Window**: Removed the standalone `MybatisX SQL Log` tool window and its bottom-left sidebar stripe button (`nativeidea.mybatisx.sqlLog` / `nativeidea.mybatisx.openSqlLog`) to keep the workbench tool-window stripe uncluttered. Non-tool-window SQL log restoration actions (`MybatisX: Restore SQL from Clipboard` and `MybatisX: Restore SQL from Log Text...`) remain available from the Tools menu and Command Palette.

### Phase 3 (v0.4.0)
- **Live Database Schema Integration (`nativeidea.database.v1`)**: Subscribes to host-brokered schema change events and caches active connected SQL schemas in memory, seamlessly degrading to offline Entity/DDL mode on disconnect, provider removal, project close, or Restricted Mode — with zero new sidebar tool windows.
- **Generate Code from Database (`nativeidea.mybatisx.generateFromDatabase`)**: Native modal wizard (accessible from Tools / Command Palette or pre-filled via Database Explorer table context menu) generating Entity, Mapper interface, Mapper XML, and optional Service/ServiceImpl directly from live introspected table metadata (strictly fail-closed in Restricted Mode).
- **Schema-Level SQL Validation & Completion**: Live table and column completion (with offline indexed Entity fallback) and live-only `mybatisx.unknown_table` / `mybatisx.unknown_column` diagnostics in Mapper XML statements and Java/Kotlin `@Select`/`@Update`/`@Delete`/`@Insert` annotations, respecting CTEs, aliases, SQL functions, dynamic tags, and lazy table-detail introspection.

### v0.4.1
- **Memory Footprint Optimization (>90% reduction)**: Releases every `gotreesitter` syntax tree via `defer tree.Release()`, reuses parsers through `gotreesitter.ParserPool`, drains parse arena pools after bulk indexing/reset, stops retaining raw Java/XML file text in `index.Store` (using compact precomputed metadata and bounded on-demand single-file reads), prunes non-interface class metadata and duplicate XML slices with detached/interned strings, and applies conservative `c-shared` Go GC defaults (`GOGC=50`, 128 MiB soft memory limit, respecting explicit env overrides) with post-`ColdStart`/`Reset`/`deactivate`/`destroy` OS memory release.

## Build & Test

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./...
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/libmybatisx.dylib .
```

## Attribution

Icon artwork under `assets/` is adapted from [baomidou/MybatisX](https://github.com/baomidou/MybatisX) under the Apache License 2.0. See [NOTICE](NOTICE).
