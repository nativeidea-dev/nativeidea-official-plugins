# MybatisX for NativeIDEA

Official MyBatis & MyBatis-Plus productivity plugin for NativeIDEA (`nativeidea.mybatisx`), powered by a 100% pure-Go parser & incremental index over `nativeidea-plugin-sdk` v0.2.0.

## Features (Phase 1)

- **Bidirectional Gutter Navigation & Actions**: Java/Kotlin Mapper interfaces & methods <-> XML `<mapper>` / `<select|insert|update|delete>`, Service `@Autowired`/`@Resource` -> Mapper, multi-target XML chooser, and `Jump Between Mapper and XML` (`Ctrl+Alt+M`).
- **Bidirectional Go to Definition**: Navigate between Mapper interfaces/methods and XML, plus XML `namespace`, `id`, `resultMap`, `<include refid>`, `resultType`/`parameterType`/`ofType` (including built-in, `@Alias`, `mybatis-config.xml`, and Spring Boot `type-aliases-package` aliases), `#{param.prop}`, and `<if test>` references back to Java/Kotlin.
- **Smart XML & Placeholder Completion**: XML tags/attributes, TypeAlias completion, `#{...}` / `${...}` parameters & nested entity properties plus `jdbcType`/`mode`/`typeHandler`, and `<if test>` / `<foreach collection>` variable suggestions.
- **MyBatis & MyBatis-Plus Diagnostics**: Missing XML statement detection with automatic exemptions for MyBatis-Plus 2/3 `BaseMapper` inherited methods, annotation SQL (`@Select`/`@Insert`/`@Update`/`@Delete`), `@*Provider`, and `default`/`static`/`private` methods; broken XML `namespace`/`id`/`resultMap`/`refid`/`typeAlias` validation; and OGNL `<if|when test>` invalid `===` / assignment `=` checks.
- **Quick Fixes & Intentions**: Generate XML Statement (configurable method prefix rules), create `*Mapper.xml`, and add `@Param` annotations.
- **Rename Augmentation**: Renaming a Mapper interface or method augments the host rename plan with matching XML `namespace` and statement `id` edits.

## Build & Test

```sh
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./...
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/libmybatisx.dylib .
```

## Attribution

Icon artwork under `assets/` is adapted from [baomidou/MybatisX](https://github.com/baomidou/MybatisX) under the Apache License 2.0. See [NOTICE](NOTICE).
