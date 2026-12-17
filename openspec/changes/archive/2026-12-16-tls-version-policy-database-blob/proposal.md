---
version: 1
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: operator.** An operator runs the server on a PostgreSQL database with `sslmode=verify-full` and keeps blobs and backups in an S3-compatible store over HTTPS. The operator wants TLS 1.3 to both. An old database proxy, `pg.corp.example:5432`, speaks only TLS 1.2. The operator wants TLS 1.2 for that one destination.

The user path this part must make work:

1. **CLI.** Start the server with `--database 'postgres://...@pg.corp.example:5432/dustpan?sslmode=verify-full'` and no TLS setting.
2. **CLI.** The start fails. The error names `pg.corp.example:5432` and the setting `--tls12-destinations`.
3. **CLI.** Start again with `--tls12-destinations pg.corp.example:5432`. The start passes. The database connections use TLS 1.2.
4. **CLI.** The blob store and the backup target on `s3://` with an HTTPS endpoint use TLS 1.3. A key for the endpoint `host:port` allows TLS 1.2 for it.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The database speaks only TLS 1.2. | The start fails. The error names the `host:port` and the setting. | `opendustpan serve --tls12-destinations pg.corp.example:5432` |
| The S3 endpoint speaks only TLS 1.2. | The start fails at the conditional write probe. The error names the `host:port` and the setting. | `opendustpan serve --tls12-destinations s3.corp.example:443` |
| The URL has `sslmode=prefer`, `sslmode=allow` or no `sslmode`. | The database URL uses sslmode `<mode>` for host `<host:port>`, which can fall back to plain text. The command stops before it opens the store. | Set `sslmode=verify-full` in the database URL. |

## What Changes

- The PostgreSQL store gets the NEW option `postgres.WithTLSPolicy`. `Open` sets the minimum version of each TLS configuration of the pool, the main host and each fallback host, from the NEW method `MinVersionFor` of that `host:port`. A start that fails on the version gives the error of the NEW function `tlspolicy.WrapHandshake`.
- `pkg/dustpan` passes the option with the policy that the start builds.
- The S3 blob store of the server and of the backup target gets an HTTP client from the server. Its TLS dial takes the minimum version from the policy for the dial `host:port`.
- `pkg/blob/s3` uses a client with TLS 1.3 when the caller gives no client.
- `serve`, `host create-temp-admin`, `dustpan.OpenStore` and `postgres.Open` refuse a URL with `sslmode=prefer`, `sslmode=allow` or no `sslmode`, which pgx reads as `prefer`. With these modes, a TLS handshake that fails on the version can give a plain connection with no error. This part implements the requirement `postgres-tls-no-silent-fallback` of the change `postgres-tls-by-default`, without its setting `--allow-insecure-database`.
- `host create-temp-admin` takes `--allow-tls12` and `--tls12-destinations`, so it reaches a database that `serve` reaches.
- The reference page of the change `tls-version-policy-core` lists the database and the blob store, and the refused modes.

Out of scope: the egress HTTP client, LDAP, syslog, the launcher and the CLI (the other parts). The modes `verify-ca`, `require` and `disable` stay accepted. The change `postgres-tls-by-default` decides them.

Depends on: tls-version-policy-core

No preflight is needed. The store and the server take the policy through an option and an unexported field. Measured on main 0c7e88e4a: `rg -n 's3StoreConfig\{' --glob '*.go'` prints 4 lines in 2 files.

## Usability

- A start that fails on the version fails before the server answers a request. So the operator sees the error at once, not at the first sign-in.
- The key is the `host:port` of the URL, as the operator wrote it in `--database` or in the S3 endpoint.

## What main lacks

- The PostgreSQL pool sets no minimum version. pgx then uses the Go default, TLS 1.2. Proof: `rg -n 'MinVersion|tlspolicy' internal/store/postgres --glob '*.go'` prints nothing.
- The S3 blob store of the server uses the default HTTP client. Proof: `rg -n 'blobs3.Open' cmd/opendustpan/main.go` prints line 1589 with `nil` as the client.
- `pkg/blob/s3` uses the default client for a nil client. Proof: `rg -n 'http.DefaultClient' pkg/blob/s3/store.go` prints line 147.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Effect: The database and the blob store use TLS 1.3 unless the policy allows TLS 1.2 for the `host:port`. Decision 1 names "the database, the blob store" as examples.
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

## Open questions

Open questions: none

The questions that this part considered:

- Does the policy change `sslmode`? Yes, for the modes that can fall back to plain text. ADR 399 decision 5 says: "A handshake that fails on the version gives an error." With `sslmode=prefer`, `sslmode=allow` or no `sslmode`, pgx can make a plain connection after a version refusal. It gives no error. ADR 400 decisions 3 and 4 refuse these modes. So the server refuses them before the store opens. The other modes do not change.
- Which host is the key with several hosts in the URL? Each host of the URL is its own key. ADR 399 decision 3: "The key of a destination exception is an exact `host:port`."
- Does the blob store use the egress rules? No. The blob store is the storage of the server, not an egress destination. Only the TLS policy applies.

Drafted by the PM on 2026-12-05.
