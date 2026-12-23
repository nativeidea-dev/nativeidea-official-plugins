# Database Plugin for NativeIDEA

Official first-party **Database** plugin (`nativeidea.database`) for NativeIDEA, built with 100% pure-Go database drivers (zero CGO inside drivers) for PostgreSQL, MySQL/MariaDB, and SQLite.

## Architecture (Phase 1A — Pure-Go Core Engine)

- `internal/model`: Domain models for data sources (strictly secret-free), schema catalogs, query results with inline truncation metadata, grid edit deltas, and query history entries.
- `internal/store`: User-local JSON/JSONL persistence with `0700`/`0600` permissions, atomic temp-file + rename writes, bounded query history, per-project bindings, schema cache, and credential-free `.nativeidea/datasources.yaml` import/export.
- `internal/driver`: Unified `Driver`/`Session` interface, TLS/mTLS config builder (`disable`/`prefer`/`require`/`verify-ca`/`verify-full`), safe `WHERE` filter validation, and cell truncation helpers.
  - `internal/driver/sqlite`: Pure-Go Wasm/wazero SQLite (`github.com/ncruces/go-sqlite3`), full introspection, DDL, `EXPLAIN QUERY PLAN`, `mode=ro` + `PRAGMA query_only = ON` read-only enforcement, context cancellation, and `rowid`/PK editable metadata.
  - `internal/driver/postgres`: Pure-Go PostgreSQL (`github.com/jackc/pgx/v5`), custom SSH `DialFunc` hook, TLS/mTLS, 3-layer read-only (`default_transaction_read_only=on` + `SHOW transaction_read_only`), server-side `CancelRequest`, `pg_catalog` introspection, DDL synthesis, and `EXPLAIN (FORMAT JSON)`.
  - `internal/driver/mysql`: Pure-Go MySQL/MariaDB (`github.com/go-sql-driver/mysql`), zero-leak per-session `RegisterDialContext`/`RegisterTLSConfig`, `SET SESSION TRANSACTION READ ONLY`, server-side `KILL QUERY <CONNECTION_ID()>`, `information_schema` introspection, `SHOW CREATE TABLE`, and `EXPLAIN FORMAT=JSON`.
- `internal/sqlengine`: Dialect-aware SQL statement splitter (quotes, nested comments, PostgreSQL dollar-quoting, `DELIMITER`), read-only & destructive statement classifier (CTE-aware), strictly parameterized DML generator, deterministic SQL formatter, and schema/alias-aware completion & hover engine.
- `internal/export`: Streaming CSV (RFC 4180), TSV, JSON, dialect-escaped SQL `INSERT`, and GitHub-flavored Markdown exporters.
- `internal/i18n`: Bilingual `en` / `zh-Hans` catalog with 1:1 key parity verification.
- `assets`: Custom sanitized SVG plugin and explorer node icons.

## Verification

```sh
gofmt -l .
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./...
CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
```
