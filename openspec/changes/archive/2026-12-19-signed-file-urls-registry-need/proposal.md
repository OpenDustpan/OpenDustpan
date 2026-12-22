---
version: 6
---

Issue: #1288.

## Why

**Persona: operator.** An operator runs two opendustpan serve instances of one installation behind a load balancer on one PostgreSQL database and one object store. Today tofu init can fail because the signed file URL that one instance made fails on the other instance. The operator must pin the registry to one instance.

The user path this change must make work:

1. **CLI.** Run tofu init against the load balancer address so requests reach any instance.
2. **Docs page.** Read the several-instances guide page for the 360 second maximum URL validity and the shared key note.
3. **API.** List provider versions and fetch the signed file URL through the API on another instance.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Database outage during the sign step leaves the file fetch without a URL. | 503 with Retry-After: 5 in the JSON:API error shape of the TFE-compatible API. Run tofu init again after the database returns. | `GET /health/ready` |
| An altered, expired or foreign-installation signed URL fails on any instance. | registry.signature-invalid with HTTP 403 and no file bytes. | `tofu init -upgrade` |

Evidence for the claims above:

- The registry protocol uses a per-instance HMAC key set through dustpan.WithRegistryURLKey with no binary flag. Without it each process makes a random key at start. Proof: pkg/dustpan/registry.go:47 (func WithRegistryURLKey), pkg/dustpan/registry.go:180 (the random key in newRegistryProtocol); issue #1288 body: A URL that one instance made fails on another instance
- Main has the session key ring with the port `sessionkeysvc.PurposeKeys`, which every instance reads from the database. Proof: internal/sessionkeysvc/purpose.go (PurposeKeys), pkg/dustpan/sessionkeys.go (newSessionRing).
- Main already has the error code for a bad signature. Proof: internal/errcode/catalog_registry.go:25 registry.signature-invalid

## What Changes

- Sign each file URL of the registry protocols (provider file, mirror file, module archive) with the purpose key `opendustpan registry-file-url v1` of the session key ring (owner decision, ADR 420 and NEW ADR 426). The URL names the session key version in `kid`.
- Verify a signed URL on any instance with a 300 second expiry plus 60 second skew, a v=1 version field, and the registry.signature-invalid refusal (403, with a denied audit entry through the denial limiter). A ring that cannot give a key answers 503 with Retry-After 5.
- Remove the per-instance random key and the option dustpan.WithRegistryURLKey (no tag shipped it, ADR 322). A server with a registry store and no session key ring does not start.

Out of scope:

- Rotation UI: the session key routes rotate the ring already.
- Cross-installation forwarding and replication.

Depends on:

- database-outage-503-shape

## Usability

Where the path still costs the person time or surprises them:

- tofu init works the first time behind a load balancer with no extra flag.
- An expired URL costs one retry: run tofu init -upgrade.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Main provides dustpan.WithRegistryURLKey to override the registry URL key. (`pkg/dustpan/registry.go:47 (func WithRegistryURLKey)`)
- Main builds the registry protocol through newRegistryProtocol. (`pkg/dustpan/registry.go:137 (func newRegistryProtocol)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 280: Milestone 7: high availability on one database** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 5 (extended).
- Changed by: ADR 281 extends decision 5; ADR 286 changes; ADR 298 extends decision 4; ADR 302 extends. Chain to the end: ADR 281, ADR 286, ADR 298, ADR 302, ADR 340, ADR 337, ADR 368, ADR 369, ADR 370.
- Current rule: this ADR, with ADR 281, 286, 298, 302.
- Quote: "Scope: one installation, active-active (owner). Milestone 7 makes one installation run active-active: two or more `opendustpan serve` instances behind one load balancer, on one PostgreSQL database and one S3-compatible object store."
- Effect: Signed registry file URLs verify on every instance of one installation.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag** (owner-tagged: decision 1, 2).

- Decisions that apply: 1 (changed), 2 (current).
- Changed by: ADR 325 changes decision 1; ADR 325 changes decision 5; ADR 325 changes decision 6; ADR 326 extends decision 1; ADR 362 changes decision 5. Chain to the end: ADR 325, ADR 326, ADR 362, ADR 363.
- Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "No migration or compatibility code for untagged shapes (owner). Until the first tag, no pull request writes migration, upgrade, compatibility, alias or data-conversion code for a schema or an API shape that no tag shipped."
- Effect: The change adds no table, no column and no migration.
- Conflict: none.

**ADR 420: Purpose keys: a key for one purpose can come from a key version** (owner-tagged).

- Decisions that apply: 3, 4, 5, 6.
- Changed by: NEW ADR 426 extends decision 4. Current rule: this ADR, with ADR 426.
- Quote: "A change that adds a purpose key adds a row to this catalog with a new ADR, and names the label, the parent, the salt and the use in its design."
- Effect: the change adds ADR 426 with the row `opendustpan registry-file-url v1`, and follows each limit of decision 3: one parent, HKDF in the ring code, a fixed label, never stored, the key ID and the label in the MAC input, the prefix `rf1.`.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Can each instance keep its own random signing key? No. ADR 280 decision 1 requires that any instance serves the installation.
- Where does the shared key come from? The owner decided (2026-12-18): signed URLs use the same signing key ring as the session of a person, with a purpose key for each use (ADR 217 and ADR 297 as ADR 420 changes them). An earlier version of this proposal derived the key from the key-encryption key and the installation ID. ADR 420 decision 3.1 allows a purpose key only from one key version, and the key-encryption key wraps the session keys, so that version is replaced.
- How does rotation work? A new session key version does not end issued URLs: the verify accepts each version that is not retired. A retire of each version, or a restore, ends issued URLs within 1 minute. The client asks for a fresh URL with tofu init.
- Does the MAC cover the namespace ID or the name? The name in the path. The verify reads no database, and the URL is not stored: it lives 360 seconds at most. A rename in that time ends the URL, which is safe.
- Does a sign need the registry read grant? Yes: the download document, the mirror version document and the module download routes check registry:read before the sign step. The sign step is not a separate API.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
