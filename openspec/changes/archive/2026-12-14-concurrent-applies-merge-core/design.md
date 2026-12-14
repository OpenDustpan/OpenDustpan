## Context

Two runner jobs apply disjoint changes to one workspace at the same time. Each job planned from a named base. The server serves that base and merges each upload without a lost resource.

This change is the service core: the merge in the workspace service, the job of the version origin on each state version read, and their tests. The change concurrent-applies-merge-tfe wires the core to the TFE-compatible upload route and adds the adapter test, the docs page and the e2e step. The split keeps each task to one file and one function.

## Decisions

1. **Serve base per claim.** Serve reads under a claim from the named base state version, never from latest. Reads without a claim return latest. A request names its claim through the job token (ADR 369 decision 1). Decision 4 says how an upload reaches the merge path.
2. **Merge per instance with atomic commit.** Merge uploads one resource instance at a time and commit with compare-and-swap on the serial in one fenced transaction. A conflict on one instance refuses the whole upload. A failed merge writes nothing.
3. **One MD5 helper.** The merged state is bytes in memory. The merge computes their size and MD5 with the existing helper `DigestBytes` of the blob package and writes them through the existing streamed-write path of the workspace service. The merge adds no import of crypto/md5.
4. **The job stored at create selects the merge (SECURITY).** At create, the store already records the job of a job token as the origin of the pending version (column `origin_job` of `state_versions`, the job field of the version origin, which exists on main). The job comes from the job token of the create request, never from the upload request. This change adds the two upload receipt columns of the Idempotency bullet. It adds no migration file. It adds one NEW method of the port `StateStore` and one NEW query in each dialect for the Liveness bullet.
   - The codec row `codec.StateVersionRow` gets the NEW field `OriginJob`, so that each state version read of both SQL adapters returns the job of the version origin (the queries already select `origin_job`).
   - The NEW method `MergeStateUpload` of the workspace service handles a version when all of these are true: the job of the version origin is not empty, `UnlockedWrite` is false, and the job has a claim on the workspace. The version has a `LockID`: the tofu of the runner job takes the workspace lock with its job token through the lock route before it writes state, and `declareState` refuses a create without the lock unless the write is unlocked. Thus the lock ID does not select the path. A locked upload with no claim stays on the existing path because of the other conditions: the job is the job of the job token at create and never comes from the upload request, the method takes no claim name, a claim of that job must exist on the workspace of the version, and the commit transaction checks that the claim is live. Each other version goes to the existing `Upload` method with no change. The method takes no claim name as input, so no caller can select the path.
   - Claim lookup: `MergeStateUpload` calls `ListClaims(ctx, workspace)` of the `ClaimStore` and keeps the claims with `JobID` equal to the job of the version origin and `WorkspaceID` equal to the workspace of the version. It ignores a refused claim. It takes the newest of the rest (the last in accept order). The base of the merge is `Claim.Base` of that claim. If the job has no accepted or ended claim on the workspace, the version goes to the existing path, as a job token with no claim does today.
   - Precedence: for one version, the claim-bound merge beats the plain capability upload. The wrapper-lock rule below is the only other precedence rule.
   - Wrapper holds the lock (decision of the lead, 2026-12-07): while an accepted claim of the local wrapper (a claim with an empty `JobID`) is on the workspace, `checkMergePreconditions` refuses each claim-bound merge of a runner job with `ErrWholeUnitLocked` ("local run without wrapper"). The method `wrapperHoldsLock` reads the claims with `ListClaims` and finds such a claim. The reason: the wrapper claim holds the whole unit, and a merge of a runner job must not change state under it. The refusal is a code rule. Its entry in the catalog of code rules (docs/reference/code-rules.md, section Jobs and agents, marker `<!-- code-rule: workspace.ErrWholeUnitLocked -->`) says: "While an accepted claim of the local wrapper is on a workspace, the server refuses the state upload of a runner job on that workspace. The upload of a runner job merges into the base of its claim, and the wrapper claim holds the whole workspace. No grant, setting or administrator changes this. The server answers 423 with the code `state-version.whole-unit-locked`, stores no state version and writes an audit entry for the action `unit:write` with the outcome `denied` and a reason that names the refusal. To find the claim that holds the workspace, list the claims with `GET /runner/v1/workspaces/{id}/claims`: the blocking claim has the state `accepted` and no `jobID`. Wait for that claim to end, then run the job again." The entry ships with the code that marks the sentinel, in concurrent-applies-merge-tfe task 2.7 (spec PR #4936), because the catalog test fails for an entry whose sentinel no code marks.
   - Plain upload body: the NEW unexported method `uploadHeld(ctx, id, token, content)` of the workspace service is the body of `Upload`. Its caller holds the stripe lock `upload/<id>`. `Upload` takes the lock and calls it. `MergeStateUpload` takes the same lock and calls it for each version that it does not merge (no claim found, an empty origin job with no live job claim, or an unlocked write). Thus a version takes one lock on each path, and the plain path has one body.
   - Construction: the NEW constructor `NewServiceWithClaims(cfg Config, claims ClaimStore)` calls `NewService(cfg)` and builds a `ClaimRegistry` on the same claim store. It turns on the claim-aware reads (decision 1) and the merge. A nil `claims` returns `ErrMissingDependency`: the merge has no silent fallback to the plain path. In this change only the tests of pkg/workspace call it. The server wiring (cmd/opendustpan) and the upload route call it in concurrent-applies-merge-tfe. Until then the server builds the service with `NewService`, and each upload takes the existing path.
   - Audit of refusals: the domain returns the sentinels `ErrBaseSuperseded`, `ErrClaimEnded`, `ErrWholeUnitLocked` and `ErrInstanceConflict` and writes no audit entry, because the domain has no audit port. The upload route of concurrent-applies-merge-tfe writes one denial entry for each of these refusals and tests it (tasks 1.4 and 2.6 of that change).
   - Liveness: the commit checks in its transaction, with the namespace fence, that the claim is still live (ADR 368 decision 4). The NEW method `FinalizeStateVersionForClaim(ctx, sv, fence, ClaimFinalize)` of the port `StateStore` does this. It works as `FinalizeStateVersionExpecting` with `ClaimFinalize.Expect`. After it locks the workspace row, the NEW query `GetLiveClaimOfStateVersion` reads the claim `ClaimFinalize.ClaimID` and gives a row only when the claim is on the workspace of the version, its job is the not-empty origin job of the version, it is accepted, and it has no lease or a lease that ends after `ClaimFinalize.Now`. With no row, the method returns `ErrClaimEnded` and writes nothing. SQLite, PostgreSQL and storefault implement it. The NEW conformance suite `RunClaimFinalize` in pkg/store/storetest/claim_finalize.go is the contract. The lookup reads ended claims too, so an ended claim returns `ErrClaimEnded` and never `ErrClaimRequired`. A superseded base returns `ErrBaseSuperseded`, an instance conflict `ErrInstanceConflict`, a strict case `ErrWholeUnitLocked` (all three NEW). A wrong capability and a checksum mismatch return the existing sentinels. A failed merge writes nothing.
   - Local run without wrapper (ADR 302 decision 2, case 6, kept by ADR 368 decision 7): before the claim lookup, `MergeStateUpload` refuses a version with an empty origin job while an accepted claim that has not ended and has a not-empty job is on the workspace. The refusal is `ErrWholeUnitLocked`, and it names the job of that claim. A version with an empty origin job and no such claim goes to the existing `Upload`. Test: `checkStrictLocalRun` in `TestStrictCase_HoldsWholeUnitLock`.
   - Touches: after a merge commits, `MergeStateUpload` calls `ClaimRegistry.NoteCommitted(ctx, fence, workspace, version, addresses)` with the addresses of the instances that the merge changed, under the same fence. `AddClaimTouch` runs its own fenced transaction, so the touch is written right after the commit transaction, not in it. If the touch fails, the method returns the error, logs it with the version ID, and the commit stays. The per-instance conflict check against the base of each later merge stays as a separate layer that does not rely on the touch. A later change moves the touch into the commit transaction. PM decision, rule 16. Benchmark: a derived record after the commit with a fail-closed independent check, as an outbox written after the commit with a read-side guard.
   - Idempotency: a retry of a finalized claim-bound upload with the same capability and the same content succeeds, with no second merge and no second serial (ADR 26 decision 7). The stored blob of a merged version is the merged state. Thus `MD5` and `Size` of the version describe the merged bytes. A retry carries the bytes that the client uploaded. One digest cannot serve the retry check and the read check. Thus the version keeps an upload receipt apart from the digest of its stored content:
     - The field `Received` of `StateVersion` has the type `UploadReceipt`. It holds the MD5 and the size of the bytes of the finalized upload. It comes from a struct-field preflight, not from this change (Contract).
     - The two NEW columns `received_md5` and `received_size` of `state_versions` hold the receipt. The finalize write sets them in the same fenced finalize transaction as `md5` and `size`, for each finalized upload. For a plain upload the receipt equals `MD5` and `Size`. For a merged upload it is the MD5 and the size of the request bytes. Each state version read returns the receipt.
     - `confirmRetry` compares a retry with `Received`, not with `MD5` and `Size`. A version with a zero receipt (a restore, an import, a fence: no upload finalized it) refuses each retry with the existing `ErrUploadDenied`. There is no fallback to `MD5` and `Size`: the check fails closed.
     - `newVerifiedReader` and `Open` keep the check of the stored content against `MD5` and `Size`, with no change. A read of a merged version still detects a changed blob.
     - A retry with different content gets the existing refusal `ErrUploadDenied`.
     - This amends the "no column" answer of pull request #4629, which was a PM answer, not an owner decision. PM decision, rule 16. Benchmark: Stripe idempotency keys keep the fingerprint of the request apart from the stored response. Stripe refuses a reuse of a key with other parameters. Amazon S3 checks the `Content-MD5` of the request apart from the ETag of the stored object. The ETag of a multipart object is not the MD5 of its content.
   - Review: this change is a SECURITY change. It needs the extra Claude Opus security review (rev2) on the exact head before the merge queue.

## Contract

In NEW file pkg/workspace/claim_merge.go:

```go
// NEW sentinels.
var (
	ErrBaseSuperseded   = errors.New("base state version is superseded")
	ErrInstanceConflict = errors.New("upload changes an instance changed after the base")
	ErrWholeUnitLocked  = errors.New("workspace holds the whole-unit lock")
)

// MergeStateUpload has the parameters of Upload. It merges the upload of a
// claim-bound version and gives every other version to Upload.
// Errors: the errors of Upload, ErrClaimEnded, ErrBaseSuperseded,
// ErrInstanceConflict, ErrWholeUnitLocked.
func (s *Service) MergeStateUpload(
	ctx context.Context, id StateVersionID, tok token.Token, content io.Reader,
) (StateVersion, error)
```

In internal/store/codec/workspaces.go: the NEW fields `OriginJob string`, `ReceivedMD5 []byte` and `ReceivedSize int64` of `StateVersionRow`. `ReceivedMD5` is empty for a zero receipt and has 16 bytes otherwise. A read of a row with another length fails with `codec.ErrCorruptRow`.

From the struct-field preflight, which is on main before this change starts. This change does not edit these lines of pkg/workspace/state.go:

```go
// UploadReceipt is the MD5 and the size of the bytes of a finalized upload.
type UploadReceipt struct {
	MD5  [md5.Size]byte
	Size int64
}

// In StateVersion. Received is the MD5 and the size of the bytes of the
// finalized upload. For a merged version they differ from MD5 and Size,
// which describe the stored content. It is zero for a version that no
// upload finalized (a restore, an import).
Received UploadReceipt
```

Stored schema, NEW columns of `state_versions`, in the baseline file of each dialect (no new migration file):

| Dialect | Column | Type |
| --- | --- | --- |
| SQLite | `received_md5` | `BLOB NOT NULL DEFAULT X'' CHECK (length(received_md5) IN (0, 16))` |
| SQLite | `received_size` | `INTEGER NOT NULL DEFAULT 0 CHECK (received_size >= 0)` |
| PostgreSQL | `received_md5` | `bytea DEFAULT '\x'::bytea NOT NULL`, with `CONSTRAINT state_versions_received_md5_check CHECK ((octet_length(received_md5) = ANY (ARRAY[0, 16])))` |
| PostgreSQL | `received_size` | `bigint DEFAULT 0 NOT NULL`, with `CONSTRAINT state_versions_received_size_check CHECK ((received_size >= 0))` |

The forms copy the columns `stored_md5` and `stored_size` of `job_log_chunks` in the same baseline files. No key and no index changes. The backup carries both columns.

No endpoint, table or CLI output changes in this change. The port `StateStore` gets one NEW method:

```go
// FinalizeStateVersionForClaim works as FinalizeStateVersionExpecting with
// c.Expect, and checks in the same transaction that the claim c.ClaimID is
// live for sv. Else it returns ErrClaimEnded and writes nothing.
FinalizeStateVersionForClaim(ctx context.Context, sv StateVersion, fence namespace.Fence, c ClaimFinalize) error
```

The NEW type `ClaimFinalize` holds `Expect StateVersionID`, `ClaimID string` and `Now time.Time`.

## Structure

Unexported type claimMerge with fields baseID, baseSerial and claim (the whole `Claim`, so that the merge reads the claim ID, the job and the workspace from one value) and constructor newClaimMerge that checks the claim state (accepted, or ended for the `ErrClaimEnded` answer), that the claim belongs to the stored job and the workspace of the version, base presence, and fence before merge. `newClaimMerge` gets the claim from `ListClaims` (no get-by-ID method). The tests use `MemoryClaimStore`, which runs the same conformance suite as the SQL adapters.

## Risks

- A merge that reads latest instead of base breaks plan safety.
- A non-atomic commit leaves a half merged state.
- A missing fence check lets a stale job overwrite a new state version.
- A path choice that a caller makes lets the caller pick the merge path or skip it. Decision 4 uses the job stored at create, and the method takes no claim name.
- The touch is written after the commit, not in it (decision 4, Touches). The per-instance check of each later merge still refuses an overlap.
- A retry check against the digest of the stored content refuses each honest retry of a merged upload. The stored bytes are the merged state, not the bytes of the request. Decision 4 (Idempotency) checks a retry against the upload receipt and keeps the content check on read.

## Layers (defense in depth)

The adapter layer and its hostile test are in concurrent-applies-merge-tfe.

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | Service checks the capability, accepted claim state, base presence, strict cases, empty upload, per-instance conflict, and serial nextness before commit. `MergeStateUpload` checks that the claim it found belongs to the stored job and to the workspace of the version. `confirmRetry` compares a retry with the upload receipt and refuses each retry of a version with a zero receipt. | Replay an expired claim, an upload outside the claim, a same-instance double change, a foreign claim, and a replay of a finalized upload with changed content directly to the service and expect refusal. Retry a merged upload with its original bytes and expect the published version with no second serial. Retry it with other bytes and expect `ErrUploadDenied`. Retry a version with a zero receipt and expect `ErrUploadDenied`. Change the stored blob of a merged version and expect `ErrStoredContentMismatch` on read. |
| store | Store keeps the job of the create (`origin_job`) with the pending version, written at create from the job token, and each state version read returns it. It commits blob reference, merged state, and next serial in one fenced transaction with compare-and-swap on current serial, and checks in that transaction, with `FinalizeStateVersionForClaim` and the query `GetLiveClaimOfStateVersion`, that the claim is live. The finalize transaction writes the upload receipt with `md5` and `size`, and each state version read returns it. | Run two concurrent commits from the same current serial and prove only one wins; kill the process mid-merge and prove no half state appears; end the claim between create and commit and prove the commit fails with `ErrClaimEnded`. Finalize a version whose receipt differs from its `md5` and `size`, and prove that a read returns both unchanged. Read a row whose `received_md5` has a length other than 0 or 16, and prove the read fails with `ErrCorruptRow`. |
