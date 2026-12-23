# Database Plugin for NativeIDEA

Official first-party **Database** plugin (`nativeidea.database`) for NativeIDEA, built with 100% pure-Go database drivers (zero CGO inside drivers) for PostgreSQL, MySQL/MariaDB, and SQLite.

## Architecture

- **Plugin Manifests & C-ABI Bridge (`nativeidea-plugin.yaml`, `nativeext.yaml`, `nsgo_nativeext.h`, `main.go`, `stub_nocgo.go`)**: Resident Go `-buildmode=c-shared` plugin targeting all 6 desktop platforms (`macos_arm64`, `macos_x64`, `linux_x64`, `linux_arm64`, `windows_x64`, `windows_arm64`) over NativeIDEA Plugin SDK `v0.4.0`.
- **Controller & Async Runtime (`controller*.go`)**: Non-blocking async DB/network execution under a cancellable root context, zero mutexes held across `invoke_host`, Restricted Mode / Read-Only / Destructive SQL guards, persistent SQL Query Consoles with per-statement gutter run icons, full-width Table Data Editor custom Editor Tabs with transactional inline editing & DML preview, Database Explorer & Database Output tool windows, schema-aware SQL completion/hover/formatting/definition providers, and bidirectional MybatisX integration.
- `internal/secrets`: OS Keychain wrapper (`nativeidea.secrets.v1`) with per-data-source keys and ephemeral session cache cleared on Disconnect/Deactivate.
- `internal/tunnel`: Dual-mode SSH tunnel supporting host-managed IDE profiles (`nativeidea.ssh.v1`) and standalone pure-Go SSH loopback forwarding with strict `known_hosts` verification.
- `internal/ui`: Declarative native UI builders for Database Explorer, stateful tabbed Data Sources & Drivers modal, SQL editor toolbar, virtualized Result Data Grid & Value Inspector, Explain Plan, and Execution Log / Query History tabs.
- `internal/model`, `internal/store`, `internal/driver/{sqlite,postgres,mysql}`, `internal/sqlengine`, `internal/export`, `internal/i18n`, `assets`: Phase 1A pure-Go core engine.

## Verification

```sh
gofmt -l .
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
go test -race -count=1 -p 2 -gcflags=all=-c=2 ./...
CGO_ENABLED=1 go build -tags nativeext_plugin -buildmode=c-shared -o /tmp/libdatabase_test.dylib .
```
