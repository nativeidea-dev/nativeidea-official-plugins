# google-java-format for NativeIDEA

Official first-party [`google-java-format`](https://github.com/google/google-java-format) plugin for [NativeIDEA](https://github.com/nativeidea-dev/nativeidea), bringing the IntelliJ IDEA `google-java-format` workflow to NativeIDEA over NSGo's `nativeext` v1 C-ABI and `nativeidea-plugin-sdk`.

## Features

- **Native Reformat Code Integration**: Registers a high-priority `java` formatting provider (`nativeidea.languages.v1.registerFormattingProvider`), so standard **Reformat Code** (`Cmd+Alt+L` / `Ctrl+Alt+L`) and NativeIDEA **Actions on Save → Reformat Code** automatically delegate full-file and selection formatting to `google-java-format`.
- **Google & AOSP Styles**: Switch between Google Java Style (2-space indentation, default) and AOSP Style (4-space indentation, `--aosp`) from Settings, Find Action, or the status bar indicator (`GJF · Google` / `GJF · AOSP`).
- **Full CLI Option Coverage**:
  - `enabled` — enable/disable `google-java-format` delegation
  - `style` — `google` or `aosp` (`--aosp`)
  - `skip_sorting_imports` (`--skip-sorting-imports`)
  - `skip_removing_unused_imports` (`--skip-removing-unused-imports`)
  - `skip_reflowing_long_strings` (`--skip-reflowing-long-strings`)
  - `skip_javadoc_formatting` (`--skip-javadoc-formatting`)
  - `format_on_save` — optional post-save Java formatting fallback in trusted workspaces (recommended: use NativeIDEA **Settings › Tools › Actions on Save › Reformat Code**, which runs `google-java-format` pre-save via `registerFormattingProvider`)
  - `executable_path` — optional custom `google-java-format` binary or `-all-deps.jar`
  - `java_path` — optional custom `java` executable (defaults to `JAVA_HOME/bin/java` or `PATH`)
  - `timeout_seconds` — bounded execution timeout (default `15s`, range `3–120s`)
- **Selection Formatting & Optimize Imports**:
  - Exact UTF-16 code-unit `--offset` / `--length` selection formatting (safe with CJK and emoji surrogate pairs).
  - Dedicated **Optimize Java Imports** action using `--fix-imports-only`.
- **Verified Managed JAR Installer**:
  - Downloads the pinned official `google-java-format-<version>-all-deps.jar` over strict HTTPS-only, GitHub-domain-allowlisted requests (with redirect downgrade protection, cross-host sensitive header stripping, mandatory pinned SHA-256 verification, `META-INF/MANIFEST.MF` `Main-Class` validation, bounded size, `0600` permissions, and atomic rename) into the plugin's own managed data directory.
  - Resolution priority: (1) custom `executable_path`, (2) managed JAR, (3) system `google-java-format` on `PATH` (isolated from third-party IDE directories).
- **Automatic JDK 16+ `--add-exports`**: Automatically detects JDK version and supplies all 6 required `jdk.compiler` `--add-exports` JVM flags on JDK 16+ when invoking `-all-deps.jar`.
- **Windows Console Suppression**: Sets `HideWindow: true` and `CREATE_NO_WINDOW` (`0x08000000`) on Windows so formatting never flashes a console window.
- **Restricted Mode Safety**: Never executes external formatters or downloads managed JARs in untrusted workspaces.

## Actions

| Action ID | Title | Description |
| --- | --- | --- |
| `nativeidea.google-java-format.formatFile` | `google-java-format: Format Java File` | Format the active `.java` document via stdin/stdout |
| `nativeidea.google-java-format.formatSelection` | `google-java-format: Format Selection` | Format the active Java selection range |
| `nativeidea.google-java-format.fixImports` | `google-java-format: Optimize Java Imports` | Sort and remove unused Java imports (`--fix-imports-only`) |
| `nativeidea.google-java-format.toggleStyle` | `google-java-format: Switch Style (Google / AOSP)` | Toggle between Google (2-space) and AOSP (4-space) styles |
| `nativeidea.google-java-format.installManaged` | `google-java-format: Download / Update Managed JAR` | Download or update the managed `google-java-format-*-all-deps.jar` |

## Building & Testing

```bash
cd plugins/google-java-format
CGO_ENABLED=0 go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=1 go build -buildmode=c-shared -tags=nativeext_plugin -o lib/libgoogle_java_format.dylib .
```

## License

Apache License 2.0 — see [LICENSE](../../LICENSE) and [NOTICE](NOTICE).
