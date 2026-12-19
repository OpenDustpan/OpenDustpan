Issue: #2135.

## Why

**Persona: Runner operator.** A runner operator looks for the reason why a
runner gave a claim back, for example a pod that could not pull its image. The
runner sends the reason in `POST /runner/v1/claims/{operation}/release`. Since
the release reasons `step-user-refused` and `launcher-exit` write the audit
entry `claim-refused`, those two have a record. Any other reason is dropped:
the server releases the claim and writes nothing, so the operator cannot see
why the runner gave it back.

The user path:

1. **API.** The runner sends a release with a reason, for example `canceled`.
2. **API.** The operator reads the audit log of the namespace
   (`GET /api/audit/entries?organization=<namespace>`) and finds the entry
   `claim-released` with the runner, the operation and the reason.
3. **Docs page.** `docs/reference/runner-api.md` states the entry and the rules
   of the reason.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The reason has CR, LF or another character that is not printable, or is longer than 256 bytes. | 400 `invalid`: "a release reason has only printable characters" or "a release reason is at most 256 bytes". The claim stays. | `GET /api/audit/entries?organization=<namespace>` shows the denied entry `runner.claim.release.refused`. |
| The audit append fails. | 500, and the release stays. | `GET /api/audit/entries?organization=<namespace>` |

Evidence:

- `internal/api/runnerapi/claim_refusal.go` (`checkRelease`) on main returns
  `releaseKind{reason: job.ReleaseGiveBack, recorded: false}` for any other
  reason, and `releaseClaim` writes only a log line with no reason.
- `docs/reference/runner-api.md` on main: "| Any other text | ignored |
  Releases the claim and writes no entry. |".
- The test `TestReleaseClaimKeepsAnotherReasonPlain` on main releases a claim
  with the reason `step-user-refused\r\nx` and expects 204 with no entry.

## What Changes

- `runner.CheckReleaseReason` (`pkg/runner/release_reason.go`): a reason is at
  most 256 bytes of UTF-8 text with only printable characters. An empty reason
  is valid.
- `checkRelease` refuses another reason that the check refuses with 400
  `invalid`, before any release. The handler writes the denied entry
  `runner.claim.release.refused` (no byte of the reason), as for a body that
  does not decode.
- After a plain release, the handler writes the audit entry `claim-released`
  (`runner.EventClaimReleased`, action `runner:claim`, outcome `success`, the
  runner as subject) with the changes `event`, `operation` and `reason`, and
  the entry reason. A failed append answers an error, and the release stays,
  as for `claim-refused`.
- `runner.SafeReleaseReason` cleans the reason again in the record and the log
  line.
- The reference page and the e2e step of a canceled claim.

Out of scope:

- A structured cause (a closed list) and the raw Kubernetes reason and
  message. The issue says that this larger shape waits for its RFC.

## ADR check

- ADR 136 decision 2 (owner-approved ADR: "The project owner approved every
  decision of this ADR"): "A refused service account starts no Job. The
  coordinator releases the claim with the reason, and the console shows it."
  The console reads the audit API, so a stored audit entry with the reason
  makes the reason visible. Changed by: ADR 139 extends decision 9, ADR 305
  extends, ADR 416 changes decisions 2 and 5. ADR 416 changes the secrets
  volume and the pod template parts of decision 2; it keeps the release with
  the reason. Current rule: "this ADR, with ADR 139, 305, 416". Conflict: none.
- The root `CLAUDE.md` rule for security code, step 1: "Check the input at the
  boundary. Use an allowlist. Reject an input that is not valid. Do not change
  it to make it valid." The issue text asks for the removal of CR and LF. The
  current rule is to reject at the boundary, and to remove CR and LF where the
  value goes into a log (step 2). This change does both. Conflict: none; the
  issue text is updated by this proposal.
- `CLAUDE.md` "No magic": "Each automatic action writes a record of who or
  what did it and why." The entry `claim-released` is that record.

## Open questions

none

Questions that were considered:

- Where is the reason stored? The issue says "on the claim record, and the
  runner management API returns it". A release returns the operation to
  pending (`durable.Store.Release`), so the claim it ends is gone. The entry `claim-refused` of
  the two refusal reasons is in the audit log, and the audit API returns it.
  This change follows the same pattern, so every release reason has one place.
  No new column and no new route.
- Does the refusal of a reason with CR or LF break a sender? The senders on
  main send `step-user-refused`, `launcher-exit` (the coordinator,
  `internal/runnerproxysvc/coordinator.go`), and `canceled` (the e2e runner,
  `e2e/job_cancel_claim_test.go`). No tag shipped the protocol, so no
  compatibility path is needed (ADR 72).
- Is an empty reason valid? Yes. A release with no body is a give-back, and its
  entry has an empty reason.
- What does a claim of a sweep pool get? The same entry: the plain release of a
  sweep goes through the same handler.
