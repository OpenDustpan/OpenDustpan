---
version: 1
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: operator.** An operator signs people in through an LDAP directory and ships the audit log to a syslog collector over TLS. One old directory server, `ldap.corp.example:636`, speaks only TLS 1.2. The operator wants TLS 1.3 for each other connection, and TLS 1.2 for that one directory server only.

The user path this part must make work:

1. **CLI.** Start the server with an LDAP provider on `ldaps://ldap.corp.example` and no TLS setting.
2. **Console or CLI.** A person signs in with a password. The sign-in answers 503, as for each directory error today. The server log line `ldap directory error` names `ldap.corp.example:636` and the setting `--tls12-destinations`.
3. **Docs.** The operator reads the guide "Allow TLS 1.2 for one directory server". The guide states the risk.
4. **CLI.** Start the server again with `--tls12-destinations ldap.corp.example:636`. The sign-in passes over TLS 1.2.
5. **CLI.** A syslog sink `syslog+tls://logs.example:6514` uses TLS 1.3. With `--tls12-destinations logs.example:6514` it can use TLS 1.2.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The directory speaks only TLS 1.2. | The sign-in answers 503. The log line names the `host:port` of the directory and the setting. | `opendustpan serve --tls12-destinations ldap.corp.example:636` |
| The syslog collector speaks only TLS 1.2. | The sink logs a send failure that names the `host:port` and the setting. | `opendustpan serve --tls12-destinations logs.example:6514` |
| The directory speaks only TLS 1.1. | The same errors. No setting allows TLS 1.1. | None. Upgrade the directory. |

## What Changes

- `ldapauth.Config` gets the NEW field `TLS tlspolicy.Policy`. The method takes the minimum version for ldaps and for StartTLS from the NEW method `MinVersionFor` of the directory address in lowercase. It wraps a handshake error with the NEW function `tlspolicy.WrapHandshake` before it logs the error.
- `pkg/dustpan/ldap.go` sets the field from the policy that the start builds.
- The syslog sink of `pkg/logsink/syslog` uses TLS 1.3 when its configuration has no TLS configuration. The floor for a given configuration stays TLS 1.2.
- The syslog sinks of the server take the minimum version from the policy for the `host:port` of the sink URL. The policy comes from the egress options that `tls-version-policy-egress-http` adds to the sink configuration.
- The NEW guide `docs/guides/allow-tls12-one-directory-server.md` (ADR 399 decision 9). The TLS section of `docs/guides/ldap-sign-in.md` says TLS 1.3 and links the guide.

Out of scope: the egress HTTP client, the database, the blob store, the launcher and the CLI (the other parts).

Depends on: tls-version-policy-core, tls-version-policy-egress-http

No preflight is needed. Measured on main 0c7e88e4a: `rg -l 'ldapauth\.Config\{' --glob '*.go'` prints 4 files, which is not more than 10.

## Usability

- The person who signs in sees the same 503 as for each directory error. The details go to the operator in the log, as today. So the answer does not tell a stranger how the directory is set up.
- The guide gives the one setting, the exact key form, the risk, and the command to check the result.

## What main lacks

- The LDAP method sets TLS 1.2 as the minimum. Proof: `rg -n 'MinVersion' internal/ldapauth/conn.go` prints line 144.
- The syslog sink uses TLS 1.2 when it gets no TLS configuration. Proof: `rg -n 'VersionTLS12' pkg/logsink/syslog/syslog.go` prints lines 437, 440 and 441.
- The server sets TLS 1.2 for a syslog sink. Proof: `rg -n 'VersionTLS12' cmd/opendustpan/auditsinks.go` prints line 312.
- No guide for one directory server exists. Proof: `ls docs/guides | rg tls` prints nothing.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Effect: LDAP and syslog connections use TLS 1.3 unless the policy allows TLS 1.2 for the `host:port`. The guide of decision 9 for one directory server lands here.
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered:

- Does the sign-in answer show the version error? No. The method keeps its 503 and its step text, as for each directory error. The log line carries the wrapped error. ADR 399 decision 5 asks for an error that names the destination and the setting. The log line is that error.
- What is the key of a directory? The `host:port` of the provider URL, with the default port 636 for ldaps and 389 for StartTLS, in lowercase. ADR 399 decision 3: "The host is a lowercase DNS name or an IP literal."
- Does the floor of the syslog sink change? No. TLS 1.2 stays the floor (ADR 399 decision 4). Only the default changes.

Drafted by the PM on 2026-12-05.
