---
rfc: 154
title: Which blueprint retries share a key and which Git writes prove a revision
status: draft
created: 2026-12-27
---

# RFC 154. Which blueprint retries share a key and which Git writes prove a revision

Status: draft. Proposed by the agent. No decision has been made.

## Problem

The [blueprints proposal](../../openspec/changes/blueprints/proposal.md#adr-check)
records three differences in keys and one in evidence (#6269, #6467).
The accepted rules still apply. ADR 286 renamed Catalog to Self-service.

- [ADR 115](../adr/0115-quotas-and-reservations.md) decisions 5 and 6 use
  `<request ID>/<revision>` for a reservation and add `/quota` for settlement.
  In `internal/selfservicesvc/requests.go`, the service prepares a random
  reservation ID before the store assigns a new request ID.
- [ADR 116](../adr/0116-request-states-jobs-approvals-and-freezes.md)
  decision 5 uses the same pair for start. ADRs 222 and 225 change approvals.
  A restore keeps durable operations (ADR 72 decision 5 and ADR 100 decision 13).
  Restore a backup at revision 4 after revision 5 ran. The next revision 5
  could find the old job or an operation that already ended.
- ADR 116 decision 9 accepts the next final version at the exact Git commit,
  or the next one after render if the tool reports no commit. Neither a string
  from a tool nor arrival order proves who wrote state for which revision.
  ADR 299 changes approvals. An approval alone cannot identify a state write.
  Today `selfservicestore.StateMarker` requires an owned, successful write
  with a job token and a matching nonempty job. Git origin without a job
  differs from an API request with a write-back job.

## Options

1. Do nothing. Keep the affected paths closed. The differences remain open.
2. Allocate the request ID before reserve in the submit transaction. Use
   the literal pair for the reservation. To use it for durable work too,
   prevent reuse of numbers across restores. This needs a source of numbers
   that survives each restore. It also must separate two ends of the same
   restored create. Deleting operation history would lose the replay guard.
3. Keep the stored IDs below. This avoids renumbering requests. Each caller
   must load the stored identity. A request number alone cannot recover it.
   For Git, keep automatic completion off unless the server can verify a
   binding to the write. This can leave a legitimate revision waiting.

## Proposal

These are agent recommendations for a future decision. They do not amend
the ADRs or enable a route. Render remains a separate change.

### One effect per intent

| Scope | Identity and retry rule |
| --- | --- |
| Submit | Apply [ADR 210 decision 6](../adr/0210-the-tool-neutral-api-prefix-paths-actions-versions-and-style.md). Scope the client key by principal, method and path. Recheck current authority before replay. Within 24 hours return the first authorized answer for the same input. |
| Create | Persist the opaque reservation ID with the revision. Retry Reserve with that ID in that namespace and the same keys. Refuse a different binding. A superseding create takes over the open reservation and moves its deadline in the same transaction. |
| Start | The store generates one key ID per new revision. Persist it. Use `K = <request ID>/<revision>/<key ID>` for start, job start and job recovery, including expiry before the job ID is saved. |
| End | Use `K/quota` for ordinary quota work. Retry the same operation. Settle once on apply or a failed create with state. Release once on failure without state. A read error proves neither. |
| Restore | In the swap, fail each in-flight revision with reason `restored` and one audit entry. Keep its reservation. Use `K/quota/<fresh ID>` per restored create per swap, even for the same backup. Retry that committed operation with its original key. Never restart the revision. A new revision 5 gets a new K. |

Keep reserve before record. Commit the revision, quota changes, start and
audit together under the namespace fence. Roll back all on failure.
A random ID and one revision in flight cannot deduplicate a lost reply
after that revision ends. The service compares documents with the last
applied revision. That cannot recover the first answer after failure.
The future route must use `idempotency.Completion.Finish` as the last
step of the submit transaction, as [the middleware](../../internal/api/idempotent/idempotent.go)
requires. Test the gap between commit and reply. A retained replay
must never point to a replacement revision after restore. Show the unknown
result and the need to compare infrastructure with state before another submit.

Before any effect, check the current fence, claim, exact revision key,
owner and operation against authoritative rows. Check the reservation
holder again before settlement. An old operation may still run after a
swap or supersession. Refuse stale work even if its number matches.
Recheck at dispatch, including retries, approval and reconciliation.
A check before enqueue alone leaves a race with revocation or restore.
An ambiguous row or failed read stops the effect. Do not retry a phase
that changes resources because a restore took place.

### A Git revision without a job

Keep the current refusal. For a future Render decision, require all of
the following before a revision can become `applied`.

1. At render, the server verifies the immutable repository ID, exact commit
   and request path at the forge. Bind the resulting revision key, namespace,
   tool and stable unit ID to one authorized workload run and one use.
   Never accept a caller-supplied document.
2. Authenticate the writer and verify the binding independently of the
   state payload. Verify issuer, audience, freshness, run identity and
   trusted source claims. Require the exact commit from trusted evidence.
   A descendant, matching text alone, a missing proof or a conflicting
   reported commit fails. For a tool without a commit, require the same
   independent proof. Time alone never suffices.
3. In the final successful state transaction recheck current authority,
   fence, ownership, active Git revision in `awaiting-state`, absence of a
   job and the unused binding. Consume it once with the version, attribution,
   revision transition, quota work and audit. Invalidate old bindings on
   supersession, expiry and restore. Absent or invalid evidence gives no mark, success
   facts or quota work. Keep ordinary state authorization separate.
   A storage error rolls back the transaction.

### Sources and tradeoffs

[AWS on retries](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-APIs/)
explains caller intent, late retries and atomic recording.
[GitHub workload claims](https://docs.github.com/en/actions/reference/security/oidc)
identify a repository and run. [GitHub on untrusted input](https://docs.github.com/en/actions/concepts/security/script-injections)
explains why event text cannot authenticate a writer. A verified identity
still needs a server binding to the exact revision. That costs a lookup
and excludes writers that cannot supply evidence.

## Open questions

- Should ADRs 115 and 116 adopt these stored keys or require earlier ID
  allocation and a restore-safe sequence?
- Which evidence can bind a single authorized run to a Git state version?
  Should writers without that evidence remain unable to complete it?

## Checklist

- [ ] Verify each namespace writes only its own records under its fence,
  without waiting for another installation (ADR 248 decisions 3, 6 and 9).

## Outcome
