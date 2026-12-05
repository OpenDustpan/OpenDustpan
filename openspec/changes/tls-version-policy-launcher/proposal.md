---
version: 1
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: platform engineer.** A platform engineer runs jobs on runners. Each phase runs in `dustpan-launcher`, which calls the server and runs the job proxy for the steps. The engineer wants TLS 1.3 for the call to the server and for each upstream of the job proxy. One internal package registry, `registry.corp.example:443`, speaks only TLS 1.2. The engineer wants TLS 1.2 for that registry only.

The user path this part must make work:

1. **CLI.** The launcher starts with `--server https://dustpan.example` and no TLS flag. Its calls to the server use TLS 1.3.
2. **Job.** A step calls `registry.corp.example:443` through the job proxy. The call fails. The record of the proxy names `registry.corp.example:443` and the flag `--tls12-destinations`.
3. **CLI.** The launcher starts with `--tls12-destinations registry.corp.example:443`. The same call passes over TLS 1.2.
4. **CLI.** The launcher starts with `--tls12-destinations '*.corp.example:443'`. It stops with the exit code 64. The error names the flag and the rule.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An upstream of the job proxy speaks only TLS 1.2. | The step gets a proxy error. The record names the `host:port` and the flag. | `dustpan-launcher run ... --tls12-destinations registry.corp.example:443` |
| The server speaks only TLS 1.2. | The launcher stops. The log names the server `host:port` and the flag. | `dustpan-launcher run ... --tls12-destinations dustpan.example:443` |
| A key is a wildcard, a CIDR range or has no port. | The launcher stops with the exit code 64. The error names the flag and the rule. | `dustpan-launcher run ... --tls12-destinations host:port` |

## What Changes

- The launcher reads the two flags of ADR 399 decision 7: `--allow-tls12 true|false` and `--tls12-destinations host:port,...`. Each launcher flag takes a value, so the boolean is `true` or `false`.
- `launcher.Args` gets the NEW fields `AllowTLS12` and `TLS12Destinations`. `launcher.Command` renders them when they are set.
- The launcher builds its policy with `tlspolicy.New`. Its transport to the server takes the minimum version from the NEW method `MinVersionFor` of the server `host:port`.
- `proxy.Config` of the job proxy gets the NEW field `TLS tlspolicy.Policy`. The upstream TLS takes the minimum version from the policy for the `host:port` of the rule. The TLS that the proxy ends for a step takes `Listener()`.
- `runnerproxysvc.Config` gets the NEW field `TLS tlspolicy.Policy` and passes it to the job proxy.
- `docs/reference/launcher.md` lists the two flags.

The launcher rule of `.golangci.yml` says: "The launcher contract never imports internal code." It applies to `**/pkg/launcher/**`. The core change puts the policy in `pkg/tlspolicy`, so `pkg/launcher` and `pkg/launcher/proxy` can import it. This part does not change the linter rule.

Out of scope: the server, the CLI and the other parts. The wiring of the job proxy into a runner binary is not in this part. `rg -l runnerproxysvc --glob '*.go'` on main prints only files in `internal/runnerproxysvc`.

Depends on: tls-version-policy-core

No preflight is needed. Measured on main 0c7e88e4a: the literals of `proxy.Config` are in 2 files, of `runnerproxysvc.Config` in 5 files, and of `launcher.Args` in 2 files.

## Usability

- The flags have the same names and key form as the server settings. An operator who knows one knows the other.
- A bad key stops the launcher at once with the exit code 64, like each other usage error of the launcher.
- No binary reads the policy of another binary (ADR 399 decision 7). The server settings do not change the launcher.

## What main lacks

- The launcher transport sets TLS 1.2. Proof: `rg -n 'VersionTLS12' cmd/dustpan-launcher/transport.go` prints line 57.
- The job proxy sets TLS 1.2 for each upstream and for the TLS that it ends. Proof: `rg -n 'VersionTLS12' pkg/launcher/proxy --glob '*.go'` prints `pkg/launcher/proxy/forward.go:593` and `pkg/launcher/proxy/conn.go:370`.
- The launcher has no TLS flag. Proof: `rg -n 'tls12' pkg/launcher/launcher.go` prints nothing.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Quote (decision 7): "The launcher (`dustpan-launcher`) has the same two flags. They apply to its connection to the server and to the connections of its job proxy."
- Effect: The launcher and the job proxy use TLS 1.3 unless the flags allow TLS 1.2. The TLS that the proxy ends for a step is a listener, so only `--allow-tls12` changes it (decision 2: "There is no exception for one listener.").
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

**ADR 330 decision 4: proxy rules are plain data** (not owner-tagged).

- Changed by: ADR 353 extends decisions 2, 4 and 7 (`docs/adr/INDEX.md`, row 330). Current rule: this ADR, with ADR 353.
- Quote (decision 4): "`host`, an exact DNS name in lowercase, and `port` (default 443)"
- Effect: The key of a TLS 1.2 exception has the same form as the host and the port of a proxy rule. The job proxy looks up `host:port` of the rule as it is.
- Conflict: none.

## Open questions

Open questions: none. The questions that this part considered:

- What is the key of a proxy rule? The `host` and the `port` of the rendered rule, as they are. ADR 330 decision 4 gives the same form as ADR 399 decision 3.
- Does the TLS that the job proxy ends for a step follow a destination key? No. It is a listener. ADR 399 decision 2: "There is no exception for one listener."
- Does the launcher read the server settings? No. ADR 399 decision 7: "No binary reads the TLS policy of another binary."

Drafted by the PM on 2026-12-05.
