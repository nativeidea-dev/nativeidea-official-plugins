# Lombok for NativeIDEA

Official first-party [Project Lombok](https://projectlombok.org) plugin for [NativeIDEA](https://github.com/nativeidea-dev/nativeidea), built in pure Go over NSGo's `nativeext` v1 C-ABI and `nativeidea-plugin-sdk`.

Designed to match IntelliJ IDEA's clean, non-intrusive Lombok experience: editor refactoring actions, quick fixes/intentions, real-time inspections, hover documentation, and `lombok.config` intelligence — with **no standalone sidebar tool windows**.

## Features

- **Delombok Actions** (single annotation, class at cursor, or entire Java file):
  - Expands `@Getter`, `@Setter`, `@Data`, `@Value`, `@ToString`, `@EqualsAndHashCode`, `@NoArgsConstructor`, `@AllArgsConstructor`, `@RequiredArgsConstructor`, `@Builder` (including `@Builder.Default` and `toBuilder = true`), `@Slf4j`, `@Log4j2`, and `@Log`.
  - Respects `static`/`final` fields, `@Getter(AccessLevel.NONE)` / `@Setter(AccessLevel.NONE)`, custom `AccessLevel`, `@Accessors(chain/fluent/prefix)`, `@NonNull`, generic types, array types, and inherited `lombok.config` settings.
  - Updates Java imports cleanly (adding `java.util.Objects` / SLF4J / Log4j2 / JUL imports when required and pruning unused `lombok.*` imports).
- **Refactor to Lombok (Lombokify)**:
  - Converts standard Java boilerplate — trivial getters, setters, `toString()`, `equals()`/`hashCode()`, constructors (`@NoArgsConstructor`, `@AllArgsConstructor`, `@RequiredArgsConstructor`), and SLF4J/Log4j2/JUL logger fields (`@Slf4j`, `@Log4j2`, `@Log`) — into concise Lombok annotations.
  - Automatically collapses full POJO boilerplate into `@Data` (while intentionally avoiding `@Data` on JPA `@Entity` classes!).
- **Real-World Lombok Diagnostics & Quick Fixes**:
  - `@Data`, `@EqualsAndHashCode`, and `@ToString` on JPA `@Entity` classes (warns about lazy-loading & proxy pitfalls; offers one-click quick fixes to `@Getter`/`@Setter` + `onlyExplicitlyIncluded = true`).
  - `@Builder` / `@SuperBuilder` fields with initializers missing `@Builder.Default` (quick fix adds `@Builder.Default`).
  - `@Value` combined with `@Setter` or `@Data` (quick fixes remove conflicting/redundant annotations).
  - `@Builder` on JPA `@Entity` or Jackson-annotated classes missing `@NoArgsConstructor` / `@AllArgsConstructor` (quick fix adds the missing constructor annotations).
  - Redundant explicit getters, setters, and conflicting explicit logger fields alongside Lombok annotations (quick fix removes the duplicate declaration).
  - Missing `org.projectlombok:lombok` dependency warning when Lombok annotations are used in a Maven (`pom.xml`) or Gradle (`build.gradle`, `build.gradle.kts`, `libs.versions.toml`) project without Lombok declared.
- **`lombok.config` Intelligence**:
  - Ancestor directory hierarchy resolution honoring `config.stopBubbling = true`, `=`, `+=`, `-=`, and `clear`.
  - Real-time validation of syntax, unknown keys (with typo suggestions), operator compatibility, and typed values.
  - Key & value autocompletion and Markdown hover documentation for standard Project Lombok configuration keys, plus hover previews on Java Lombok annotations.
- **Restricted Mode Safety**:
  - Refuses to modify source files via Refactor actions or Code Actions in untrusted workspaces.

## Actions

| Action ID | Title | Description |
| --- | --- | --- |
| `nativeidea.lombok.delombokAnnotation` | `Lombok: Delombok Annotation at Cursor` | Expand the Lombok annotation under the cursor into explicit Java code |
| `nativeidea.lombok.delombokClass` | `Lombok: Delombok Class at Cursor` | Expand all supported Lombok annotations on the class at the cursor |
| `nativeidea.lombok.delombokFile` | `Lombok: Delombok Entire File` | Expand all supported Lombok annotations across the active Java file |
| `nativeidea.lombok.lombokifyClass` | `Lombok: Refactor Class to Lombok` | Convert standard Java boilerplate in the current class into Lombok annotations |
| `nativeidea.lombok.lombokifyFile` | `Lombok: Refactor File to Lombok` | Convert standard Java boilerplate across the active Java file into Lombok annotations |

## Building & Testing

```bash
cd plugins/lombok
CGO_ENABLED=0 go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/liblombok.dylib .
```

## License

Apache License 2.0 — see [LICENSE](../../LICENSE) and [NOTICE](NOTICE).
