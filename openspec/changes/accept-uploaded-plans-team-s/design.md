## Context

The server never sees the CI run. The design stores the uploaded bytes as a stored plan, marks the change order weaker, and refuses an apply that does not present the approved hashes.

## Decisions

1. **Upload makes a marked change order.** The upload makes one change order with one unit plan, sealed with one item key. Approvals bind to the plan ID, both hashes and the state version.
2. **Apply presents the hash at its apply claim.** ADR 378 decision 3: "The apply presents the hash through its apply claim (owner, 2026-11-14)." The apply presents the hash when it opens its apply claim through the local wrapper, with the launcher token of ADR 369 decision 1. The hash is not in the tool request. The server refuses to open the claim when the hash is not the hash of the approved plan, and names the change order.
3. **State version binds the plan.** ADR 378 decision 1: "An uploaded plan binds to both part hashes and to the state version at upload (owner, 2026-11-14)." ADR 378 decision 2: "A state write after the upload makes the plan stale (owner, 2026-11-14)." An apply of a stale plan fails with 409. The error tells the person to upload the current plan.
4. **No self-approval, no destroy plan.** ADR 378 decision 4: "No self-approval and no destroy plan for an upload (owner, 2026-11-14)."

## Structure

Only `checkUploadedPlan` produces a `checkedPlanPart` after the stored
plaintext matches the declared size and SHA-256. A repeat upload only
measures the part. A checked part does not establish what the plan does,
prove where the display came from, or grant authority.
For a team upload, `Attempt.Verify` reads both sealed objects. It checks
the namespace ID and fence before the first read and after each close.
The result keeps each object key, plaintext length and SHA-256 with the
sealed size and backup checksum. Only the original attempt can retrieve
the pair. This in-memory check cannot detect a later state write or a
replacement after the read. Publication must check both in its transaction.
The service must check identity and scope before staging and again at commit.

## Risks

- A team trusts an uploaded plan like a runner plan.
- An old approved hash is replayed after a new upload.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| API boundary | The route checks unit:run-plan and the size limit. | Upload with no grant and with an oversize part; both fail. |
| service | The service checks SHA-256 of each part. | Upload with a wrong claimed hash; refused. |
| apply claim | The claim open compares the presented hash with the approved plan hash. | Open the claim with an old hash and with none; both fail. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
CI->>server: send upload headers
server->>store: check access, snapshot state and reserve key
CI->>server: stream both parts
server->>store: stage sealed parts and verify
server->>store: recheck and commit order, binding, audit and answer
```

States and transitions after this change:

```mermaid
stateDiagram-v2
planning --> in-review: upload stored
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| integrity | 100 | percent of mismatched hashes refused | apply claim open |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph ci[Team CI boundary]
A[team CI]
end
subgraph srv[Server boundary]
B[upload route]
C[plan service]
end
subgraph data[Storage boundary]
D[blob store and SQL]
end
A -->|upload parts| B
B --> C
C --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| team CI to upload route | T | CI claims false hashes to bind approvals to unreviewed bytes. | boundary check | Allowlist part kinds and size limit. | Upload an oversize part; refused. |
| team CI to upload route | T | CI claims false hashes to bind approvals to unreviewed bytes. | encode or contain | Seal parts with one item key. | Upload secrets; logs hold none. |
| team CI to upload route | T | CI claims false hashes to bind approvals to unreviewed bytes. | limit | Bound the total body. | Upload excess bytes; refused. |
| team CI to upload route | T | CI claims false hashes to bind approvals to unreviewed bytes. | authorize at point of use | Check unit:run-plan. | Upload with no grant; refused. |
| team CI to upload route | T | CI claims false hashes to bind approvals to unreviewed bytes. | fail closed | Refuse on hash mismatch. | Wrong hash; refused. |

## ADR check

ADR 307 decision 2 keeps the weaker source visible. ADR 102 decisions 2 and 7
supply the part and approval rules. ADR 378 decisions 1, 2 and 4 add upload
state, staleness and separation of duties. Decision 3 and ADR 369 decision 1
concern the later claim. Upload gives no job authority. The following choices
are agent proposals for task 3.1. They have no owner approval.

## Contract

`POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/uploaded-plans`
accepts one live OpenTofu unit in a named namespace. Use an authenticated
tool-neutral bearer principal with a current actor record. Require
`namespace:read` on the namespace and `changeorder:read`,
`changeorder:author` and `unit:run-plan` on that unit. Deny agents. Apply the same actor
restrictions as for change-order creation. Reject job, runner and launcher
credentials. Reject a workload also: no credential of a workload can reach this
route today, and a separate decision can open it later. The authenticated
uploader is the author. No actor override, query, wildcard namespace, paging or
conditional write.

A service that signs in through a trust rule must be able to upload, because a
trust rule is the recommended credential for CI (ADR 307 decision 2). The access
check refuses its token until task 3.1.7 accepts it. The route stays disabled
until then. The conditions are:

- The same action checks on the unit as for a stored token.
- The record of the plan names the service principal, the trust rule and the
  subject of the outside token.
- The service never approves its own upload (ADR 378 decision 4).
- The token is valid at the time of the write.
- If the claims name the person who started the CI job, the record shows the
  person as information only, never as proof.

Send one `Idempotency-Key` (1 to 255 printable ASCII characters) and
`Content-Type: application/octet-stream`. No content encoding or JSON
wrapper. Stream this sequence once, with or without Content-Length.

| Bytes | Meaning |
| --- | --- |
| 0–7, 8–15 | Display length D, then apply length A, unsigned 64-bit big-endian integers |
| 16–47, 48–79 | Raw SHA-256 of display, then of apply |
| Next D | Exact UTF-8 JSON bytes of the readable OpenTofu plan |
| Next A | Exact binary saved plan, then end of body |

Each length is 1 through 268435456 bytes. The maximum is 536870992 bytes
including the header. Check bounds before addition. Reject inconsistent
Content-Length, truncation and trailing bytes. Cap actual reads at the limit
plus one probe byte. Hash each plaintext stream separately before any
normalization. A fixed header lets CI stream files with known hashes and
avoids base64 expansion and duplicate multipart fields. It costs a digest
pass on the client (RFC 9110 section 8.3, RFC 6234).

