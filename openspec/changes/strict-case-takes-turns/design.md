## Context

Job A holds an accepted claim and applies. The saved plan of job D reads a data source, so the server cannot prove D disjoint. D must not apply while another claim is accepted. A wrong "disjoint" loses state, so this is security code, and each unproven step is strict.

## Decisions

1. **The server reads the stored plan.** A NEW port of `pkg/workspace` answers one question about the plan of a job. The adapter in the NEW package `internal/claimplan` finds the newest plan phase of the job and reads its `plan-display` part. No older plan stands in for a newest phase with no plan.
2. **The proof is one-sided.** `tofuplan.ReadsDataSource` returns false only after it read the configuration, the prior state, the planned values, the changes, the deferred changes and the drift of every module, and each resource was managed. An unknown mode, a missing part, a plan marked as errored or a limit is an error. The caller treats each error as strict.
3. **The read is before the transaction.** The plan part is in the blob store, and a transaction must not wait for it. A committed plan part does not change, so the answer stays true for that plan. A job can plan again and get another plan, so the claim stores the plan ID, and the apply gate refuses a claim of another plan (decision 8). The check against the other claims is inside the claim transaction.
4. **The claim stores its case.** `strict_case` is empty, `data-source` or `data-source-unproven`. A strict claim conflicts with every accepted claim. Every claim conflicts with an accepted strict claim. The refusal names the shared address when there is one, or else the case.
5. **No plan reader means strict.** A server that has no reader for stored plans proves nothing.
6. **A strict claim needs the current state version as its base.** The upload commits the whole document, with the serial of the current state version plus 1. A touch of every address is recorded, so a later claim on an older base is refused. Limit: a direct write of the job, through the HTTP backend or without the workspace lock, records no touch, as for every direct write. A later claim on the older base can then be accepted, and its upload is refused when an instance conflicts.
7. **The refusal is final for the job.** The job service starts a fresh plan in a new job after release. See [Automatic continuation](#automatic-continuation).
8. **A claim holds for one plan.** The claim of a job stores the ID of its newest plan, also when the server cannot read that plan, or empty when the job has no plan. The apply gate compares it with the newest plan of the job. A retry matches on the plan ID and not on the case, so a store that failed for a moment never turns a retry into a refusal.
9. **A new plan ends the old claim of its job.** The apply of the old plan can never start. Without this rule, the old claim refuses the new one, and the refusal blocks the job for good. The end, its audit entry and the new claim commit together. The end needs another stored plan, so a second register for the same plan cannot make a live claim smaller. The server reads the plan before the transaction, so a slow call can hold an older plan than the claim. `ClaimTx.EndSuperseded` therefore reads the newest plan of the job again in the transaction. When it is another plan, or the job is planning again and has no newest plan, the server ends and stores nothing and answers 503 `ErrClaimPlanChanged`. The caller sends the registration again.
10. **A job store that does not answer is an error.** The server answers 503 and stores nothing. The claim would name no plan, and the job could never apply.
11. **The upload of a strict claim commits the data resources, the outputs and the claimed instances.** The current state version must be the base, or a version that the job of the claim made, because one apply can upload its state more than once. A managed instance that the claim does not name keeps its stored form, and a change of it is refused. Two groups of members can differ, because OpenTofu can write them for each instance on every plan. The ones that come from the configuration, for example `skip_destroy`, come from the upload. The refreshed ones, for example the private data, keep their stored form.
12. **Every other write is refused in two places.** The service refuses it before it reads the body. The finalize of the store refuses it again in its transaction, so a claim that starts during an upload also stops it. The job of the claim is the exception: it can write its whole state through the HTTP backend or without the workspace lock, when the current version is the base or a version of the job. No other claim is live, and the apply changed real resources that the state must hold. The server does not compare that write with the addresses of the claim, as for every direct write of a job. A force-unlock is not refused and does not end the claim. When it writes a state version, that version becomes current, so the server refuses the later upload of the strict claim as superseded.

## Structure

The answer comes from the stored plan through one port, so a register request cannot state it. The case is set only in `ClaimRegistry.Register`, and the register route ignores a field of the body that names it, as it does for each unknown field. The compiler cannot prove that a plan has no data source, so the reader is a guard with removal tests.

## Contract

Port. `pkg/workspace` declares it as an unexported interface, the type of `ClaimRegistryConfig.Plans`, because only the claim registry of the server uses it. An exported type would join the frozen SDK:

- `ReadClaimPlan(ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string) (string, bool, error)`, the plan ID and whether the plan reads a data source. With an error, the ID names the plan that the server cannot read. Errors: `claimplan.ErrUnproven` (NEW), `namespace.ErrUnavailable` when the job store does not answer, or the error of the ended context.
- `ClaimTx.EndSuperseded(ctx context.Context, claimID string, at time.Time) error` (NEW). Error: `ErrClaimNotFound`.
- Conformance suite: `claimplantest.Run` in the NEW package `internal/claimplan/claimplantest`.

Functions:

- `tofuplan.ReadsDataSource(r io.Reader, limit int64) (bool, error)`. Errors: `tofuplan.ErrPlanFormat`, `tofuplan.ErrPlanTooLarge`.
- `claimplan.New(jobs Jobs, parts Parts, logger *slog.Logger) (*Reader, error)`. Error: `claimplan.ErrMissingDependency`.

API. No new route, no new error code and no new action:

- `POST` of the claim register route: 409 `claim-overlap` for a strict conflict. The message is `claim takes turns with an accepted claim: blocked by <claim ID>, case <case>`.
- A claim in the claim list gets `strictCase` and `refusalCase`. Each is a string that is `data-source`, `data-source-unproven` or empty.
- The history item of a state version gets `strictCase` with the same values.

Stored schema, in the baseline of each dialect. Table `workspace_claims`:

- `strict_case text NOT NULL DEFAULT ''`, one of the three values.
- `plan_id text NOT NULL DEFAULT ''`. A claim with a job and no plan ID has the case `data-source-unproven`.
- `refusal_case text NOT NULL DEFAULT ''`, one of the three values. A refused claim has a blocker and exactly one of `overlap_address` and `refusal_case`. Another claim has none of them.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Decoder (`internal/tofuplan`) | Every part is read, an unknown mode or a missing part is an error, and the size and the module depth are limited. | `TestReadsDataSourceHostile`, `TestReadsDataSourceLimit` |
| Adapter (`internal/claimplan`) | The job is a job of the same workspace, namespace and tool. Each error means "not proven". | `claimplantest.Run`, `TestReaderHostile` |
| Domain (`ClaimRegistry.Register`) | An error or no reader is strict. The conflict check runs in the claim transaction. | `TestRegisterStrictHostile` |
| Store (both dialects) | The constraints of the three columns. A row with an unknown case does not decode. | the claim suite of `workspacetest` |
| End of an old claim (`ClaimTx.EndSuperseded`, all stores) | The plan of the call is the newest plan of the job, read in the claim transaction. | the cases `a plan that changed keeps the claim of its job` and `hostile` of the claim suite |
| Apply gate (`ClaimRegistry.ApplyClaim`) | The claim is of the newest plan of the job. | `TestApplyClaimOfAnotherPlan` |
| HTTP handler | The answer names a claim and a case, never a plan value. The refusal is in the audit log. | `TestRegisterStrictClaimHostile` |
| Upload (`MergeStateUpload`) | A strict claim is live, its base is the current state version, and the managed changes are in the claim. | `TestStrictUploadHostile`, `TestStrictUploadRefusesAnotherCurrent` |
| Other writes (`Service`) | An upload with no claim, a streamed write and a restore of another caller are refused while a strict claim is live. | `TestWriteDuringStrictClaim`, `TestDirectWriteDuringStrictClaim`, `TestLiveStrictClaimHostile` |
| Direct write of the job of the claim (`Service`) | The current version is the base or a version of the job. | `TestStrictJobWritesItsOwnState`, `TestCheckStrictCurrentHostile` |
| Other writes (store, both dialects) | The finalize with no claim checks for a live strict claim in its transaction. | the claim finalize suite of `storetest` |

## Risks

- A wrong check misses a data source, and two applies overlap. The upload guard of a claim that is not strict stays, so its upload with a data resource is still refused.
- The runner uploads the readable plan and the plan that it applies. The server checks the size and the hash of each, and cannot prove that they are the same plan. A hostile runner can hide a data source. The upload guard then refuses the state.
- A job with no readable plan takes turns. This is the price of failing closed.
- `claim-register-uses-closure-check` plans a second reader in `internal/claimplan`. Its design now adds a method to the port and the adapter of this change.

## Automatic continuation

These are agent decisions for #4144. [M8 test 4](../../../docs/roadmap.md#L658) and the [original decision](https://github.com/OpenDustpan/OpenDustpan/blob/8e4836437/openspec/changes/strict-case-takes-turns/proposal.md#L116) require the service to carry the work forward. ADR 302 decision 2 and the accepted [terminal rule](../../specs/concurrent-claims/spec.md#requirement-blocked-status-is-final) keep the old job blocked. ADR 368 decision 5 governs wrapper retries separately.

### From strict refusal to durable wait

The stack supplies the plan binding and strict fields (#5666), then upload and history (#5783). Under the claim lock, registration now selects the strict cause even when a shared address wins in the response. The existing refusal audit records `strictConflict` once, with the registering case first and the holder case second in priority. This explains the refusal without changing the protocol. Neither the audit nor the reason text authorizes a successor. Task 5.1 stores pending intent under the same lock.

**Agent decisions for #4144, task 5.1 (no owner approval claimed)**

- Follow the existing claim transaction and audit rules (#6520). Preserve the shared address in the runner response so the operator still sees the actionable conflict. Copy the claim principal and trigger verbatim. The server audit subject cannot establish job ownership.
- Serialize positions under the workspace lock. Read the whole queue in sequence and validate it against the workspace and claims before returning any row. This costs linear work in the history and a damaged tail stops registration. It prevents a later waiter from silently overtaking an invalid head. [PostgreSQL 18 locking clauses](https://www.postgresql.org/docs/18/sql-select.html#SQL-FOR-UPDATE-SHARE) describe the inconsistent view from skipping locked rows. [SQLite isolation](https://www.sqlite.org/isolation.html) describes its single writer.
- Retain positions until workspace purge during normal operation. A restore clears the queue along with the claims that establish its order. The holder can end after the refusal. Do not infer a wait from old claims. The pre-claim path in #4120 must use the same sequence and predecessor key and add explicit validation for its own evidence before writing. There is no independent queue here.
- Open work after 5.1 includes reconciliation across the separate job block commit, checking current authority and ownership for admission, transfer, wakeup and recovery. No wait authorizes a dispatch.

Before replay or replacement, reject an accepted holder outside the workspace, without an ID or inconsistent with the accepted claim state rules. Check the workspace and shape of a matching stored refusal before returning its blocker. Use the existing generic 422 response for an invalid claim. This can stop registration until a damaged row is repaired, but avoids copying an untrusted case or blocker into a refusal. `TestStrictConflictAudit`, `TestStrictConflictRestored`, `TestStrictConflictRestoredRetry` and `TestStrictConflictReplay` cover selection, rejection and replay.

1. In `ClaimRegistry.Register`, persist the intent with the refused claim through the same fenced `ClaimTx`. Derive the case from the registering claim and the selected live blocker under that lock. An address takes precedence in the 409 and can leave `RefusalCase` empty. Preserve that response. Record both strict facts separately for recovery. Exclude ordinary overlap and wrapper requests. Never reconstruct intent for older rows without this evidence.
2. Give the wait an immutable namespace ID, workspace ID, predecessor job ID, refused claim and plan reference, holder ID, original principal and trigger references, and a positive sequence allocated under the workspace lock. Use unique keys for the scoped predecessor, queue position and nonempty successor. Reject a replay with different bindings. Use the same write fence, constraints and conformance tests in SQLite and PostgreSQL. Reuse the position on identical retries. Store no token, plan contents or consent.
3. `Handler.refusalAnswer` in `internal/api/runnerapi/claims.go` calls `DurableClaimer.Block` after registration. Keep the intent pending until that exact job is terminally blocked by that refusal. On recovery reconcile an interrupted block through the same guarded transition. A conflicting outcome must never create a successor. Release can precede this transition. Scan durable waits on startup and periodically, and wake on committed release. Notifications can be lost or repeated.

### Ordering and admission

- Recheck the oldest unresolved position under workspace serialization. Verify the holder ended and no conflicting claim or lock remains. A missing or unreadable holder is no proof of release. Use committed expiry, never a timer alone. Protect the head against new arrivals through fresh registration. If its successor blocks again, keep its place for the next linked attempt. Resolve the old position atomically on transfer, terminal stop or successful acquisition. A transient failure delays later work. This costs throughput but prevents starvation.
- Share that ordering with [#4120, runner-job-waits-for-plain-holder](../local-run-without-wrapper/specs/concurrent-applies/spec.md#requirement-runner-job-waits-for-plain-holder). The plain holder implementation supplies lock identity and committed release, expiry and force-unlock. It must join the same serialization and restart tests. No second queue or dependency on draft #5700.
- Resolve the original immutable subject in the current namespace. Preserve the initiating actor and trigger identity separately from the service actor. Follow `pkg/job/service.go` (`StartOnce`), `operation_actions.go` and the revalidation pattern in `follows.go`. Check the unit and current actions before protected reads. Rebuild a plan request from trusted intent. Revalidate manual, scheduled and background origins, including disabled triggers, at retry. Never replay a stored spec, privileged override or caller key.
- Recheck owner, namespace fence, unit, source, pool, policy, cancellation, approval state, base and queue head at the write boundary. Use version checks for reads outside the transaction. If a dependency cannot prove freshness, defer. Commit the new plan job, predecessor link, admission record and durable dispatch intent together. Key creation by scoped predecessor. A contender or ambiguous commit must reread that binding. Revalidate before dispatch and deduplicate delivery by successor ID. Exactly once covers durable creation, even when delivery repeats.
- Repeat the checks at claim and apply. A changed base invalidates the plan and consent. Require a new claim for the newest plan and explicit fresh approval even for a source that normally applies automatically. Cancellation or revoked authority stops progress. A read failure leaves the wait retryable. Neither permits dispatch or success metadata.
- Extend the existing job read with optional wait status, blocker, case, predecessor and successor. Authorize each side before lookup and projection. Omit inaccessible links and derived details exactly as for absent links. Preserve a safe visible explanation for an authorized reader. Never expose raw dependency errors.

[HCP Terraform run ordering](https://developer.hashicorp.com/terraform/cloud-docs/run/remote-operations) illustrates a visible workspace queue and separate confirmation. [AWS on idempotent APIs](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-APIs/) motivates a stable intent key and atomic recording of side effects. Using the predecessor avoids collapsing distinct submissions with identical inputs.
