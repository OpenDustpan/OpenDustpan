## Context

The owner decided that the server enforces TLS to PostgreSQL by default, and that one config entry allows a mode with no TLS (issue #4672). The lead asked the design to decide the minimum mode, the rule for a URL with no `sslmode`, and the record of the opt-in. This design makes those calls. Each call follows the owner's words, and each has a benchmark.

## Decisions

1. **The default minimum is `verify-full`.** `require` encrypts but accepts any certificate, so a man in the middle reads every row. `verify-ca` accepts a certificate of any host that the CA signed, so with a public CA or a shared private CA another host can answer. Only `verify-full` checks the chain and the host name. The PostgreSQL manual says so in its table "SSL Mode Descriptions" (libpq, "SSL Support"), and Amazon RDS documents `verify-full` as the mode that checks the host name. pgx with `verify-full` and no `sslrootcert` uses the system roots, so a database with a public certificate needs no extra key. A private CA uses `sslrootcert=<file>`. No new CA flag is necessary. benchmark: the PostgreSQL manual, Amazon RDS "Using SSL/TLS to encrypt a connection to a DB instance" (`sslmode=verify-full`), and Go `crypto/tls`, which checks the host name by default.
2. **The setting allows the weaker modes, but never a fallback.** `--allow-insecure-database` (`DUSTPAN_ALLOW_INSECURE_DATABASE`, file key `database.allowInsecureTransport`) allows `verify-ca`, `require`, `disable` and a Unix socket. `allow` and `prefer` stay refused with the setting: the operator cannot know at start whether the connection uses TLS, so the choice is not explicit, and the "No magic" rule forbids a silent fallback. An operator who wants no TLS writes `sslmode=disable`. benchmark: ADR 387 (owner), where the opt-in allows plain HTTP but `serve` never picks a mode by itself.
3. **A URL with no `sslmode` is refused.** pgx reads it as `prefer`, so decision 2 refuses it. The server does not set `verify-full` for the operator: a value that the server adds in silence is a hidden rule, and the refusal names the one fix. The check reads the parsed configuration, not the URL text, so `PGSSLMODE` from the environment and a `service` entry count as pgx applies them.
4. **The check reads the effective configuration of each host.** pgx turns the URL into one primary configuration and a list of fallback configurations, one or more for each host (the fallback list of the parsed pgx configuration). The NEW function `postgres.TransportOf(cfg *pgconn.Config) (Transport, error)` classifies each host:
   - Each entry of the host has no TLS, and the host is a Unix socket path: `unix-socket`.
   - Each entry of the host has no TLS: `disable`.
   - One entry has TLS and another entry of the same host has none: a fallback (`allow` or `prefer`). The function returns the NEW sentinel `postgres.ErrTransportFallback`.
   - TLS with `tls.Config.InsecureSkipVerify` false and a `tls.Config.ServerName`: `verify-full`.
   - TLS with `tls.Config.InsecureSkipVerify` true and a `tls.Config.VerifyPeerCertificate` function: `verify-ca`. pgx makes `require` with a `sslrootcert` the same as `verify-ca`.
   - TLS with `tls.Config.InsecureSkipVerify` true and no `tls.Config.VerifyPeerCertificate`: `require`.
   - Any other shape: the NEW sentinel `postgres.ErrTransportUnknown` (fail closed).
   The mode of the store is the weakest mode of its hosts, in the order `verify-full`, `verify-ca`, `require`, `unix-socket`, `disable`.
5. **A Unix socket needs the setting.** libpq and pgx ignore `sslmode` on a Unix socket, so it never has TLS. The owner's words are "by default it enforces SSL", with no exception for a local path. The setting is the one escape. The mode shows as `unix-socket`, not `disable`, so a reviewer sees why the connection has no TLS. benchmark: ADR 387, where only a loopback address passes without the opt-in, and a socket is not an address that ADR 387 names.
6. **One message, the same in `serve`, the host command and `doctor`.** The NEW function `cli.CheckDatabaseTransport(t postgres.Transport, allowInsecure bool) error` returns `cli.ErrDatabaseTransport` with the reason. The text names the mode, the host, the fix and the setting (see the spec). With the setting and a weaker mode it returns nil, and the caller logs the WARN. `doctor` calls the same function: the check fails with the same text, or warns with the setting. `doctor` parses the URL with pgx and opens no connection. pgx reads the files that the URL names (`sslrootcert`, `sslcert`, `sslkey`) during the parse. The `doctor` synopsis comment changes to say so.
7. **The record.** `serve` logs one WARN line at each start with the setting and a weaker mode: `msg="the database connection has no verified TLS"`, with the attributes `mode`, `host` and `setting`. The start audit entry already holds every declared setting with its layer and effective value, so it holds `database.allowInsecureTransport`. The NEW read-only setting `database.postgres.tlsMode` holds the effective mode with the source `default` and `apply` `restart`, like the bounds of a PostgreSQL store. A `PATCH` of either key answers 409 (`settings.locked` for a key that the static layer sets, `settings.static-only` for `database.postgres.tlsMode`). The setting has `mayReduceSecurity: true`.
8. **The commands.** `serve` and `host create-temp-admin` run the check: they are the two callers of `openStore` that take a PostgreSQL URL. `dev` and `dev reset` open SQLite only and do not read the setting. A SQLite URL skips the check, and the settings API does not declare `database.postgres.tlsMode` for a SQLite store.
9. **The Helm chart.** The chart reads the URL from a Secret, so it cannot see the mode. The NEW value `database.allowInsecureTransport` (default `false`) sets `DUSTPAN_ALLOW_INSECURE_DATABASE`. The environment helper in `templates/_helpers.tpl` sets it next to `DUSTPAN_ALLOW_PLAIN_HTTP`, with the same condition form. The NEW golden case `ci/insecure-database-values.yaml` sets the value to `true`, as `ci/plain-http-values.yaml` does for plain HTTP. The schema refuses that variable in `server.extraEnv`, as it refuses `DUSTPAN_ALLOW_PLAIN_HTTP`. The default is the secure value, so the chart needs no explicit choice.
10. **No upgrade path.** No tag shipped (ADR 72). Every CI URL already says `sslmode=disable`; the test harnesses that start `serve` with such a URL pass the setting.

## Layers (security code)

| Layer | Guard | Hostile input | Test |
| --- | --- | --- | --- |
| Boundary, parse | `postgres.TransportOf` classifies the parsed configuration of each host and fails closed on an unknown shape | `sslmode=prefer`, `allow`, no `sslmode`, `PGSSLMODE=prefer` with a URL that names none, two hosts with one on `disable`, a TLS config with `tls.Config.InsecureSkipVerify` and no host name | `TestTransportOfClassifiesEachHost` (table) |
| Store adapter | `postgres.Open` refuses `ErrTransportFallback` and `ErrTransportUnknown` before it opens the pool, with no option to skip it | the same fallback URLs, given to `postgres.Open` directly | `TestOpenRefusesAFallbackTransport` |
| SDK opener | `dustpan.OpenStore` refuses a mode below `verify-full` unless the caller gives `dustpan.WithStoreInsecureTransport()` | `sslmode=disable`, `require`, `verify-ca` and a Unix socket without the option | `TestOpenStoreRefusesAnInsecureTransport` |
| Command | `cli.CheckDatabaseTransport` in `serve`, `host create-temp-admin` and `doctor`, before the store opens | each weaker mode without the setting; each fallback mode with the setting | `TestCheckDatabaseTransport` (table), `TestServeRefusesAnInsecureDatabase`, `TestDoctorAgreesWithServeOnTheDatabase` |
| Chart | the schema refuses `DUSTPAN_ALLOW_INSECURE_DATABASE` in `server.extraEnv` | the variable in `server.extraEnv` | `deploy/helm/opendustpan/ci/refused/extraenv-allow-insecure-database.yaml` (NEW) |

Each layer stops the input alone. The command check and the SDK opener check the same rule: the comment of the second check says that it is a defense-in-depth layer and names the command check that it does not rely on. A failure at any layer fails closed: the server does not start.

## Contract

```go
// internal/store/postgres (NEW file transport.go)
type TransportMode string // "verify-full", "verify-ca", "require", "unix-socket", "disable"
type Transport struct { Mode TransportMode; Host string } // the weakest host
var ErrTransportFallback = errors.New("...")
var ErrTransportUnknown = errors.New("...")
func TransportOf(cfg *pgconn.Config) (Transport, error)
func ParseTransport(url string) (Transport, error) // the pgx pool parser, then TransportOf

// pkg/dustpan
func WithStoreInsecureTransport() StoreOption

// internal/cli (NEW file dbtransport.go)
var ErrDatabaseTransport = errors.New("...")
func CheckDatabaseTransport(t postgres.Transport, allowInsecure bool) error
```

`internal/cli` may import `internal/store/postgres` only if depguard allows it. If it does not, `TransportMode` and `Transport` move to a small NEW package `internal/store/pgtransport` that both import. The implementer checks `.golangci.yml` first (task 0.2).
