---
version: 2
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: platform engineer.** A platform engineer runs `opendustpan serve` with `--tls-cert` and `--tls-key`. The engineer wants TLS 1.3 on the listener, with no setting. One old load balancer in front of the server speaks only TLS 1.2. The engineer wants to allow TLS 1.2 for all connections of the server, see the effective value, and read the risk first.

The user path this part must make work:

1. **CLI.** The server starts with `--tls-cert` and `--tls-key` and no TLS version setting. A client that offers TLS 1.3 connects. A client that offers only TLS 1.2 fails. The server log names the listener, the client address and the setting `--allow-tls12`.
2. **Docs.** The engineer reads `docs/reference/tls.md` and the guide "Allow TLS 1.2 for all connections". The guide states the risk.
3. **CLI.** The server starts with `--allow-tls12`. The client that offers only TLS 1.2 connects.
4. **API.** `GET /api/dustpan/v1/settings` shows `tls.allowTLS12` as `true`, with the source `flag`. A `PATCH` of the key answers 409 with `settings.static-only`.
5. **CLI.** The server starts with `--tls12-destinations '*.corp.example:636'`. It stops before it listens. The error names the setting and the rule.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A client offers only TLS 1.2. | The handshake fails. The server log names the listener, the client address and `--allow-tls12`. | `opendustpan serve ... --allow-tls12` |
| A key is a wildcard, a CIDR range or has no port. | The start stops. The error names `--tls12-destinations` and the rule. | `opendustpan serve ... --tls12-destinations ldap.corp.example:636` |
| A `PATCH` of a TLS key. | The API answers 409 with `settings.static-only`. | `opendustpan serve ... --allow-tls12` |

## What Changes

- The NEW package `pkg/tlspolicy` holds the policy. It has the type, the constructor and the minimum version of a destination and of a listener. It also has the two sentinels and the wrap function. The package is in `pkg/`, so the launcher packages can import it (the launcher rule of `.golangci.yml`: "The launcher contract never imports internal code.").
- The server gets two NEW static settings: `--allow-tls12` (`DUSTPAN_ALLOW_TLS12`, file key `tls.allowTLS12`) and `--tls12-destinations` (`DUSTPAN_TLS12_DESTINATIONS`, file key `tls.tls12Destinations`). The settings resource shows them. The database does not hold them.
- The start builds the policy with `tlspolicy.New` and stops on an error.
- `dustpan` gets the NEW option `WithTLSPolicy`. The built-in listener takes its minimum version from `Listener()`. Its default is TLS 1.3.
- The listener logs a handshake that fails on the version. The line names the listener address, the client address, the highest version that the client offers and `--allow-tls12`.
- The NEW reference page `docs/reference/tls.md` and the NEW guide `docs/guides/allow-tls12-all-connections.md`.
- The NEW capability `tls-version-policy`. The other parts add requirements to it.

Out of scope: each outgoing connection. The other parts of the list above cover them. The hybrid groups setting (B1 of RFC 138) does not exist on main. Its own change adds the start check of ADR 399 decision 11.

Depends on: none. ADR 399 must be on main first (pull request #4661).

No preflight is needed. The serve flags struct gets two fields, and `rg -l 'serveFlags\{' cmd/opendustpan` prints 1 file. The `settings` struct of `dustpan` has no literal outside its constructor.

## Usability

- With no setting, the server is at TLS 1.3. The operator does nothing.
- The setting names say what they allow. The key form is the form of the proxy rules: exact `host:port`.
- A bad key stops the start before the listener opens. The error names the setting and the rule.
- The settings resource shows the effective values and their source. The reference page lists each connection that each setting covers.
- The guide states the risk before the command.

## What main lacks

- The listener allows TLS 1.2. Proof: `rg -n 'MinVersion: tls.VersionTLS12' pkg/dustpan/dustpan.go` prints the line of `tlsConfig`.
- The option comment says TLS 1.2. Proof: `rg -n 'The minimum version is TLS 1.2' pkg/dustpan/dustpan.go` prints the comment of `WithTLS`.
- No TLS version setting exists. Proof: `rg -n 'tls12' internal/cli/settings.go` prints nothing.
- No policy package exists. Proof: `rg -l tlspolicy --glob '*.go'` prints nothing.
- No TLS reference page exists. Proof: `ls docs/reference/tls.md` fails.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Quote (decision 6): "They come from a flag, a variable or the file only. The database layer does not hold them."
- Quote (decision 8): "The start refuses a key that is not valid. The error names the setting and the rule, never a value of another setting."
- Quote (decision 9): "A reference page lists each setting, its default and the connections it covers."
- Effect: This part builds the policy, the two server settings, the listener and the first guide. The second guide ("Allow TLS 1.2 for one directory server") is in the part `tls-version-policy-ldap-syslog`. The listener has no destination key, so only `--allow-tls12` changes it (decision 2: "There is no exception for one listener.").
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

**ADR 63: the configuration file** (not owner-tagged).

- Effect: The two settings are file keys of the serve settings. A file key with no database value is static, so the settings API refuses a write and shows the source.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered:

- Where is the package? In `pkg/tlspolicy`. The launcher rule of `.golangci.yml` refuses `internal` imports in the launcher packages, and the launcher part needs the package.
- Does a destination key change the listener? No. ADR 399 decision 2: "There is no exception for one listener."
- Is a setting held in the database? No. ADR 399 decision 6: "The database layer does not hold them."
- Does the start check B1 with `--allow-tls12`? Not in this part. B1 does not exist on main. Its change adds the check of ADR 399 decision 11.

Drafted by the PM on 2026-12-05.
