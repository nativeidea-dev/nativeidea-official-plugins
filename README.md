# NativeIDEA Official Plugins

Official first-party plugins for [NativeIDEA](https://github.com/nativeidea-dev/nativeidea), built with the [NativeIDEA Plugin SDK](https://github.com/nativeidea-dev/nativeidea-plugin-sdk).

## Plugins

| Plugin | ID | Description |
| --- | --- | --- |
| [NativeVim](plugins/nativevim) | `nativeidea.vim` | Official IdeaVim-style modal editing engine (Normal/Insert/Visual/Visual-Line/Visual-Block/Replace, text objects, registers, macros, `.ideavimrc`, Ex commands, and incremental search) |
| [MybatisX](plugins/mybatisx) | `nativeidea.mybatisx` | Official MyBatis & MyBatis-Plus productivity plugin (bidirectional Java/Kotlin Mapper <-> XML navigation, gutter icons, XML/`#{}`/OGNL completion, diagnostics, quick fixes, and rename augmentation) |

## Repository Structure

Each official plugin lives under `plugins/<name>/` as an independent Go module importing `github.com/nativeidea-dev/nativeidea-plugin-sdk`, shipping dual manifests (`nativeidea-plugin.yaml` + `nativeext.yaml`) and building native `-buildmode=c-shared` libraries for all 6 NativeIDEA desktop targets (`macos_arm64`, `macos_x64`, `linux_x64`, `linux_arm64`, `windows_x64`, `windows_arm64`).

## Related Repositories

- [nativeidea-dev/nativeidea](https://github.com/nativeidea-dev/nativeidea) — NativeIDEA desktop IDE host
- [nativeidea-dev/nativeidea-plugin-sdk](https://github.com/nativeidea-dev/nativeidea-plugin-sdk) — Official Go Plugin SDK and C-ABI contract
- [nativeidea-dev/nativeidea-plugins](https://github.com/nativeidea-dev/nativeidea-plugins) — Community Plugin Marketplace Registry

## License

Apache License 2.0 — see [LICENSE](LICENSE).
