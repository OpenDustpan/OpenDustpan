---
version: 1
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: operator.** An operator runs `opendustpan backup` and `opendustpan collection list` from a workstation against a running server. The operator wants TLS 1.3 for each call. One old installation sits behind a load balancer that speaks only TLS 1.2. The operator wants to allow TLS 1.2 for that call, and knows which setting does it.

The user path this part must make work:

1. **CLI.** `opendustpan backup --server https://dustpan.example` uses TLS 1.3, with or without `--ca-file`.
2. **CLI.** Against a server that speaks only TLS 1.2, the same command fails. The error names `dustpan.example:443` and `--allow-tls12`.
3. **CLI.** `opendustpan backup --server https://dustpan.example --allow-tls12` passes over TLS 1.2. `DUSTPAN_ALLOW_TLS12=true` does the same.

Errors the person may hit, and the one command that helps:

| Error | What the CLI prints | The command that helps |
| --- | --- | --- |
| The server speaks only TLS 1.2. | The command fails. The error names the server `host:port` and `--allow-tls12`. | `opendustpan backup --server https://dustpan.example --allow-tls12` |
| `--allow-tls12` has a value that is not a boolean. | A usage error that names the flag. | `opendustpan backup --help` |

## What Changes

- Each CLI command that calls a running server takes the NEW flag `--allow-tls12` (NEW variable `DUSTPAN_ALLOW_TLS12`, ADR 399 decision 7). These are the commands that take `--ca-file` today.
- The two HTTP clients of these commands take the NEW parameter `allowTLS12`. They build a policy with the constructor of the core change and no destination keys. They set the minimum version from the policy for the server `host:port`. This holds with and without `--ca-file`. Today a call with no `--ca-file` uses the Go default, TLS 1.2.
- A handshake error goes through the wrap function of the core change. The error names the server `host:port` and `--allow-tls12`.
- The readiness probe of `opendustpan health` uses TLS 1.3. It dials the local server, and each server listener accepts TLS 1.3, so it needs no flag.
- `docs/reference/configuration.md` adds `--allow-tls12` to each row of the client command table.

Out of scope: the server settings, the launcher and the other parts. The CLI reads no server setting (ADR 399 decision 7).

Depends on: tls-version-policy-core

No preflight is needed. The change adds a parameter to 2 unexported functions with 12 callers in `internal/cli`. It adds no struct field that a literal in more than 10 files sets.

## Usability

- The flag has the same name and variable as the server setting. An operator who knows one knows the other.
- The CLI never retries with TLS 1.2 by itself (ADR 399 decision 5). The operator sees the version error and the one flag that helps.
- The CLI has no destination list. It calls one server per run, so the setting for all connections is enough (ADR 399 decision 7).

## What main lacks

- The clients with `--ca-file` set TLS 1.2. Proof: `rg -n 'tls.VersionTLS12' internal/cli --glob '*.go'` prints `internal/cli/client/backup.go:278`, `internal/cli/collection.go:299` and `internal/cli/client/health.go:154`.
- The clients with no `--ca-file` use the Go default. Proof: `rg -n 'http.Client\{Timeout' internal/cli/client/backup.go internal/cli/collection.go` prints `internal/cli/client/backup.go:241` and `internal/cli/collection.go:266`, the two clients with no transport.
- The CLI has no `--allow-tls12`. Proof: `rg -n 'allow-tls12' internal/cli --glob '*.go'` prints nothing on main.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Quote (decision 7): "The `opendustpan` CLI has `--allow-tls12` (`DUSTPAN_ALLOW_TLS12`) for its connection to the server."
- Effect: The CLI uses TLS 1.3 unless `--allow-tls12` is set. It reads no server setting.
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered:

- Does the CLI take `--tls12-destinations`? No. ADR 399 decision 7 gives the CLI `--allow-tls12` only.
- Does the readiness probe need the flag? No. It dials the local server, and decision 1 keeps TLS 1.3 on each listener. Decision 2 allows TLS 1.2 in addition, never in place of TLS 1.3.
- Which commands take the flag? Each command that takes `--ca-file`, because those are the commands that call a running server. `docs/reference/configuration.md` lists them.

Drafted by the PM on 2026-12-05.
