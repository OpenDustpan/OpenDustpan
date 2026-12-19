---
version: 1
---

Issue: #4672

## Why

The owner decided on 2026-12-05: "1(a) we can allow non-SSL mode with a config entry, by default it enforces SSL."

Today the server opens PostgreSQL with the database URL as the operator gives it. With `sslmode=prefer` or `sslmode=allow`, the client uses TLS only when the PostgreSQL server offers it. Otherwise it connects in plain text, with no error and no record. A URL with no `sslmode` gets `prefer`, the libpq and pgx default (`pgconn/config.go`, `configTLS`: `if sslmode == "" { sslmode = "prefer" }`). A host on the network path can thus remove TLS without a trace. `sslmode=require` encrypts but does not verify the server, and `verify-ca` does not check the host name. The PostgreSQL manual (libpq, "SSL Support", table "SSL Mode Descriptions") says that `allow` and `prefer` give no protection against an eavesdropper or a man in the middle, and that only `verify-full` protects against a man in the middle for all CA policies.

## What Changes

- By default, `serve` and `host create-temp-admin` open a PostgreSQL store only when each host of the database URL uses `verify-full`. The check reads the effective configuration that pgx parses, so `PGSSLMODE`, `sslrootcert=system` and `sslnegotiation=direct` count as pgx applies them.
- A NEW static setting allows a weaker transport: the flag `--allow-insecure-database`, the variable `DUSTPAN_ALLOW_INSECURE_DATABASE` and the configuration file key `database.allowInsecureTransport`. With it, the server also accepts `verify-ca`, `require`, `disable` and a Unix socket.
- `allow` and `prefer`, and a URL that names no `sslmode` (which pgx reads as `prefer`), are refused also with the setting. These modes fall back to plain text silently, so they are never an explicit choice.
- The refusal is one message. It names the effective mode, the host, the fix (`sslmode=verify-full`, with `sslrootcert` for a private CA) and the setting.
- With the setting and a weaker mode, `serve` logs one WARN line at each start that names the setting and the mode. The audit entry of each start holds the setting with its value and layer, as it holds every declared setting.
- A NEW read-only setting `database.postgres.tlsMode` in the settings API shows the effective mode: `verify-full`, `verify-ca`, `require`, `disable` or `unix-socket`. `database.allowInsecureTransport` shows its effective value and its layer, and is locked.
- `doctor` runs the same rule and fails with the same text, or warns with the setting.
- The Helm chart gets the value `database.allowInsecureTransport` (default `false`), which sets the variable. The schema refuses the variable in `server.extraEnv`.
- The store keeps its own layers: `postgres.Open` refuses a fallback mode always, and `dustpan.OpenStore` refuses a weaker mode unless its caller gives the NEW option `dustpan.WithStoreInsecureTransport()`.

## Out of scope

- The TLS version and the cipher suites of the connection to PostgreSQL. A separate change sets the TLS minimum of every outgoing connection.
- A NEW flag for a CA file. The URL key `sslrootcert` already names a CA file, and `sslrootcert=system` names the system pool.
- SQLite, `dev` and `dev reset`. They open no network connection to a database.
- An upgrade path. No tag shipped, so no installation has a URL that this change refuses.

## Depends on

- Main only. No other open change.

## Usability

The persona is the operator who installs the server with an external PostgreSQL database, from `docs/guides/install.md`, and the operator of a local test setup.

- An operator who follows the docs uses `sslmode=verify-full` and sees no change.
- An operator whose URL has `sslmode=require` or no `sslmode` gets one error at start: "The database URL uses sslmode prefer for host db.example, which can fall back to plain text. Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. To accept a connection without verified TLS, set sslmode=disable, require or verify-ca, and --allow-insecure-database (DUSTPAN_ALLOW_INSECURE_DATABASE)." The `doctor` command shows the same text before the first start.
- An operator of a local test database sets `sslmode=disable` and `--allow-insecure-database`, and sees one WARN line at each start.
- `GET /api/dustpan/v1/settings` shows `database.postgres.tlsMode` and `database.allowInsecureTransport`, so a reviewer sees the transport without access to the URL.

## What main already does

The fallback refusal landed on main before this change was built: `postgres.CheckNoFallback` and `refuseFallback` in `internal/store/postgres/transport.go`, the call in `Store.prepare` (`internal/store/postgres/postgres.go`), `dustpan.CheckPostgreSQLTransport` and `dustpan.ErrStoreTransportFallback` (`pkg/dustpan/store_errors.go`), and `checkDatabaseTransport` in `cmd/opendustpan/main.go`, which `serve` and `host create-temp-admin` call. `TestOpenRefusesAFallbackTransport` exists in `internal/store/postgres/tls_policy_test.go`. This change keeps those layers, moves the classifier to `internal/store/pgtransport`, and adds the rest.

- `serve` opens the store through `openStore` (`cmd/opendustpan/main.go:738 (func serveFlags.run)`)
- `openStore` is a variable that calls `dustpan.OpenStore` (`pkg/dustpan/builtin_store_handle.go:155 (func OpenStore)`)
- `poolConfig` parses the URL with the pgx pool parser and checks no TLS setting (`internal/store/postgres/postgres.go:214 (func poolConfig)`)
- `postgres.Open` opens the pool (`internal/store/postgres/postgres.go:244 (func Open)`)
- The setting `allow-plain-connections` is a static-layer setting with the file key `egress.allowPlainConnections`, locked in the settings API (`SettingDeclarations` in `internal/cli/settings_api.go:44`; the file key is at `internal/cli/settings.go:301`)
- The start writes one audit entry with each declared setting, its layer and its effective value (`cmd/opendustpan/main.go:754 (func serveFlags.writeStartEntry)`)
- `doctor` takes the settings of `serve` and opens no database (`internal/cli/doctor.go:11 (func DoctorCommand)`)
- The Helm chart refuses `PGSSLMODE` in `server.extraEnv` (`deploy/helm/opendustpan/ci/refused/extraenv-pg.yaml:14`)
- The values of the chart show `sslmode=verify-full` (`deploy/helm/opendustpan/values.yaml:85`)
- Every test URL of CI says `sslmode=disable`, for example the agent check script (`scripts/checks-agent.sh:180`)

## ADR check

- Owner decision of 2026-12-05 (issue #4672): "by default it enforces SSL", and "we can allow non-SSL mode with a config entry". This change builds both. The ADR that records the decision follows when this change merges.
- ADR 387 (owner, 2026-11-20): `serve` refuses plain HTTP off loopback, the opt-in warns at each start (decision 4), one message names the fixes (decision 2), and `doctor` agrees with `serve` (decision 7). This change follows the same form for the database. It changes no word of ADR 387.
- ADR 63 decision 10: one audit entry at each start with each declared setting. The new setting is declared, so the entry holds it with no new code path.
- ADR 250: the layers table in the design.
- ADR 72 and ADR 73: no tag shipped, so no upgrade path.
- ADR 74: no phone-home. The check reads local configuration only.
- The project instructions, "No magic": "Do not add a hidden rule, a silent fallback or an action without a record." `allow` and `prefer` are a silent fallback, so they stay refused also with the setting.

## Open questions

none
