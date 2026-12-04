---
rfc: 138
title: Post-quantum readiness
status: draft
created: 2026-12-04
---

# RFC 138. Post-quantum readiness

Status: draft. This RFC holds an open question and gives a recommendation only. It decides no security semantics. It edits no ADR.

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

### C. PQC signatures

- **C1. Release artifacts.** None are signed today (ADR 283 decision 4). When the signing ADR comes, it can choose OpenPGP with ML-DSA-65+Ed25519 (RFC 9980; go-crypto v1.5.2 has the ID), or ML-DSA with `crypto/mldsa`, or a classical signature first. Cost: depends on the signing ADR. Open: which verification tools that operators use support RFC 9980 keys. This RFC did not check them.
- **C2. Issuer tokens.** RFC 9964 defines ML-DSA for JWS. A relying party must accept the `alg`. ADR 204 chose `RS256` because one cloud accepts nothing else. A second, ML-DSA key in the JWKS costs little code (`crypto/mldsa`), but no relying party in ADR 204's list is known to accept it. This RFC did not check each one.
- **C3. Our own signatures.** Audit checkpoints, job sessions and runner proofs are signed and verified by our code only, so we choose the algorithm. Audit checkpoints are long-lived evidence, so they are the first case. A checkpoint can carry Ed25519 and ML-DSA-65 signatures together, with an `alg` field per signature. Cost: medium: a format change, key storage, the verifier, and RFC 71 question 7 (the algorithm in FIPS builds; ML-DSA is FIPS 204). Runner proofs and job sessions are short-lived; a key rotation can change them later.
- **C4. Verify tests.** Add a test that fixes the behavior of `pgpverify` for a PQC OpenPGP key: accept it with a defined minimum, or refuse it with a clear error. Cost: one table of cases.

Cost of C as a whole: medium to large, for a threat that does not exist yet for signatures.

### D. Do nothing

Cost: none. We make no claim. Security questionnaires get no answer from the docs, and an operator cannot see the hybrid key exchange that already happens.

## Recommendation

1. Option A now. It is small and makes the claims checkable. It changes no behavior.
2. C4 now, with A. It closes an undefined behavior.
3. Option B1 next, off by default, after A gives data. B2 not now.
4. C3 for audit checkpoints goes into RFC 71 question 7, not a new change.
5. C1 goes into the later signing ADR (ADR 283 decision 4), as one of its questions.
6. C2 waits: `RS256` stays (ADR 204) until a relying party in its list accepts ML-DSA.

Text we can use after option A, each with its check:

- "The server's built-in TLS uses the hybrid key exchange X25519MLKEM768 with each TLS 1.3 client that offers it." Check: the API field, or a TLS client that can offer only that group (for example `openssl s_client -groups X25519MLKEM768`, if the local OpenSSL supports the group).
- "The `opendustpan` CLI offers hybrid key exchange." Check: the counter on the server.
- "Signatures are classical today. The reference page lists each one."

Text we do not use: "quantum-safe", "quantum-proof" or "post-quantum ready" without a qualifier. Each claim names the connection and the algorithm.

## ADR check

- ADR 27 decision 1 (built-in TLS, minimum TLS 1.2). A and C keep it. B changes it for an installation that turns the setting on, so B needs an ADR that extends decision 1.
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

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). Options A and B are per process and write no shared data. C3 signs per installation.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
