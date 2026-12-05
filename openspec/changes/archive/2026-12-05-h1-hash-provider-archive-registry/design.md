## Context

Provider archives are untrusted zip files. The server unpacks with limits, computes the h1 hash, and reads the registry manifest file, a separate release file, for protocols.

## Decisions

1. **Bounded unpack as structure.** Add an unexported unpack function that opens the staged zip, rejects absolute paths and dot-dot entries, enforces limits on unpacked size, file count, entry size and compression ratio, counts real decompressed bytes while it reads, rejects duplicate names after case folding, and returns the h1 digest. It never reads a manifest from the zip.
2. **Archive truth from bytes.** Store H1 on registry.Archive at publish time from the unpack result, include H1 in SameContent (every release gets H1 at publish; no backfill, because no tag shipped a release without it), and derive protocols only from the manifest file (the fourth file role `manifest`, beside sums, signature and archive) with order-insensitive set match. The manifest is bounded (size limit, JSON only, version 1, protocol values 5.0 or 6.0, no empty list), is read by the bounded reader class of the archive, and is checked against the SHA256SUMS file when that file lists it (fail closed on a mismatch). No fallback to a manifest inside the zip: the public release tools publish the manifest as a separate release asset and the zip holds the binary only.

## Structure

Unexported type archiveFacts with constructor openArchiveFacts(stagedKey) that checks invariants; only the constructor unpacks bytes, and callers read H1 and protocols from its result.

## Risks

