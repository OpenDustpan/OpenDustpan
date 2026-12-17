---
version: 5
---

Issue: #4660.

This change is one part of the TLS version policy. The parts, in dependency order: `tls-version-policy-core`, `tls-version-policy-egress-http`, `tls-version-policy-ldap-syslog`, `tls-version-policy-database-blob`, `tls-version-policy-launcher`, `tls-version-policy-cli`.

## Why

**Persona: operator.** An operator runs a server that sends webhooks, chat messages, audit sink events and issuer fetches. The operator wants each of these connections to use TLS 1.3. One old webhook receiver speaks only TLS 1.2. The operator wants to allow TLS 1.2 for that one `host:port` and for no other destination.

The user path this part must make work:

1. **CLI.** Start the server with no TLS setting. Each egress HTTP connection uses TLS 1.3.
2. **API.** A webhook to a receiver that speaks only TLS 1.2 fails. The delivery error names the destination and the setting `--tls12-destinations`.
3. **CLI.** Start the server again with `--tls12-destinations hooks.example.com:443`. The same webhook is delivered with TLS 1.2.
4. **API.** A webhook to another TLS 1.2 receiver still fails with the same error.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The receiver speaks only TLS 1.2. | The TLS handshake with `host:port` failed on the version. TLS 1.2 is not allowed for it. | `opendustpan serve --tls12-destinations host:port` |
| The key is in the TLS 1.2 list, but the egress rules refuse the host. | The egress rules refuse the destination. The TLS list does not change this. | `GET /api/server/egress-allowlist` |

## What Changes

- `egresshttp.Options` has the NEW field `TLS tlspolicy.Policy`. `egresshttp.ClientWith` dials TLS itself, and takes the minimum version from the NEW method `MinVersionFor` of the dial address. It wraps a version failure with the NEW function `tlspolicy.WrapHandshake`.
- `egresshttp.Client` has the NEW parameter `p tlspolicy.Policy`. A caller cannot build an egress client without a policy.
- `chat.NewSender` and the `New` function of `pkg/notify/webhook` have the NEW first parameter `p tlspolicy.Policy`. `pkg/dustpan` passes the policy that the start builds.
- The production callers of `ClientWith` set the NEW field `egresshttp.Options.TLS` from the same policy. They are the trust keys fetch, the CAS auth fetch, the GitHub forge client and the two sink families.
- The e2e helper `pkg/notify/chat/loopback_e2e.go` sets TLS 1.3.
- The sign-in clients of OpenID Connect and OAuth 2.0 (`internal/oauth`) use the policy. `oauth.Config` and `oauth.PlainConfig` have the NEW field `TLS tlspolicy.Policy`. A client with no transport, which the server uses, gets a transport that takes the minimum version from the policy: for the dial address in the TLS dial, and for the `host:port` of each request after a proxy CONNECT. A key for a provider never lowers the minimum of the connection to an HTTPS proxy. The client never falls back to `http.DefaultTransport`, which accepts TLS 1.2 for each host. `pkg/dustpan` passes the server policy to the providers of `--oidc-issuer` and `WithOIDCProvider` and to the providers that the API keeps. This covers the discovery, the token exchange with the client secret, the key set and the user information requests. ADR 399 decision 1 covers each outgoing connection, and no other part of the policy covers these clients. The sign-in clients do not use the egress rules today, and this change does not add them.

Out of scope: LDAP and syslog (`tls-version-policy-ldap-syslog`), the database and the blob store (`tls-version-policy-database-blob`), the launcher and the job proxy (`tls-version-policy-launcher`), and the CLI (`tls-version-policy-cli`).

Depends on: tls-version-policy-core

Before this change starts, a mechanical preflight pull request adds the field `TLS` to `egresshttp.Options`. Measured on main 0c7e88e4a: `rg -o 'egresshttp\.Options\{' --glob '*.go' | wc -l` prints 19, in 13 files. 13 files is more than 10, so the preflight rule applies. The preflight is not a change of `openspec/changes`.

## Usability

- The default needs no setting. An operator sets a key only for a receiver that fails, and the error names that key and the setting.
- The egress rules and the TLS list are separate. The error of each names its own setting, so the operator knows which list to change.

## What main lacks

- The egress client sets TLS 1.2 as the minimum for each host. Proof: `rg -n 'MinVersion' internal/egress/egresshttp/egresshttp.go` prints `98:			MinVersion: tls.VersionTLS12,`.
- The chat loopback helper sets TLS 1.2. Proof: `rg -n 'VersionTLS12' pkg/notify/chat/loopback_e2e.go` prints line 33.
- The sign-in clients use `http.DefaultTransport` when the caller gives no client, and the server gives none. Proof: `rg -n 'DefaultTransport' internal/oauth/client.go` prints the line in `safeClient`, and `rg -n 'HTTPClient: +nil' cmd/opendustpan/signin.go` prints the provider of the serve flags.
- No egress code reads a TLS policy. Proof: `rg -n 'tlspolicy' internal/egress pkg/notify pkg/forge internal/trustkeys internal/casauth --glob '*.go'` prints nothing.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 399: TLS 1.3 by default, with explicit exceptions to TLS 1.2** (owner-tagged: decisions 1, 2 and 9).

- Changed by: none (`docs/adr/INDEX.md`, row 399: "-"). Current rule: this ADR. The ADR merges with the pull request of the change `tls-version-policy-core`.
- Quote (decision 1): "Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2."
- Quote (decision 2): "An operator allows TLS 1.2 only through one of these: all connections of a process. one outgoing destination, for example one LDAP server."
- Quote (decision 3): "The key of a destination exception is an exact `host:port`."
- Quote (decision 4): "TLS 1.2 is the floor. No setting allows TLS 1.0 or TLS 1.1."
- Quote (decision 5): "The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it."
- Effect: Each egress HTTP connection uses TLS 1.3 unless the policy allows TLS 1.2 for its `host:port`. A version failure gives the error of decision 5.
- Conflict: none.

**ADR 27: TLS and release artifacts** (not owner-tagged).

- Changed by: ADR 212, ADR 246, ADR 278, ADR 283, ADR 387 and ADR 399. ADR 399 changes decision 1. Row 399 of the index on the branch of the core change says: "changes ADR 27 decision 1". Current rule for decision 1: ADR 399.
- Quote (decision 1): "The minimum version is TLS 1.2."
- Effect: ADR 399 replaces this line. This change follows ADR 399.
- Conflict: none.

**ADR 129 decision 25: the egress allowlist** (not owner-tagged).

- Changed by: ADR 210 (`docs/adr/INDEX.md`, row 129). Current rule: this ADR, with ADR 210. ADR 210 does not change decision 25.
- Quote (decision 25): "A model call goes through `pkg/egress` and `egresshttp`."
- Effect: ADR 399 decision 3 says that a destination needs a match in both lists to use TLS 1.2. The egress dial guard stays on before each TLS handshake. A TLS 1.2 key does not open a host that the egress rules refuse.
- Conflict: none.

## Open questions

Open questions: none

The questions that this part considered:

- Which address is the key, the URL host or the dialed IP address? The key is the `host:port` of the request URL, as the person wrote it. ADR 399 decision 3: "The host is a lowercase DNS name or an IP literal." The dial guard still checks the resolved IP address.
- Does a TLS 1.2 key open a host that the egress rules refuse? No. ADR 399 decision 3: "A destination needs a match in both lists to use TLS 1.2."
- Does the client retry with TLS 1.2 after a failure? No. ADR 399 decision 5: "The server never retries a handshake with TLS 1.2 by itself."

Drafted by the PM on 2026-12-05.
