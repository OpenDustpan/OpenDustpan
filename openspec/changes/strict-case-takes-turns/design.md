## Context

Job A holds an accepted claim and applies. The saved plan of job D reads a data source, so the server cannot prove D disjoint. D must not apply while another claim is accepted. A wrong "disjoint" loses state, so this is security code, and each unproven step is strict.

## Decisions

1. **The server reads the stored plan.** The NEW port `workspace.ClaimPlans` answers one question about the plan of a job. The adapter in the NEW package `internal/claimplan` finds the newest plan phase of the job and reads its `plan-display` part. No older plan stands in for a newest phase with no plan.
2. **The proof is one-sided.** `tofuplan.ReadsDataSource` returns false only after it read the configuration, the prior state, the changes and the drift of every module, and each resource was managed. An unknown mode, a missing part or a limit is an error. The caller treats each error as strict.
3. **The read is before the transaction.** The plan part is in the blob store, and a transaction must not wait for it. A committed plan part does not change, so the answer stays true. The check against the other claims is inside the claim transaction.
4. **The claim stores its case.** `strict_case` is empty, `data-source` or `data-source-unproven`. A strict claim conflicts with every accepted claim. Every claim conflicts with an accepted strict claim. The refusal names the shared address when there is one, or else the case.
5. **No plan reader means strict.** A server that has no reader for stored plans proves nothing.
6. **A strict claim needs the current state version as its base.** The upload commits the whole document, with the serial of the current state version plus 1. A touch of every address is recorded, so a later claim on an older base is refused.
7. **The refusal is final for the job.** The person starts a new job after the blocking claim ends.

## Structure

The answer comes from the stored plan through one port, so a register request cannot state it. The unexported field for the case is set only in `ClaimRegistry.Register`. The compiler cannot prove that a plan has no data source, so the reader is a guard with removal tests.

## Contract

Port, in the NEW file `pkg/workspace/claimplans.go`:

- `ClaimPlans.ReadsDataSource(ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string) (bool, error)`. Errors: `ErrClaimPlanUnproven` (NEW), or the error of the ended context.
- Conformance suite: `workspacetest.RunClaimPlans` in the NEW file `pkg/workspace/workspacetest/claimplans.go`.

Functions:

- `tofuplan.ReadsDataSource(r io.Reader, limit int64) (bool, error)`. Errors: `tofuplan.ErrPlanFormat`, `tofuplan.ErrPlanTooLarge`.
- `claimplan.New(jobs Jobs, parts Parts) (*Reader, error)`. Error: `claimplan.ErrMissingDependency`.

API. No new route, no new error code and no new action:

- `POST` of the claim register route: 409 `claim-overlap` for a strict conflict. The message is `claim takes turns with an accepted claim: blocked by <claim ID>, case <case>`.
- A claim in the claim list gets `strictCase` and `refusalCase`. Each is a string that is `data-source`, `data-source-unproven` or empty.
- The history item of a state version gets `strictCase` with the same values.

Stored schema, in the baseline of each dialect. Table `workspace_claims`:

- `strict_case text NOT NULL DEFAULT ''`, one of the three values.
- `refusal_case text NOT NULL DEFAULT ''`, one of the three values. A refused claim has a blocker and exactly one of `overlap_address` and `refusal_case`. Another claim has none of them.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Decoder (`internal/tofuplan`) | Every part is read, an unknown mode or a missing part is an error, and the size and the module depth are limited. | `TestReadsDataSourceHostile`, `TestReadsDataSourceLimit` |
| Adapter (`internal/claimplan`) | The job is a job of the same workspace, namespace and tool. Each error means "not proven". | `workspacetest.RunClaimPlans`, `TestReaderHostile` |
| Domain (`ClaimRegistry.Register`) | An error or no reader is strict. The conflict check runs in the claim transaction. | `TestRegisterStrictHostile` |
| Store (both dialects) | The constraints of the two columns. A row with an unknown case does not decode. | the claim suite of `workspacetest` |
| HTTP handler | The answer names a claim and a case, never a plan value. The refusal is in the audit log. | `TestRegisterStrictClaimHostile` |
| Upload (`MergeStateUpload`) | A strict claim is live, its base is the current state version, and the managed changes are in the claim. | `TestStrictUploadHostile` |

## Risks

- A wrong check misses a data source, and two applies overlap. The upload guard of a claim that is not strict stays, so its upload with a data resource is still refused.
- A job with no readable plan takes turns. This is the price of failing closed.
- `claim-register-uses-closure-check` plans a second reader in `internal/claimplan`. It can add its method to the same adapter.