- Zip bomb exhausts disk or memory during unpack.
- Path traversal writes outside the staging directory.
- Publisher states false protocols and OpenTofu selects a provider it fails to start.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | Unpack rejects entries with absolute paths, dot-dot segments, and symlink bits, and stops past 64 MB unpacked size, 1024 files, 16 MB per file, and 100 times expansion of compressed size counted on real bytes. | Publish a zip with ../../evil, absolute /tmp/evil, symlink entry, and zip bomb entries; each publish fails with 400 and no file leaves the staging directory. |
| service | Service compares stated protocols to manifest protocols with exact set match and refuses mismatch; a request without a manifest file states the protocols or fails closed; a manifest over its size limit, not JSON, not version 1 or with an unknown value is refused; a manifest that the SHA256SUMS file lists with another digest is refused. | Publish a provider that states protocols 5.0 while the manifest states 6.0, one with an oversize, malformed, version 2 or empty-list manifest, one with a manifest that the sums file lists with another digest, and one with no manifest and no stated protocols; the service returns registry.invalid and stores nothing. |
| HTTP handler | Registry HTTP handlers check publish authorization first, then the octet-stream content type of an upload, then count request bytes during read to 32 MB, and stage bytes only after those checks. The handler does not know the role of a file, so the type of the bytes is checked at publish (service layer). | Send an oversize archive and a wrong content type with a principal without publish grant; the handler returns 403, 415, and 413 without unpacking. |
| service | Publish checks that a file with the archive role is a zip by its content, and refuses a file that is not with registry.bad-archive before it computes the hash. A client header does not decide it. | Stage a non-zip body and publish it as the archive role; publish returns 400 registry.bad-archive and stores nothing. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant Publisher
participant API as NEW_RegistryHandler
participant Unpack as NEW_Unpack
participant Service
participant Store
Publisher->>API: POST uploads archive
API->>Unpack: open staged zip with bounds
Unpack->>Service: H1
Service->>Store: compare SameContent and store
```

New imports of this change (each one allowed by the module rules):

- `internal/registry/service` imports `pkg/registry`

States and transitions after this change:

```mermaid
stateDiagram-v2
staged --> checked: bounds pass
checked --> hashed: H1 computed
checked --> refused: bounds fail
hashed --> stored: protocols match
hashed --> refused: mismatch
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| publish safety | 64 | MB max unpacked bytes | provider publish with zip archive |
| publish safety | 1024 | files max per archive | provider publish with zip archive |
| request limit | 32 | MB max request body | POST /api/dustpan/v1/namespaces/{}/registry/uploads |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph B1[publisher boundary]
P[publisher with access token] --> H[registry HTTP handler]
end
subgraph B2[unpack boundary]
H --> U[bounded zip unpack]
U --> S[publish service]
end
subgraph B3[serve boundary]
S --> D[(release store)]
T[tofu init client] --> R[registry download route]
R --> D
end
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| publisher boundary | S | Attacker without publish grant stages a malicious archive and forces unpack. | boundary check | Handler rejects paths with dot-dot and absolute entries before staging. | Send publish with traversal entry; expect 400 before staging. |
| publisher boundary | S | Attacker without publish grant stages a malicious archive and forces unpack. | encode or contain | Handler stages bytes under random key with no execution bit. | Stage hostile zip then read staging dir; expect no execution and no escape. |
| publisher boundary | S | Attacker without publish grant stages a malicious archive and forces unpack. | limit | Handler counts request bytes during read to 32 MB for chunked bodies. | Send chunked body past 32 MB; expect 413 with staged bytes deleted. |
| publisher boundary | S | Attacker without publish grant stages a malicious archive and forces unpack. | authorize at point of use | Handler checks the access token and the action `registry:publish` on the namespace registry before staging. | Send publish without grant; expect 403 with no staging. |
| publisher boundary | S | Attacker without publish grant stages a malicious archive and forces unpack. | fail closed | Handler denies on unknown content length and deletes staged bytes on error. | Send malformed upload that fails mid-read; expect denial with no orphan. |
| unpack boundary | T | Attacker uploads traversal or zip bomb archive that writes outside staging or exhausts disk. | boundary check | Unpack allowlists zip entries and rejects absolute paths and dot-dot. | Publish traversal archive; expect 400 registry.bad-archive. |
| unpack boundary | T | Attacker uploads traversal or zip bomb archive that writes outside staging or exhausts disk. | encode or contain | Unpack extracts under staging root and rejects symlinks. | Publish symlink archive; expect 400 with no write outside root. |
| unpack boundary | T | Attacker uploads traversal or zip bomb archive that writes outside staging or exhausts disk. | limit | Unpack stops past 64 MB real bytes, 1024 files, 16 MB per file, 100x ratio. | Publish zip bomb with lying headers; expect 400 on real-byte count. |
| unpack boundary | T | Attacker uploads traversal or zip bomb archive that writes outside staging or exhausts disk. | authorize at point of use | Service checks publish grant again before H1 store. | Call service unpack without grant; expect denial with no store. |
| unpack boundary | T | Attacker uploads traversal or zip bomb archive that writes outside staging or exhausts disk. | fail closed | Unpack fails closed on duplicate names and bad headers with no release. | Publish duplicate-name archive; expect 400 with no release stored. |
| serve boundary | I | Publisher states false protocols or swaps archive bytes so OpenTofu installs a provider it cannot start. | boundary check | Download validates the namespace and the type in the path against the safe subset before lookup. | Request install with a dot-dot namespace; expect 404 registry.not-found. |
| serve boundary | I | Publisher states false protocols or swaps archive bytes so OpenTofu installs a provider it cannot start. | encode or contain | Serve encodes the namespace in URLs and serves bytes with fixed content type. | Fetch a release with a hostile type name; expect safe encoding. |
| serve boundary | I | Publisher states false protocols or swaps archive bytes so OpenTofu installs a provider it cannot start. | limit | Download caps archive bytes served per request. | Fetch oversize release path; expect capped stream with no exhaustion. |
| serve boundary | I | Publisher states false protocols or swaps archive bytes so OpenTofu installs a provider it cannot start. | authorize at point of use | Download checks read grant on the namespace object. | Fetch private release without read grant; expect 403. |
| serve boundary | I | Publisher states false protocols or swaps archive bytes so OpenTofu installs a provider it cannot start. | fail closed | Service refuses false protocols and changed H1 with 400 and 409. | Publish false protocols and changed-bytes republish; expect mismatch and content-changed. |

## Contracts

**registry release**

- Invariant: H1 identifies unpacked bytes; SameContent includes H1.
- Invariant: Stored protocols equal the manifest file protocols when a manifest file is sent, else the stated protocols; a release never stores an empty list.
- `compute h1 hash`: pre: caller holds publish grant on namespace. Post: release stored with H1 over unpacked tree.
- `read protocols from manifest`: pre: the manifest file passed its bounds and the sums check. Post: stored protocols equal the manifest set.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Bounded unpack | Unpack exceeds limit mid-stream | Fix archive and publish again; staged bytes deleted. | No release stored, staged bytes deleted. |
| Protocol check | Stated protocols differ from the manifest file | Rebuild request from manifest and publish again. | No release stored. |
| Compare and store in one transaction | Changed-bytes republish race | Publish a new version with changed bytes. | One winner stored, loser gets 409. |
