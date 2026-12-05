## Context

Two runner jobs apply disjoint changes to one workspace at the same time. Each job planned from a named base. The server serves that base and merges each upload without a lost resource.

This change is the service core: the merge in the workspace service, the job of the version origin on each state version read, and their tests. The change concurrent-applies-merge-tfe wires the core to the TFE-compatible upload route and adds the adapter test, the docs page and the e2e step. The split keeps each task to one file and one function.

## Decisions

1. **Serve base per claim.** Serve reads under a claim from the named base state version, never from latest. Reads without a claim return latest. A request names its claim through the job token (ADR 369 decision 1). Decision 4 says how an upload reaches the merge path.
2. **Merge per instance with atomic commit.** Merge uploads one resource instance at a time and commit with compare-and-swap on the serial in one fenced transaction. A conflict on one instance refuses the whole upload. A failed merge writes nothing.
3. **One MD5 helper.** The merged state is bytes in memory. The merge computes their size and MD5 with the existing helper `DigestBytes` of the blob package and writes them through the existing streamed-write path of the workspace service. The merge adds no import of crypto/md5.
4. **The job stored at create selects the merge (SECURITY).** At create, the store already records the job of a job token as the origin of the pending version (column `origin_job` of `state_versions`, the job field of the version origin, which exists on main). The job comes from the job token of the create request, never from the upload request. This change adds no column, no migration, no backup column and no new store method.
   - The codec row `codec.StateVersionRow` gets the NEW field `OriginJob`, so that each state version read of both SQL adapters returns the job of the version origin (the queries already select `origin_job`).
   - The NEW method `MergeStateUpload` of the workspace service handles a version when all of these are true: the job of the version origin is not empty, `LockID` is empty, `UnlockedWrite` is false, and the job has a claim on the workspace. Each other version goes to the existing `Upload` method with no change. The method takes no claim name as input, so no caller can select the path.
   - Claim lookup: `MergeStateUpload` calls `ListClaims(ctx, workspace)` of the `ClaimStore` and keeps the claims with `JobID` equal to the job of the version origin and `WorkspaceID` equal to the workspace of the version. It ignores a refused claim. It takes the newest of the rest (the last in accept order). The base of the merge is `Claim.Base` of that claim. If the job has no accepted or ended claim on the workspace, the version goes to the existing path, as a job token with no claim does today.
   - Precedence: for one version, the claim-bound merge beats the plain capability upload. There is no other precedence rule.
   - Liveness: the commit checks in its transaction, with the namespace fence, that the claim is still live (ADR 368 decision 4). The lookup reads ended claims too, so an ended claim returns `ErrClaimEnded` and never `ErrClaimRequired`. A superseded base returns `ErrBaseSuperseded`, an instance conflict `ErrInstanceConflict`, a strict case `ErrWholeUnitLocked` (all three NEW). A wrong capability and a checksum mismatch return the existing sentinels. A failed merge writes nothing.
   - Touches: after a merge commits, `MergeStateUpload` calls `ClaimRegistry.NoteCommitted(ctx, fence, workspace, version, addresses)` with the addresses of the instances that the merge changed, under the same fence. `AddClaimTouch` runs its own fenced transaction, so the touch is written right after the commit transaction, not in it. If the touch fails, the method returns the error, logs it with the version ID, and the commit stays. The per-instance conflict check against the base of each later merge stays as a separate layer that does not rely on the touch. A later change moves the touch into the commit transaction. PM decision, rule 16. Benchmark: a derived record after the commit with a fail-closed independent check, as an outbox written after the commit with a read-side guard.
   - Idempotency: a retry of a finalized claim-bound upload with the same capability and the same content succeeds, with no second merge and no second serial (ADR 26 decision 7). The server stores the merged result with the version at finalize, and a replay returns it. A retry with different content gets the existing refusal.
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

In internal/store/codec/workspaces.go: the NEW field `OriginJob string` of `StateVersionRow`.

No endpoint, table, column or CLI output changes in this change.

## Structure

Unexported type claimMerge with fields claimID, jobID, baseID, baseSerial, and claimFence and constructor newClaimMerge that checks the claim state (accepted, or ended for the `ErrClaimEnded` answer), that the claim belongs to the stored job and the workspace of the version, base presence, and fence before merge. `newClaimMerge` gets the claim from `ListClaims` (no get-by-ID method). The tests use `MemoryClaimStore`, which runs the same conformance suite as the SQL adapters.

## Risks

- A merge that reads latest instead of base breaks plan safety.
- A non-atomic commit leaves a half merged state.
- A missing fence check lets a stale job overwrite a new state version.
- A path choice that a caller makes lets the caller pick the merge path or skip it. Decision 4 uses the job stored at create, and the method takes no claim name.
- The touch is written after the commit, not in it (decision 4, Touches). The per-instance check of each later merge still refuses an overlap.

## Layers (defense in depth)

The adapter layer and its hostile test are in concurrent-applies-merge-tfe.

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | Service checks the capability, accepted claim state, base presence, strict cases, empty upload, per-instance conflict, and serial nextness before commit. `MergeStateUpload` checks that the claim it found belongs to the stored job and to the workspace of the version. | Replay an expired claim, an upload outside the claim, a same-instance double change, a foreign claim, and a replay of a finalized upload with changed content directly to the service and expect refusal. |
| store | Store keeps the job of the create (`origin_job`) with the pending version, written at create from the job token, and each state version read returns it. It commits blob reference, merged state, and next serial in one fenced transaction with compare-and-swap on current serial, and checks in that transaction that the claim is live. | Run two concurrent commits from the same current serial and prove only one wins; kill the process mid-merge and prove no half state appears; end the claim between create and commit and prove the commit fails with `ErrClaimEnded`. |