**Whole frame per POST (agent decision for 3.1.2).** Each POST supplies
both complete parts for the two hashes in ADR 378. There is no offset or
resume operation. Refuse any `Content-Range`, even one that covers the whole
frame. This avoids treating a fragment as a complete upload. A client must
resend the whole frame after an interruption. The choice of HTTP 400 follows
[RFC 9110 section 14.5](https://www.rfc-editor.org/rfc/rfc9110#section-14.5)
by analogy with unsupported partial PUT. That recommendation applies to PUT
and imposes no requirement on POST.

After access, key and media checks, refuse the field before any body access.
When the route is described, declare the header in apidesc and check
`len(apidesc.HeaderValues(r, "Content-Range")) > 0`. A single value lookup
cannot distinguish absence from an empty field. Test an empty value, repeated
fields and mixed-case names on parsed requests with an otherwise valid
frame. Verify that the handler never reads the body on refusal.
The frame reader sees only the body and its length, so it cannot enforce
this rule. The route and the header check are still absent on main.

Accept a complete chunked frame. Refuse an empty body both when the length
is unknown (a terminating chunk alone) and when HTTP/1.1 supplies neither
a length nor a transfer coding (zero bytes under
[RFC 9112 section 6.3](https://www.rfc-editor.org/rfc/rfc9112#section-6.3)).
For either empty body or a `Content-Range` field, return HTTP 400
`upload.invalid` with the fixed message below. Keep HTTP 415 for media errors.

Return JSON. A 201 response has exactly
`{"changeOrderID":"<id>","revision":1,"planID":"<id>","source":"uploaded","state":"in-review"}`.
IDs are opaque strings. Set `Location` to the canonical namespace
change-order path and `ETag` to the quoted order version at commit
(`"v<N>"`, decimal N), as in internal/api/changeorders/serve.go.
A replay returns that original answer and headers with
`Idempotent-Replayed: true`. It gives no assurance that the plan is still current.

An upload error has exactly `{"code":403,"errorCode":"upload.plan-required","message":"unit:run-plan needed on the unit. Ask a namespace administrator for the grant."}`
with the values below. Keep the server-wide gates and address checks. New `upload.*` codes need catalog entries. No error
includes supplied data, provider text or object identifiers.

| Condition | HTTP | errorCode | message |
| --- | --- | --- | --- |
| Missing or invalid authentication | 401 | auth.unauthenticated | unauthenticated |
| Hidden, missing, foreign, inactive or unreadable target | 404 | upload.unavailable | Unit unavailable. |
| Ineligible actor, missing author action or replay binding mismatch on a readable unit | 403 | upload.forbidden | Upload forbidden. |
| Missing plan action on a readable unit | 403 | upload.plan-required | unit:run-plan needed on the unit. Ask a namespace administrator for the grant. |
| Missing key | 400 | request.idempotency-key-required | Send Idempotency-Key. |
| Invalid or repeated key | 400 | request.idempotency-key-invalid | Send one valid Idempotency-Key. |
| Wrong media type or encoding | 415 | upload.media | Send application/octet-stream without encoding. |
| Content-Range, empty body, bad request options, invalid frame, empty part or malformed JSON | 400 | upload.invalid | Invalid plan upload. |
| Part or total exceeds limit | 413 | upload.too-large | plan part too large: at most 256 MiB per part. |
| Either digest differs | 422 | upload.digest | Plan digest mismatch. |
| Destroy mode | 422 | upload.destroy | Destroy plans cannot be uploaded. |
| Unsupported tool, unknown mode, invalid saved plan or inconsistent display | 422 | upload.unverified | Cannot verify this plan. |
| Concurrent request | 409 | request.idempotency-key-in-progress | Retry later with the same key. |
| Different body for a completed key | 422 | request.idempotency-key-reused | Use a new key for a different upload. |
| Open order limit | 422 | changeorder.limit | change order limit reached |
| Reservation lost | 409 | request.idempotency-key-lost | Retry with the same key. |
| State, target or write fence changed | 409 | upload.conflict | Check the unit and upload a current plan. |
| Dependency failure or uncertain commit | 503 | upload.unavailable-service | Retry with the same key. |

The existing denial, limit, fence and reservation sentinels are
`identity.ErrDenied` (pkg/identity/identity.go:33),
`changeorder.ErrLimit` (pkg/changeorder/errors.go:28),
`namespace.ErrFenced` (pkg/namespace/namespace.go:39) and
`idempotency.ErrLost` (pkg/idempotency/idempotency.go:65).
No new Go port or conformance sentinel is defined here.

## Publication and retry

1. Authenticate and check the current principal, actor and all access that
   the path and grants can decide before any protected lookup. Resolve only
   the minimum scope needed for object checks. Match canonical namespace ID,
   unit ID, live owner and tool against the route and grant scope. Hide
   unreadable units before reporting a missing write action. Complete these
   checks before state, replay, plan, blob or body reads. Fail closed on
   lookup errors. Never substitute a service actor.
2. Snapshot the current state version and a monotonic write generation
   before streaming. Represent verified absence separately from read
   failure. For a new upload check framing and limits before digests. Stream HMAC-SHA-256 of
   the entire raw frame with the server key. Use ADR 210 decision 6
   (Stripe retry precedent). Scope by principal, method, concrete path and
   key. Check for a pending key before reading a body. For a completed key,
   compare the bounded body HMAC before semantic validation. Recheck access
   and the saved actor, target and order binding before any replay. Never
   return a cached ID for a replaced target. A replay creates no order,
   approval or second success event.
3. For a new key, reserve in a separate transaction before body reads.
   Attach the final fingerprint only while holding that reservation. Expire
   pending ownership after five minutes. Stream into private immutable
   objects unique to the attempt, sealed under one fresh item key. Record
   the attempt and intended object keys durably before writing. Verify the
   actual stored plaintext lengths and hashes. Keep no plaintext spool.
   Mark plan-apply secret. Never expose it for download. Mask plan-display
   before any authorized review.
4. Require a supported, bounded server decoder to establish normal mode
   from the exact saved bytes and check their internal consistency. Compare
   the entire display with an independent rendering of those bytes in a
   fresh isolated environment (ADR 353 decision 4.10). Reject duplicate
   JSON keys and compare parsed values without loss of numeric precision.
   Run no plan or apply. A caller flag, a summary, matching hashes or an
   empty delete list cannot exclude destroy mode, even for an empty unit.
   Refuse ambiguous or forgeable evidence. Keep the route disabled until
   this check is possible. It cannot establish who produced the plan.
5. Serialize publication with state writers, authority changes, deletion,
   restore and cleanup. Inside one write transaction revalidate current
   actor, grants, ownership, namespace fence, limits, reservation owner,
   verified object identities and the state snapshot. Lock or compare
   versions through commit. Reject a changed generation even if the state
   bytes match. If authority cannot be fenced through commit, block release.
   The snapshot cannot prove which state external CI used.
6. Allocate fresh order and plan IDs. Create revision 1 titled
   `Uploaded plan` for exactly that unit. Bind its immutable uploaded
   source, uploader, plan ID, both part references, sizes, plaintext
   hashes, sealed key reference and state version and generation together.
   Move planning to in-review through the plans-ready transition. Publish
   the binding, order, one success audit and first 201 answer atomically.
   Finish the pending key last. Keep the answer for 24 hours from first
   use. Return only after commit. No dispatch, job, claim or approval.
   Every later write invalidates this binding, including a restore.
   Keep the uploader ineligible to approve even with a different token.
7. Roll back on any failed check or write. Release only this attempt's
   pending record on known abort. All input refusals precede publication
   and leave no cached failure. Return no Location, ETag or replay marker
   on refusal. On an uncertain result, reconcile by
   attempt ID before retry or deletion. A sweeper must fence out publishers,
   claim only abandoned attempts and check for committed references before
   deleting either object or its key. Retry failed deletes, including late
   writes after cancellation. Never collect on age alone.
8. Give one component responsibility for the upload audit. For each
   authenticated attempt record one `plan.upload` outcome with verified
   principal, verified namespace and unit where authorized, and a fixed
   reason (error code, `created` or `replayed`). Use server scope before
   namespace authorization and namespace scope before unit authorization.
   Use the verified unit as target after unit authorization.
   Record refusals as denied and dependency failures as failure outside
   the rollback. Deduplicate by attempt across recovery. Suppress nested creation and denial duplicates.
   Keep authentication failures with the existing authentication audit.
   Never log payloads, names from the request, digests, keys or raw errors.
   Audit failure blocks publication. Persist recovery work for an unavailable
   sink. A lost response after commit still has one success.

## Workspace generation (agent decision)

Count each publication on the OpenTofu workspace row. Zero and an empty
pointer mean that the workspace has no state. A failed read or an invalid
pointer must stop publication. Update the pointer and counter in the same
fenced transaction. Refuse overflow. A database sequence can advance on
rollback (PostgreSQL 18, section 9.17, Sequence Manipulation Functions).

A restore of a state version and a forced unlock that writes state each
advance the counter, even for identical bytes. A lock release alone, a
soft delete and recovery of that workspace preserve the counter. Purge
removes the workspace. Check the immutable workspace ID on each comparison.

Portable restore copies the saved counter and can rewind it. Before upload
activation, require that the failover version exceeds the live and saved
failover versions after a restore. Check it through commit. See #5756.
A generation can detect a write during an upload. It cannot prove which
state the client used to produce the plan.

## Gaps on main

`pkg/job/recorder.go` PutPlan and `pkg/job/planparts.go` BeginPlan,
PutPlanPart and CommitPlan require a phase claim. The runner path measures
its own parts. #5711 concerns plaintext verification at commit. Job output work (#5662) and the summary reader
(#5638) cannot attest an upload. Leave manual, scheduled, background and
retry jobs on their current paths. Never manufacture a claim.

`internal/changeordersvc` Create checks the recorded actor and unit grants.
`pkg/changeorder` NewOrder starts in planning. CreateChangeOrder accepts
a fence, audit and completion, but lacks this binding. Calling Create and
then attaching a plan exposes partial state. Both stores need one operation.
The typed API description and the buffered `internal/api/idempotent`
body reader need streaming support before registration.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Stage | Crash after either write | Reconcile and reclaim | No visible plan |
| Commit | Audit or completion fails | Retry same key | No published order |
| Respond | Client disconnects after commit | Replay same key | One complete order |
