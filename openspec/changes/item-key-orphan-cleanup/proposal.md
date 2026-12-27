---
version: 1
---

Issue: #1977 (the part for a key blob with no record), #3859.

## Why

**Persona: operator.** The server writes the wrapped key of a history item to the blob store before the record of the key commits. When that transaction does not commit, the blob stays. The operator expects that the server deletes such an orphan, and that a record says so.

Today nothing deletes it:

- `rg -n '\.Garbage\(' --glob '*.go' pkg internal cmd | rg -v '_test.go|secrettest/'` prints nothing. The rule of the cleanup exists in `pkg/secret/itemkeyblob.go` and has tests, but no code of the server calls it.
- `docs/guides/s3-blobs.md` says "stays in the store until a cleanup deletes it". That cleanup does not exist.
- The rule waits 1 hour (`ItemKeyBlobGracePeriod = time.Hour`). The decision says 24 hours.

#6380 moves the write of the blob to before the transaction. After that, each refused create leaves one orphan.

The user path that this change must make work:

1. **API.** The operator reads `GET /api/dustpan/v1/settings` and sees `itemKeys.orphanGrace` with the value `24h0m0s`.
2. **API.** They read the audit log of a namespace. Each run that deleted a key blob there has an entry with the count and the reason.
3. **API.** They list the grant of `housekeeping:item-key-cleanup` on a namespace and can revoke it. The cleanup of that namespace then stops, and each run writes a denied entry.
4. **Docs page.** `docs/guides/s3-blobs.md` says what the cleanup deletes, when, and what holds it back.

What the operator may meet, and the command that helps:

| What they see | Cause | Command |
| --- | --- | --- |
| A denied entry with "may not `namespace:clean-up-item-keys`" | The grant was revoked | `POST /api/server/namespaces/{namespace}/grants` with the role `housekeeping-item-key-cleanup` |
| A denied entry that names the IP allowlist | The server has no client address for its own runs | None while the list is active |
| A log line with `clock_skew=true` | The clock of the blob store differs from that of the database by more than 15 minutes, or the clock of the server by more than 2 minutes | Correct the clock, for example with `chronyc makestep` |
| A log line with `held=true` | A backup or a restore runs | None. The next run goes on |

## What Changes

- A schedule `secret.item-key-cleanup` runs each 6 hours. In each namespace it deletes the key blobs that no committed record names and that are older than 24 hours.
- The grace period of the rule becomes 24 hours.
- A new housekeeping principal `housekeeping:item-key-cleanup` does the work, with a stored grant on each namespace. A new action `namespace:clean-up-item-keys` allows it.
- Each run that deletes a blob writes an audit entry in the namespace, before the first delete of each batch.
- The cleanup deletes no key blob while a backup or a restore runs. The rule still writes and deletes its own empty clock probe.
- The settings resource shows the grace period as a read-only value.
- The rule asks the store about one page of blobs at a time, and it no longer holds the full listing in memory.

Out of scope:

- The delete of the key blob of a shredded record. `delete-redacted-content-in-live-store` builds it. A shredded record still names its blob, so this cleanup does not touch it.
- The scrub that compares records with key blobs, and the cleanup in backup targets.
- The order of the blob write and the transaction (#6380).

## Usability

- The operator does nothing. The defaults are safe.
- A delete cannot be undone. It touches only a key that no record names, so no content opens with it.
- The cleanup does not work in a namespace with an active IP allowlist, because the server has no client address for its own runs. The guide says so. The orphans then stay, and each run writes a denied entry.

## ADR check

**ADR 151: Redaction, and an item key for each history item** (owner-tagged: "The owner approved every decision of this ADR on 2026-10-17").

- Decisions that apply: 3 and 22.
- Current rule: this ADR, with ADR 154, 210, 217, 220, 384, 420. None of them changes the grace period.
- Quote (decision 22): "The orphan cleanup (issue 203) deletes a key blob with no record only after a grace period of 24 hours from the write of the blob."
- Effect: the constant becomes 24 hours. The value is not a setting that a person can change, because the decision gives one number.
- Conflict: none. The code of today conflicts with it (#3859), and this change ends that.

**ADR 154: History: seven gaps found before the implementation** (not owner-tagged).

- Decision that applies: 10.
- Quote: "A blob with no record is an orphan, and the orphan cleanup deletes it after 24 hours (ADR 151 decision 22)."
- Conflict: none.

**ADR 281: Any S3-compatible store: the database decides which write wins** (decision 11: "proposed by the author").

- Quote (decision 11): "The reaper deletes a blob only when no committed row names it and its `ModifiedAt` is older than the grace period. The grace period is 1 hour: the attempt deadline, plus the lease of 30 seconds (ADR 280 decision 8), plus a margin."
- Effect: this is the general value of the reaper. ADR 281 does not list a change of ADR 151. For item keys the owner approved 24 hours, and 24 hours also meets the reason that ADR 281 gives: it is longer than the deadline, the lease and the margin.
- Conflict: none. The longer period deletes later, never earlier.

**ADR 280: Milestone 7: high availability on one database** (decision 7).

- Effect: the cleanup takes the lease of the blob deletes, like each other deleter.
- Conflict: none.

**ADR 370, ADR 394 and ADR 433: housekeeping principals and their grants** (owner-tagged: ADR 370 decisions 1 to 4, ADR 394 decisions 1 to 5).

- Quote (ADR 370 decision 2): "Each housekeeping purpose has its own built-in service principal"
- Quote (ADR 394 decision 2): "Each sweep has its own narrow action"
- Quote (ADR 433 decision 1): "A new purpose that follows ADR 370 decision 2 and ADR 394 decision 2 adds its own role."
- Effect: one new purpose, one role on each namespace, and one new action.
- Conflict: none.

**ADR 220: Isolation between namespaces on shared infrastructure** (owner-tagged: the title).

- Quote (decision 7): "Each blob key of a namespace starts with `namespaces/<namespace ID>/`."
- Effect: the cleanup lists and deletes through the view of one namespace.
- Conflict: none.

## Open questions

none

Questions considered:

- Can a person change the grace period? No. The owner approved one number.
- One grant on the installation, or one on each namespace? One on each namespace, as the retention of history has. A key blob belongs to a namespace, and a namespace administrator can see and revoke the grant.
- Does a run with nothing to delete write an entry? No. The result of the run is in its durable operation. A denied run does write one.
- Is a key blob an orphan when a record of the same item key names another blob? Yes. A retry or a lost race leaves such a blob, and no read uses it.
