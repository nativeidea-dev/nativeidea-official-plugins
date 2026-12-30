# Database Plugin for NativeIDEA

Official first-party **Database** plugin (`nativeidea.database`) for NativeIDEA, built with 100% pure-Go database drivers (zero CGO inside drivers) for PostgreSQL, MySQL/MariaDB, SQLite, and Redis.

## Architecture

- **Plugin Manifests & C-ABI Bridge (`nativeidea-plugin.yaml`, `nativeext.yaml`, `nsgo_nativeext.h`, `main.go`, `callbacks.go`, `stub_nocgo.go`)**: Resident Go `-buildmode=c-shared` plugin targeting all 6 desktop platforms (`macos_arm64`, `macos_x64`, `linux_x64`, `linux_arm64`, `windows_x64`, `windows_arm64`) over NativeIDEA Plugin SDK `v0.5.0` (requires NativeIDEA `>= 0.1.7`).
- **Controller & Async Runtime (`controller*.go`)**: Non-blocking async DB/network execution under a cancellable root context, zero mutexes held across `invoke_host`, Restricted Mode / Read-Only / Destructive SQL & Redis guards, persistent SQL & Redis Query Consoles with per-statement gutter run icons, full-width Table Data Editor & Redis Key Inspector custom Editor Tabs with transactional inline editing & DML preview, Database Explorer (including Redis namespace-grouped key tree & cursor pagination) & Database Output tool windows, schema-aware SQL completion/hover/formatting/definition providers, Connection URL / JDBC / `.env` quick import, environment color tag badges, host-brokered `nativeidea.database.v1` read-only schema provider (`nativeidea.database.schema`), and bidirectional MybatisX integration (`generateFromDatabase` with `generateFromDdl` fallback).
- `internal/secrets`: OS Keychain wrapper (`nativeidea.secrets.v1`) with per-data-source keys and ephemeral session cache cleared on Disconnect/Deactivate.
- `internal/tunnel`: Dual-mode SSH tunnel supporting host-managed IDE profiles (`nativeidea.ssh.v1`) and standalone pure-Go SSH loopback forwarding with strict `known_hosts` verification.
- `internal/ui`: Declarative native UI builders for Database Explorer, stateful tabbed Data Sources & Drivers modal, SQL/Redis editor toolbar, virtualized Result Data Grid & Value Inspector, Explain Plan, Environment Tag badges, and Execution Log / Query History tabs.
- `internal/model`, `internal/store`, `internal/driver/{sqlite,postgres,mysql,redis}`, `internal/sqlengine`, `internal/export`, `internal/i18n`, `assets`: pure-Go core engine.

## Verification

```sh
gofmt -l .
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
go test -race -count=1 -p 2 -gcflags=all=-c=2 ./...
CGO_ENABLED=1 go build -tags nativeext_plugin -buildmode=c-shared -o /tmp/libdatabase_test.dylib .
```
