# postgres-transport Specification

## Purpose

The transport of the connection to a PostgreSQL store: by default each host of the database URL uses `sslmode=verify-full`, one static setting allows a weaker mode with a record, and no command accepts a mode that can fall back to plain text.

## Requirements

### Requirement: postgres-tls-enforced-by-default

The server SHALL open a PostgreSQL store only when each host of the database URL uses `sslmode=verify-full`, unless the operator sets `--allow-insecure-database` (`DUSTPAN_ALLOW_INSECURE_DATABASE`, configuration file key `database.allowInsecureTransport`).

#### Scenario: verify-full starts
- **WHEN** `serve` starts with a PostgreSQL URL with `sslmode=verify-full` and without the setting
- **THEN** the server opens the store and logs no transport warning

#### Scenario: a weaker mode without the setting is refused
- **WHEN** `serve` or `host create-temp-admin` starts with a PostgreSQL URL with `sslmode=verify-ca`, `require` or `disable`, or with a Unix socket host, and without the setting
- **THEN** the command stops before it opens the store, with this error: "the database URL uses sslmode <mode> for host <host>, which does not verify the server. Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. To accept a connection without verified TLS, set --allow-insecure-database (DUSTPAN_ALLOW_INSECURE_DATABASE)."

#### Scenario: the environment counts
- **WHEN** the URL names no `sslmode` and `PGSSLMODE` is `verify-full`
- **THEN** the server opens the store, because the check reads the configuration that pgx parses

### Requirement: postgres-tls-no-silent-fallback

The server SHALL refuse a PostgreSQL URL whose effective mode can fall back to plain text (`allow`, `prefer`, or no `sslmode`), also with `--allow-insecure-database`.

#### Scenario: a fallback mode is refused with the setting
- **WHEN** `serve` starts with `--allow-insecure-database` and a URL with `sslmode=prefer`, `sslmode=allow` or no `sslmode`
- **THEN** the command stops before it opens the store, with this error: "the database URL uses sslmode <mode> for host <host>, which can fall back to plain text. Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. To accept a connection without verified TLS, set sslmode=disable, require or verify-ca, and --allow-insecure-database (DUSTPAN_ALLOW_INSECURE_DATABASE)."

#### Scenario: the store refuses a fallback alone
- **WHEN** a caller opens `postgres.Open` directly with `sslmode=prefer`
- **THEN** `postgres.Open` returns `postgres.ErrTransportFallback` (the same value as `pgtransport.ErrFallback`) and opens no connection

#### Scenario: an unknown shape is refused
- **WHEN** the parsed configuration of a host has TLS with no host name check and no certificate check function, and with a shape that is not one of the known modes
- **THEN** the classifier returns `pgtransport.ErrUnknown` (the same value as `postgres.ErrTransportUnknown`) and the server does not start

### Requirement: postgres-tls-opt-in-is-recorded

The server SHALL record each start with a weaker transport, and SHALL show the effective transport in the settings API.

#### Scenario: the opt-in warns at each start
- **WHEN** `serve` starts with `--allow-insecure-database` and `sslmode=disable`
- **THEN** the server logs one WARN line "the database connection has no verified TLS" with the attributes `mode=disable`, the host and `setting=allow-insecure-database`, and the start audit entry holds `database.allowInsecureTransport` with the value `true` and its layer

#### Scenario: the settings API shows the transport
- **WHEN** a caller with `server:read-settings` reads `GET /api/dustpan/v1/settings` on a server over PostgreSQL
- **THEN** the answer holds `database.postgres.tlsMode` with the effective mode and `locked: true`, and `database.allowInsecureTransport` with its effective value, its source and `mayReduceSecurity: true`

#### Scenario: a PATCH is refused
- **WHEN** a caller sends a `PATCH` that sets `database.postgres.tlsMode` or `database.allowInsecureTransport`
- **THEN** the server answers 409 with `settings.static-only` or `settings.locked` and changes nothing

### Requirement: postgres-tls-doctor-agrees

The `doctor` command SHALL run the same transport rule as `serve`.

#### Scenario: doctor fails with the same text
- **WHEN** `doctor` runs with the settings that `serve` refuses for the transport
- **THEN** the database check fails with the same text as `serve`, and with the setting and a weaker mode it warns
