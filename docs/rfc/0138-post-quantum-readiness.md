---
rfc: 138
title: Post-quantum readiness
status: discussing
created: 2026-12-04
---

# RFC 138. Post-quantum readiness

Status: discussing. The project owner chose the options on 2026-12-04 (see "Owner decision"). The ADR comes only after the owner accepts the text of this RFC. Until then this RFC edits no ADR.

## Problem

Operators and their security teams ask what an infrastructure tool does against a future quantum computer. In late 2026 the guidance moved:

- Government guidance asks for an inventory of cryptography, a move to TLS 1.3 and an earlier move to post-quantum cryptography (PQC). Deadlines for the change may move earlier. This RFC does not cite a deadline; the decision that follows it must cite the source it uses.
- NIST "remains confident in the security of our post-quantum cryptography standards" and "will soon release a revised and more aggressive deprecation timeline that emphasizes PQC deployment" ([NIST statement, 3 December 2026](https://www.nist.gov/pqc/nist-statement-implications-recent-research-cryptographic-security)). The statement gives no year. Those standards include ML-KEM (FIPS 203) and ML-DSA (FIPS 204).
- The Go standard library offers a hybrid key exchange by default: classical X25519 or ECDH together with ML-KEM (see "What main does today").

The main risk today is "harvest now, decrypt later": a recording of TLS traffic now, decrypted when a large quantum computer exists. A hybrid key exchange stops it. A signature is different: a forgery needs the quantum computer at the time of the forgery, so a classical signature stays valid until then, and a key rotation can replace it. A signature that must stay valid as evidence for many years is the exception.

OpenDustpan has no statement about this. An operator cannot see which key exchange a connection used. We want claims that an operator can check, at a small cost, not a change of all the cryptography.

The question: what do we say, what do we show, and what do we change?

## What main does today

The inventory is at commit `0a040cd16` of `main`, built with Go 1.27.4 (`go.mod`). This section describes code. It decides nothing.

### TLS key exchange

- No code in the repository sets `tls.Config.CurvePreferences`. Each TLS configuration uses the Go defaults.
- Go 1.27.4 enables by default `X25519MLKEM768`, `SecP256r1MLKEM768` and `SecP384r1MLKEM1024`, and puts them first in a fixed preference order, before `X25519`, `P-256`, `P-384` and `P-521` (`src/crypto/tls/defaults.go`, `defaultCurveEnabled` and `curvePreferenceOrder`). Pure `MLKEM1024` is in the order but is not enabled by default.
- The hybrid groups are TLS 1.3 only (`src/crypto/tls/common.go`, `isTLS13OnlyKeyExchange`). A TLS 1.2 connection uses a classical group.
- `GODEBUG=tlsmlkem=0` turns off all three hybrid groups. `GODEBUG=tlssecpmlkem=0` turns off the two NIST-curve hybrids (`defaultCurveEnabled`). The Helm chart refuses `GODEBUG` in `extraEnv` (`deploy/helm/opendustpan/values.yaml`, `values.schema.json`, `ci/refused/extraenv-godebug.yaml`).
- `tls.ConnectionState.CurveID` gives the group of each connection (`src/crypto/tls/common.go`). No code in the repository reads it. No log line, metric or API field shows it.

So, per connection:

| Connection | Code | Who controls the group | Result with a TLS 1.3 peer that offers a hybrid group |
| --- | --- | --- | --- |
| Built-in TLS of `serve` | `pkg/dustpan/dustpan.go` (`MinVersion: tls.VersionTLS12`) | Go defaults | Hybrid |
| TLS at an ingress or a reverse proxy | Helm `ingress.*`, the operator's proxy | The operator | Not ours |
| Egress HTTP client (webhooks, Git hosts, OIDC) | `internal/egress/egresshttp/egresshttp.go` | Go defaults; the peer | Hybrid when the peer offers it |
| Syslog over TLS, LDAP | `pkg/logsink/syslog/syslog.go`, `internal/ldapauth/conn.go` | Go defaults; the peer | Hybrid when the peer offers it |
| The `opendustpan` CLI | `internal/cli/client/health.go`, `backup.go`, `internal/cli/collection.go` | Go defaults; the server | Hybrid when the server offers it |
| Launcher and job proxy | `cmd/dustpan-launcher/transport.go`, `pkg/launcher/proxy/conn.go`, `forward.go` | Go defaults | Hybrid at both ends |
| PostgreSQL (pgx) and S3 clients | the driver and the SDK configuration | Go defaults; the peer | Hybrid when the peer offers it |
| The Pulumi CLI and OpenTofu | their own binaries | Their builds | Not ours |

### Signatures that the server makes

All are classical:

- The OIDC issuer: RSA 2048 with `RS256` (`internal/issuersvc/keys.go`, `sign.go`). ADR 204 decision 4 sets this, because one large cloud accepts only `RS256` (ADR 204, Context).
- The GitHub App JWT: `RS256`, which GitHub sets (`pkg/forge/github/jwt.go`).
- Audit checkpoints: Ed25519 (`pkg/audit/checkpoint.go`; ADR 60).
- Launcher job sessions and runner proofs: Ed25519 (`pkg/launcher/session/session.go`, `internal/api/runnerapi/protocol.go`; ADR 133).
- Webhook signatures and internal MACs: HMAC-SHA-256 (`pkg/notify/sign.go` and others).

### Signatures that the server verifies

OIDC ID tokens (`RS256`, `ES256`, `EdDSA`), trust-rule JWTs, header JWTs, passkeys, SSH signatures, OpenPGP provider signatures and step-up signatures. The issuer of the token or the signer chooses the algorithm. `pkg/registry/pgpverify` refuses RSA keys under 2048 bits. No test covers a PQC OpenPGP key, so its behavior for one is not specified.

### Data at rest

AES-256-GCM for the key-encryption key and the data keys (`pkg/secret/builtin.go`, `pkg/secret/secret.go`: 32-byte keys), HKDF for streams, Argon2id for passwords. These are symmetric. This RFC proposes no change to them.

### Release artifacts

A release ships `SHA256SUMS` and no signature (ADR 283 decision 4, owner: "A later ADR decides them").

### Library support today

- Go 1.27.4 has `crypto/mlkem`, `crypto/mldsa` and `crypto/hpke` in the standard library.
- `github.com/ProtonMail/go-crypto` v1.5.2, already a dependency, defines the OpenPGP algorithm IDs of RFC 9980: ML-DSA-65+Ed25519 (30), ML-DSA-87+Ed448 (31), ML-KEM-768+X25519 (35) and ML-KEM-1024+X448 (36) (`openpgp/packet/packet.go`).

### Standards today

- RFC 9964, "ML-DSA for JOSE and COSE", Proposed Standard, May 2026. JOSE `alg` values `ML-DSA-44`, `ML-DSA-65`, `ML-DSA-87`, each "Optional" to implement. <https://datatracker.ietf.org/doc/rfc9964/>
- RFC 9980, "Post-Quantum Cryptography in OpenPGP", Proposed Standard, June 2026. "A conformant implementation MUST implement ML-DSA-65+Ed25519 and ML-KEM-768+X25519." <https://datatracker.ietf.org/doc/rfc9980/>
- Hybrid composite signatures for JOSE and COSE: `draft-ietf-jose-pq-composite-sigs-07`, an active working-group draft with no RFC number. <https://datatracker.ietf.org/doc/draft-ietf-jose-pq-composite-sigs/>

## Options

### A. Document what is hybrid, and show the group of each connection

1. A reference page, `docs/reference/cryptography.md`: the tables above, with each algorithm, its purpose, who controls it, and whether it is hybrid, classical or not ours. A test checks the page against the code, for example that no `CurvePreferences` exists unless the page names it.
2. The group of each TLS connection that the server ends:
   - a debug log field `tls.group` on each handshake, from `ConnectionState.CurveID.String()`;
   - a counter `dustpan_tls_handshakes_total{version, group}`;
   - a field in an API answer that shows the caller its own connection, for example `"tls": {"version": "1.3", "group": "X25519MLKEM768"}`. When TLS ends at a proxy, the field says so (`"tls": null` and a reason), and it never guesses.
3. The same counter for egress connections, with the destination kind (webhook, Git host, LDAP, syslog).

Cost: small. One page, one handshake hook, one counter, one API field, and their tests. No new dependency. No change of behavior.

Gives: claims that an operator can check with one command, for example "With built-in TLS and a TLS 1.3 client that offers it, the server uses the hybrid key exchange X25519MLKEM768". Also data for option B: how many connections are classical today. It obeys "No magic": an effective value is visible.

Limits: it shows nothing when TLS ends at an ingress. The operator's proxy controls that hop.

### B. A setting that requires a hybrid key exchange

An installation setting, for example `tls.requireHybridKeyExchange` (start-time, default `false`). When on, the built-in listener sets `MinVersion: tls.VersionTLS13` and `CurvePreferences` to the three hybrid groups only.

- B1: the server listener only.
- B2: also the egress client. Each classical peer (an LDAP server, a syslog collector, S3, a webhook receiver, a Git host) then fails. Few operators control all of them.

Cost: small code. A TLS 1.2 client or a client with no hybrid group cannot connect. The handshake fails before HTTP, so the error is in the client's TLS library, not in our text. The server can log the refusal with the groups that the client offered (`ClientHelloInfo.SupportedCurves`). The setting changes ADR 27 decision 1 (TLS 1.2 minimum) for installations that turn it on, so it needs an ADR that extends decision 1. The setting and its changes go in the change log (ADR 63).

Gives: an enforceable control for an operator whose policy asks for it. It has no effect when TLS ends at an ingress.

With option F (TLS 1.3 by default), B no longer changes the version: TLS 1.3 is already the default. B becomes "require the hybrid groups": the setting sets `CurvePreferences` to the three hybrid groups only. B then refuses a TLS 1.3 client that offers no hybrid group. B and a TLS 1.2 exception of F cannot both hold on one listener, because the hybrid groups are TLS 1.3 only. The configuration refuses that pair at start, and the error names both settings.

### C. PQC signatures

- **C1. Release artifacts.** None are signed today (ADR 283 decision 4). When the signing ADR comes, it can choose OpenPGP with ML-DSA-65+Ed25519 (RFC 9980; go-crypto v1.5.2 has the ID), or ML-DSA with `crypto/mldsa`, or a classical signature first. Cost: depends on the signing ADR. Open: which verification tools that operators use support RFC 9980 keys. This RFC did not check them.
- **C2. Issuer tokens.** RFC 9964 defines ML-DSA for JWS. A relying party must accept the `alg`. ADR 204 chose `RS256` because one cloud accepts nothing else. A second, ML-DSA key in the JWKS costs little code (`crypto/mldsa`), but no relying party in ADR 204's list is known to accept it. This RFC did not check each one.
- **C3. Our own signatures.** Audit checkpoints, job sessions and runner proofs are signed and verified by our code only, so we choose the algorithm. Audit checkpoints are long-lived evidence, so they are the first case. A checkpoint can carry Ed25519 and ML-DSA-65 signatures together, with an `alg` field per signature. Cost: medium: a format change, key storage, the verifier, and RFC 71 question 7 (the algorithm in FIPS builds; ML-DSA is FIPS 204). Runner proofs and job sessions are short-lived; a key rotation can change them later.
- **C4. Verify tests.** Add a test that fixes the behavior of `pgpverify` for a PQC OpenPGP key: accept it with a defined minimum, or refuse it with a clear error. Cost: one table of cases.

Cost of C as a whole: medium to large, for a threat that does not exist yet for signatures.

### D. Do nothing

Cost: none. We make no claim. Security questionnaires get no answer from the docs, and an operator cannot see the hybrid key exchange that already happens.

### E. Forward secrecy for secrets at rest and in transit to a job

TLS protects a secret only while it travels. A copy at rest (the database, a backup, the memory or disk of a runner) stays readable for as long as its key exists. Option E limits how long each key exists.

**E1. Job secrets sealed to a key of the job.** The server seals the credentials of each step with HPKE (RFC 9180) to a public key that exists for one job only. The KEM is the hybrid ML-KEM-768 with X25519 (`crypto/hpke.MLKEM768X25519` in Go 1.27.4, KEM ID `0x647a`). The private key lives in memory only and is deleted when the job ends. A later leak of the database, of a log of the traffic, or of the runner then cannot decrypt the secrets of a past job.

- Who holds the key. The owner's words say "a key pair that the runner makes for that job". ADR 133 decision 13 and ADR 386 decision 3 (owner) say that the runner never holds a credential of a step. The launcher holds them: it asks for them through its job session (ADR 133 decisions 11 and 12). The launcher already makes an Ed25519 session key in memory for each job and never writes it to a disk. So this RFC proposes that the launcher makes the HPKE key pair together with its session key, and sends the public key in the same signed session exchange. The runner never sees the private key. This RFC reads "runner" in the owner's words as the launcher side of the job. If the owner means the runner process itself, that changes ADR 133 decision 13 and ADR 386 decision 3, and it is a question for the owner.
- What changes: the session exchange carries one more public key; the credentials answer is an HPKE ciphertext instead of plain JSON inside TLS; the launcher opens it and deletes the private key at the end of the claim. The TLS of the connection stays.
- Cost: medium. One public key in the session record, the seal on the server, the open in the launcher, and a hostile-case table for each layer (a wrong key, a replay to another session, a ciphertext for an ended claim). No new dependency. The format of the session exchange changes, which is free until the first tag.
- Gives: the claim "The credentials of a job are encrypted to a key that exists only for that job, with a hybrid post-quantum KEM", which a test can check.

**E2. Crypto-shredding when retention removes data.** When retention removes a unit or a state version, the server destroys the data key of that data, so that each copy of its ciphertext becomes unreadable.

Most of E2 is decided and built already:

- One item key for each history item (ADR 151 decision 1, owner, 2026-10-17). It seals each checkpoint, event payload and journal entry of a Pulumi update, each OpenTofu state version and its outputs, each stored plan and each job log version. The item key is in the blob store, not in SQL (decision 2).
- A redaction shreds the item key of one item. A purge, at the final delete of a unit (ADR 47, owner), shreds the item key of each item of the unit (decision 8). The shred operation also deletes the key blob in each backup target (decision 16), and a backup that starts after the shred skips the content (decision 18). A restore applies each redaction and purge (decision 21). So the claim "backups of the ciphertext cannot be read" holds for each target that the shred operation reached. The redaction record shows each target that it did not reach yet.
- The store deletes the stack data key in the transaction of the final delete (ADR 23 decision 5).
- Job logs: retention already redacts a closed log version with the cause `retention` (ADR 151 decision 14, ADR 152 decision 5).

What is missing:

- Retention of state versions does not exist yet. RFC 68 lists "State version history retention" as deferred (ADR 28 decision 8). E2 proposes one rule for it: when it comes, a version that retention removes goes through the shred path of ADR 151 with the cause `retention`, as job logs do. No other delete path.
- A reference page line for each claim, and a test that opens a backup made before a shred and shows that the content of the shredded item does not open after the shred operation finishes.
- The key-encryption key and the item keys are AES-256 (symmetric), so a quantum computer does not change this part.

Cost: small. A rule for the future retention change, a test, and docs. No format change.

### F. TLS 1.3 by default, with explicit exceptions

The owner calls this "belt and suspenders". TLS 1.3 is the only version by default, for incoming and outgoing connections. An operator allows TLS 1.2 only with an explicit exception in the configuration.

Today each `tls.Config` in the repository sets `MinVersion: tls.VersionTLS12` (the listener in `pkg/dustpan/dustpan.go`, `internal/egress/egresshttp/egresshttp.go`, `internal/ldapauth/conn.go`, `cmd/opendustpan/auditsinks.go`, `cmd/dustpan-launcher/transport.go`, the CLI in `internal/cli/`).

Exceptions, from the widest to the narrowest:

- For everything: one setting allows TLS 1.2 for each connection.
- Incoming: per listener.
- Outgoing: per destination, keyed by the exact `host:port`. No wildcard and no CIDR range.

Rules:

1. TLS 1.2 is the minimum everywhere. TLS 1.0 and 1.1 are never allowed, and no setting allows them.
2. The server never falls back to TLS 1.2 by itself. A failed handshake writes an error that names the destination (or the listener) and the one setting that allows TLS 1.2 for it.
3. The API shows the effective TLS policy and each exception (ADR 63: effective values). A change of an exception writes an audit record and a change log entry.
4. The counter of option A shows each exception in use: `dustpan_tls_handshakes_total{version="1.2", ...}` with the listener or the destination.
5. Before the default ships, a check lists the outgoing destinations that negotiate TLS 1.2 today. Until the first tag no installation exists (no upgrade code for an unshipped shape), so the check is a diagnostic command that reads the configured destinations and tries a TLS 1.3 handshake to each. It is not upgrade code.
6. Documentation: a reference page for the settings, and two guides, "Allow TLS 1.2 for all connections" and "Allow TLS 1.2 for one directory server". Each guide states the risk plainly. The typical case for an exception is machine-to-machine traffic inside the operator's network (an old LDAP or syslog server). Browsers, and CLIs in CI or on desktops, are the case for staying strict.

The keys of the outgoing exceptions:

- The owner's words say "the same as the egress rules". The proxy rules of the job proxy use an exact lowercase DNS name and a port (ADR 330 decision 4). The server's egress allowlist accepts more: a host name, a `*.` suffix, or a CIDR range with one port (ADR 129 decision 25, owner). So an exact `host:port` key is the same as the proxy rules and stricter than the egress allowlist. This RFC proposes exact `host:port` for TLS exceptions, as the owner says. It changes neither ADR.
- A destination that the configuration gives as an IP literal is keyed by that literal and port. A host name that resolves to many addresses is one key.

What F covers, and what it does not:

- Covered: the built-in listener, the egress HTTP client, LDAP, syslog over TLS, the launcher transport, the job proxy upstream, and the `opendustpan` CLI.
- PostgreSQL and S3: the drivers build their own TLS configuration from the DSN or the SDK. F needs a `tls.Config` hook in each. Open question 7.
- Not ours: TLS at an ingress or a reverse proxy, and the Pulumi CLI and OpenTofu binaries.

Cost: small to medium. One policy type with a constructor that checks the invariants (minimum 1.2, exact keys), its use at each `tls.Config` above, the settings and their API, the audit record, the diagnostic, two guides and a reference page. No new dependency.

Fit with ADR 27 decision 1: decision 1 says "The minimum version is TLS 1.2". F raises the default to TLS 1.3 and keeps TLS 1.2 as the lowest version that an exception allows. That changes decision 1, so F needs an ADR that changes ADR 27 decision 1. ADR 27 is not an owner-tagged decision: the owner delegated it to an agent session and "can supersede it with a new ADR" (ADR 27, Context). The owner's decision on this RFC is that source.

## Owner decision (2026-12-04)

The project owner decided on 2026-12-04, through the lead session:

1. Options as recommended: A and C4 now, B1 next. C1, C2 and C3 go into their existing questions (C1 into the signing ADR of ADR 283 decision 4, C2 waits behind ADR 204, C3 into RFC 71 question 7).
2. Add option E (forward secrecy), with E1 and E2 as follow-ups, each with its cost.
3. Option F: TLS 1.3 only by default, for incoming and outgoing connections, with explicit and granular exceptions to TLS 1.2.

The ADR follows after the owner accepts the text of this RFC.

## Recommendation

1. Option A now. It is small and makes the claims checkable. It changes no behavior. Its counter is also the data for F.
2. C4 now, with A. It closes an undefined behavior.
3. Option F next, after A, with its diagnostic first, so that each operator sees the destinations at TLS 1.2 before the default changes.
4. Option B1 after F, off by default, as "require the hybrid groups". B2 not now.
5. E1 as a follow-up, after the job session paths land. Cost medium. It gives the largest gain of E, because job credentials are the secrets that travel most.
6. E2 now as a test and a reference page line (cost small), and as a rule for the deferred state version retention: it removes a version only through the shred path of ADR 151.
7. C3 for audit checkpoints goes into RFC 71 question 7, not a new change.
8. C1 goes into the later signing ADR (ADR 283 decision 4), as one of its questions.
9. C2 waits: `RS256` stays (ADR 204) until a relying party in its list accepts ML-DSA.

Text we can use after option A, each with its check:

- "The server's built-in TLS uses the hybrid key exchange X25519MLKEM768 with each TLS 1.3 client that offers it." Check: the API field, or a TLS client that can offer only that group (for example `openssl s_client -groups X25519MLKEM768`, if the local OpenSSL supports the group).
- "The `opendustpan` CLI offers hybrid key exchange." Check: the counter on the server.
- "Signatures are classical today. The reference page lists each one."

Text we do not use: "quantum-safe", "quantum-proof" or "post-quantum ready" without a qualifier. Each claim names the connection and the algorithm.

## ADR check

- ADR 27 decision 1 (built-in TLS): "The minimum version is TLS 1.2." A and C keep it. F changes it: TLS 1.3 by default, TLS 1.2 only through an exception. B then adds the hybrid groups. ADR 27 is not owner-tagged (the owner delegated it, Context), so the owner's decision on this RFC can change it. The change is stated here for the owner, and the ADR that follows this RFC changes decision 1 with a Changed-by item.
- ADR 129 decision 25 (owner, 2026-10-18): the egress allowlist accepts a host name, a `*.` suffix or a CIDR range. F keys its exceptions by exact `host:port`, as the proxy rules of ADR 330 decision 4 do. F adds a separate list and does not change the allowlist. A destination needs both: the allowlist lets it connect, and a TLS exception lets it use TLS 1.2.
- ADR 330 decision 4 (owner, 2026-11-06): proxy rules name an exact host and a port. F uses the same key form.
- ADR 133 decisions 11 to 13 (owner) and ADR 386 decision 3 (owner): the runner never holds a credential of a step; the launcher has an in-memory session key per job. E1 puts its HPKE key in the launcher, so it keeps both. A reading of the owner's E1 words as "the runner process" would change them; that is a question for the owner (see E1).
- ADR 151 (owner): item keys and crypto-shredding of history items, also in backups. E2 keeps it and adds a rule for the deferred state version retention.
- ADR 23 decisions 4 and 5: stack data keys never rotate, and the final delete deletes them. E keeps both.
- ADR 30 and ADR 41: a backup holds the wrapped data keys and sealed OpenTofu state, never the key-encryption key. E2 keeps them.
- ADR 72 and the rule "no upgrade code for an unshipped shape": F's check before the default ships is a diagnostic, not upgrade code.
- ADR 283 decision 4 (owner): signing later, "A later ADR decides them". C1 feeds that ADR and decides nothing now.
- ADR 204 decision 4: RSA 2048 with `RS256`. C2 keeps it.
- ADR 60 and RFC 71 question 7: Ed25519 audit checkpoints, and the FIPS question. C3 adds a question to RFC 71 and changes no format now.
- ADR 133: Ed25519 runner keys. No option changes it now.
- ADR 63: settings show their effective value and go in the change log. B follows it.
- ADR 246: the chart refuses `GODEBUG`. No option needs `GODEBUG`.
- ADR 74 (no phone-home): the counter stays in the server's own metrics.

## Open questions

1. When `CurvePreferences` is set, does `GODEBUG=tlsmlkem=0` still remove the hybrid groups? A test must show it before B is specified.
2. Which API answer carries the `tls` field: an existing one, or a new `GET /api/dustpan/v1/connection`?
3. For C1: which verification tools support RFC 9980 keys, and at which versions?
4. For E1: does the owner mean the launcher side of the job (this RFC's reading, which keeps ADR 133 decision 13 and ADR 386 decision 3), or the runner process?
5. For F: where do the exceptions live: installation settings at runtime (API, audit, change log), start flags, or both? The owner asks for an audit record of each change, which points to settings.
6. For F: how do the PostgreSQL driver and the S3 client take the policy? Both build their TLS configuration from a DSN or an SDK option. Each needs a `tls.Config` hook and a test.
7. For F: do the launcher and the job proxy read the same policy from the server at the claim, or does each runner have its own configuration?
8. For F: does the `opendustpan` CLI follow the same default and need its own flag for a TLS 1.2 server behind an old proxy?

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). Options A, B and F are per process or installation settings and write no shared unit data. C3 signs per installation. E1 keys live for one claim of one installation. E2 uses the shred path of ADR 151 as it is.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
