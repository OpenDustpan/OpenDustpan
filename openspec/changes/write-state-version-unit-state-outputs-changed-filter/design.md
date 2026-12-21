## Context

A follows trigger with when applied starts after each apply. This part writes a digest in publishUnitState and adds a compare before dispatch, so only a changed root-outputs set starts follower plans.

## Decisions

1. **Digest at final write.** publishUnitState stores one root-outputs digest with each apply-counting final state version, in the same fenced transaction. The digest is an HMAC-SHA256 with a key that only the server holds. The input is the namespace ID, the tool, the unit ID and the canonical root outputs sorted by name, each with name, type tag, secret mark and value. For a Pulumi secret output the value is the ciphertext. RFC 24 expects that the Pulumi CLI keeps it for an unchanged secret. A test with the real CLI must check that. If the ciphertext changes, a follower plans once more than needed and misses no change. The digest is computed before the transaction opens.
2. **Compare in Dispatcher.Upstream.** Dispatcher.Upstream compares the new apply-counting final version with the immediate previous one of the same source. It skips followers with when outputs-changed when the digests match. A missing digest counts as changed. Refresh, preview and destroy versions never move the prior pointer.
3. **No digest leaves the server.** No API field, audit entry, log value or notification holds the digest. The skipped outcome carries the reason outputs-unchanged and the version pair only.

## Structure

A digest type with unexported fields. Only its constructor builds the stored bytes, and it refuses a short key, and an empty namespace ID, tool or unit ID. The compare runs in constant time.

## Risks

- Canonicalization drifts between Pulumi and OpenTofu shapes.
- Versions without a digest start one extra round of follower plans.
- Two applies serialize on the source unit write, so compares read committed digests in version order; a restart replays dispatch with the same version pair.

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant publishUnitState
participant Store
participant Dispatcher.Upstream
participant Followers
publishUnitState->>Store: store digest
Dispatcher.Upstream->>Store: load new and prior digests
Dispatcher.Upstream->>Followers: start or skip
```

States and transitions after this change:

```mermaid
stateDiagram-v2
final_with_digest --> dispatched
final_with_digest --> skipped_outputs_unchanged
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 100 | percent of unchanged-output applies that start zero plans | follows dispatch with when outputs-changed |
| confidentiality | 0 | secret values exposed in API, logs, or notifications | digest storage and skipped outcomes |

## Threat model

Data flow and trust boundaries:

```mermaid
Tool CLI to tool API to publishUnitState to the final-version store to Dispatcher.Upstream to the job service; the digest stays in the store.
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| final-version store | I | Digest leaks a secret output value to a reader of versions or triggers. | encode or contain | The digest is an HMAC with a key that only the server holds, over the namespace and the unit too. | Read the stored digest with a guess of the secret value and without the key; no match. The same outputs in another unit give another digest. |
| final-version store | I | Digest leaks a secret output value to a reader of versions or triggers. | fail closed | Keep the digest in a server-only column that no API answer reads. | Call each outputs and trigger route and search the answers for digest bytes. |

## Contracts

**final state version**

- Invariant: Each apply-counting final version carries one root-outputs digest and no output value.
- Invariant: The digest never leaves the server.
- `outputs-changed gate`: pre: New and prior apply-counting final versions are readable.. Post: Followers with when outputs-changed start only when digests differ.; Skipped followers record reason outputs-unchanged..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Store digest in publishUnitState | Digest write fails. | Fail the fenced transaction; no dispatch runs. | No new final version; followers start nothing. |
| Compare in Dispatcher.Upstream | Prior digest missing. | Treat as changed once; the digest is stored on the next final write. | One extra round of follower plans, then filtered. |
| Compare in Dispatcher.Upstream | Restart between final write and dispatch. | Replay dispatch from the stored final version with the same version pair. | No double start and no missed start for that pair. |
