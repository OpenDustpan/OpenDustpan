## Context

All instances of one installation share one database, one object store, one key-encryption key and one session key ring. Only the registry URL signing key is per-instance today.

## Decisions

1. **A purpose key of the session key ring (owner, 2026-12-18; ADR 426).** The key is the purpose key `opendustpan registry-file-url v1` (NEW `sessionkeysvc.PurposeRegistryFileURL`) of the session key version that seals now. The ring computes it with HKDF-SHA-256 and gives a MAC, never the bytes. The verify asks `VerifyingKey` for the version that the URL names, so each instance verifies the URL of each other instance. The TFE adapter takes the ring through `tfe.RegistryConfig.URLKeys` (the port `sessionkeysvc.PurposeKeys`). `newRegistryState` refuses nil keys and keys whose `SealToRetire` is not longer than 360 seconds. `pkg/dustpan` passes the ring of the store and refuses to start a registry with no ring. `dustpan.WithRegistryURLKey` and the random key go.
2. **Sign and verify shape.** NEW file internal/api/tfe/registry_signedurl.go. The query holds `v=1`, `kid`, `expires` and `sig` (`rf1.` and the base64url MAC). The MAC input holds the format, the kind (provider file or module archive), the expiry and the address fields, each as a netstring. Expiry is 300 seconds; verify allows 60 seconds skew against the verifying instance wall clock for 360 seconds maximum validity, and refuses an expiry further than 360 seconds ahead. Verify reads no database. Unknown format denies. A refusal answers 403 `registry.signature-invalid` and writes a denied audit entry (subject `registry-signed-url`) through the denial limiter, with no part of the query. A ring that cannot give a key (stale or empty) answers 503 with Retry-After 5 and `namespace.unavailable`.

## Structure

The adapter has no key bytes: it holds the port of the ring only, so no code path can make a per-instance random key.

## Risks

- A retire of each session key version, or a restore, ends in-flight URLs within 1 minute.
- Clock skew above 60 seconds refuses fresh URLs.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | Each member once, the prefix `rf1.` and 43 base64url characters, a query cap of 2048 bytes. | TestRegistryFileSignature: overlong query, repeated member, missing prefix; expect 403 registry.signature-invalid. |
| encode or contain | Netstring MAC input with the kind, constant-time compare in the ring. | TestSignedPayloadSeparatesKindsAndFields; TestRegistryFileSignature: another file, version, provider, namespace. |
| limit | 360 second maximum validity, and no expiry further than 360 seconds ahead. | TestRegistryFileSignature (after expiry), TestRegistrySignedURLClockSkew (61 seconds and 1 hour ahead). |
| authorize at point of use | Registry read grant at sign time on the download routes; the verify asks the ring for a version that is not retired. | TestRegistrySignedURLKeyRefusals (another installation, retired version, key ID outside the form). |
| fail closed | Unknown format, nil keys, short SealToRetire, no ring and a stale ring deny. | TestRegistryFileSignature (v=2), TestNewHandlerRefusesRegistryURLKeys, TestRegistryProtocol_NeedsSessionKeys, TestRegistrySignedURLRingStale. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant T as tofu init
participant B as instance B
participant A as instance A
T->>B: list provider versions
B->>B: sign with the purpose key NEW
B->>T: signed URL
T->>A: GET file
A->>A: verify with the version in kid NEW
A->>T: file bytes
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/tfe]
P2[internal/sessionkeysvc]
P3[pkg/dustpan]
P1-->P2
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| latency | 5 | ms p99 | signed URL verify on the registry file path |
| availability | 360 | s maximum validity of old URLs | after a key-encryption key change |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph untrusted[Untrusted network]
T[tofu init]
end
subgraph trust[Server process]
H[registry handler]
V[verify HMAC and expiry]
K[purpose key of the session key ring]
end
T-->H
H-->V
V-->K
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| network to registry handler | S | Forged file URL reads provider files without a grant. | boundary check | Allowlist decode with length cap. | Overlong values; expect refusal. |
| network to registry handler | S | Forged file URL reads provider files without a grant. | encode or contain | Fixed-order HMAC, constant-time compare. | Flip bytes; expect refusal. |
| network to registry handler | S | Forged file URL reads provider files without a grant. | limit | 360 second maximum validity. | Replay late; expect refusal. |
| network to registry handler | S | Forged file URL reads provider files without a grant. | authorize at point of use | Grant check at sign time. | Sign without grant; expect refusal. |
| network to registry handler | S | Forged file URL reads provider files without a grant. | fail closed | Unknown version denies. | Omit version; expect denial. |

## Contracts

**registry file URLs**

- Invariant: One installation signs with the purpose key of the session key version that seals now.
- Invariant: An expired or altered URL never grants a file read.
- sign (`registryState.signer`, `urlSigner.query`): pre: the caller passed the registry read grant check. Post: the URL carries v=1, kid, expiry and the MAC.
- verify (`registryState.verifySigned`): pre: the URL text is untrusted. Post: nil for a valid URL, else errSignedURLInvalid (403 registry.signature-invalid) or errSignedURLUnavailable (503).
