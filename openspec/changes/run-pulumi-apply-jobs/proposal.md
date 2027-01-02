# Run apply jobs of Pulumi stacks on runners

Issues: #5570 (the apply part) and #5634. Part of the exit test of milestone 5 (`docs/roadmap.md`, steps 2, 5 and 6).

## Why

**Persona: developer.** A developer has a Pulumi stack, a runner pool and an approval rule. The developer wants the server to preview a change, to show the plan to the approvers, and to apply exactly that plan after the approval. Today the server answers 422 `job.unsupported` for an apply of a stack, so the team runs `pulumi up` on a laptop, and no approval binds to what the laptop applies.

After this change the user path is:

| Step | Surface | Error that the person may see | What helps |
| --- | --- | --- | --- |
| Start an apply of the stack | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with `"operation":"apply"` | 422 `job.no-source` | Name a commit of a connection or a file set in the request |
| The runner previews and saves the plan | job log of the step `preview` | The step fails, and its reason names the Pulumi CLI version that the runner has and the version 3.262.0 that an apply needs | Install the Pulumi CLI 3.262.0 or newer on the runner |
| Read the plan and its unknown properties | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary` | 404 `job.plan-not-available` | Read the log of the plan phase |
| Approve the plan | `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals` | 409 `job.plan-unreadable`: the server cannot read the unknown properties of the plan | Start the job again |
| The runner applies the saved plan | job log of the step `up` | The job fails with `job.plan-stale`: the state of the stack changed after the plan | Start the job again |
| Read the result | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` | - | - |

## Evidence

We ran these cases on 2 January 2027 with the machine runner of the e2e suite, the launcher binary and the Pulumi CLI 3.262.0, on `main` at 30cd8e5d.

- The refusal: `checkRunnerTool` in `pkg/dustpan/jobservice.go` returns `job.ErrUnsupported` for an apply of a stack. `TestApplyStartRefusals` has the row "Pulumi stack".
- The steps of the apply exist in `applySteps` of the same file. The preview saves the plan with `--save-plan` and declares the part `plan-apply` only.
- With the two start refusals removed in a local build, and with a commit of the fake Git host as the source, one job ran the preview, stored `plan-apply`, and then waited: the log of the server says `the plan is unknown: the runner stored no readable part (plan-display)`, and the gate decision is `warn`. So an apply needs the readable part.
- With a readable part from a second preview in the same local build, the same job went on: the decision was `allow`, the runner claimed the apply phase, the launcher wrote the plan file and checked its hash, `pulumi up --plan` made the update with version 1, and the job ended `succeeded`.
- No code compares the Pulumi CLI version: `rg -n '3\.262|MinPulumi|PulumiVersion' --type go -g '!*_test.go' pkg internal cmd` gives no line.
- No code compares the state version of the plan when an update starts: `StartUpdate` in `internal/store/sqlite/updates.go` checks the job claim, the manual lock, the change hold and the gate revision.
- An approval does not open the readable part: `checkPlan` in `pkg/job/service_approve.go` reads the plan record only.
- A new plan voids each approval today: `replan` in `internal/store/jobstore/events.go` sets `Approvals = nil`. The conformance case `testReplanDropsApprovals` keeps this.

## What changes

- The server starts an apply job of a live Pulumi stack. The plan phase has the steps of a plan job, and its step `preview` also saves the update plan. One run of the preview writes both parts: `plan-display` from its standard output and `plan-apply` from the plan file (ADR 437 decision 2). The apply phase has the steps `apply-install` (`pulumi install`) and `up` (`pulumi up --plan`).
- An apply needs the Pulumi CLI 3.262.0 or newer (ADR 437 decision 4). The launcher reads the version before a Pulumi step that saves a plan or changes resources, and refuses an older or unreadable version. The server refuses the start of a mutating update of a job with an older version. The reason names the version that was found and the fix.
- The server compares the state version of the stored plan with the state of the stack when a runner claims the apply phase, and again in the transaction that starts the update (ADR 437 decision 1). A difference refuses the start, and the job does not apply the plan.
- An approval of a Pulumi plan records the unknown and the masked properties that `plan-display` shows, with their resources (ADR 437 decision 3). The server refuses the approval when it cannot read them (decision 5). The job document shows the record.
- When a new plan of a job voids approvals, the job document names each property that the new plan leaves unknown or masked and that an approver did not see.
- The job document links the update and the state version that the apply wrote.
- `docs/reference/jobs-api.md`, `docs/guides/jobs.md`, `docs/guides/approval-rules.md` and `docs/reference/launcher.md` describe the apply of a stack. The runner guide names the CLI version.

Not in this change:

- A destroy of a stack (ADR 437 decision 7). It stays refused with 422 `job.unsupported` and gets a change of its own.
- `unit:encrypt` in the plan phase. RFC 164 has the question. Until the owner decides, the plan phase of a stack whose plan holds a secret value fails with the error of the CLI, and no part is stored.
- An approval that stays when a new plan has the same set of operations (ADR 299 decision 11). `main` voids each approval on each new plan, which is the stricter rule.
- A drift check of a stack, and a cache of the packages between jobs.

It depends on work that is not on `main`:

- the capture of the standard output of the Pulumi display step (run-pulumi-plan-jobs tasks 1.1 to 1.7, pull requests #6570 and #6594) and the marking of profile secrets (task 1.8);
- the start of an apply job on a runner, for each tool (the missing parts `job.ErrNoSource` and `job.ErrNoResourceClaim`).

## ADR check

- **ADR 437 (owner).** Decision 1: "The plan phase runs `pulumi preview --save-plan`. The apply phase runs `pulumi up --plan` with that file, and the runner checks the hash of the file first. […] The server refuses the apply when the state version of the stack changed after the preview. It checks this at the dispatch, and again when the update starts." Decision 2: "The plan step writes both." Decision 3: "Each approval at L1 records the unknown and the masked properties that the approver saw. When the server cannot read this record, it asks for a new approval." Decision 4: "A runner refuses an apply with an older CLI before the apply runs. The error names the version that it found, and the fix. […] When a job has an apply phase and its plan phase finds an older CLI, the job fails before it asks for an approval (lead). […] The runner checks the version again before the apply." Decision 5: "When the server cannot read the unknown properties from `plan-display`, it refuses the approval and says why." Decision 6: "The part `plan-apply` of a Pulumi plan always has the flag `secret`." Current rule: this ADR. No conflict: this change implements decisions 1 to 6. Decision 7 (a destroy) is not in this change.
- **ADR 462 decision 2 (owner).** "`unit:encrypt` | no | yes | The Pulumi CLI encrypts the secrets that it writes." Current rule: this ADR. No conflict: this change gives the plan phase no action. The effect is in "Not in this change", and RFC 164 asks the owner.
- **ADR 134 decision 5 (owner).** "The standard output and the standard error go to one pipe, which the launcher masks and sends as the log of the step." The owner decision of 31 December 2026 amended it for the server-declared Pulumi display step: its standard output becomes `plan-display` (run-pulumi-plan-jobs). The preview of an apply job is the same server-declared step with one more flag and one more output from a file. Current rule: this ADR, with ADR 199, 330, 414, 416, 439, 443, 462, 465. No conflict: no other step, tool or part gets the standard-output form, and `plan-apply` never comes from the standard output.
- **ADR 102 decisions 2 and 7.** Decision 2: "`plan-display` is the readable JSON plan: `tofu show -json` or `pulumi preview --json`." ADR 437 changes decision 7 and extends decision 2. Not owner-tagged. Current rule: this ADR, with ADR 190, 194, 210, 220, 299, 307, 353, 378, 437, 452. No conflict.
- **ADR 299 decisions 9 and 11 (owner), as ADR 437 changes them.** Decision 11 lets an approval stay when a new plan has the same set of operations. `main` voids each approval on each new plan. This is stricter than the decision, so no apply uses an approval of another plan. No conflict: the record of this change is what a later carry-over compares.
- **ADR 191 decision 6.** "A new plan resets the approvals." ADR 222, 225 and 299 change it. Current rule: this ADR, with ADR 222, 225, 227, 299, 300. No conflict.
- **ADR 486 (owner).** The gates and the 24-hour lifetime at the start of an update. Current rule: this ADR. No conflict: the new comparison runs in the same transaction, next to the gate revision.
- **ADR 12 and ADR 13.** The shared packages stay tool-neutral. The record of an approval names properties of a plan, which each tool has. The rule that fills it is in the wiring and in `internal/pulumiplan`. No conflict.

## Open questions

Open questions: none

Questions considered and answered:

- **May the preview of an apply job use the standard-output form?** Yes. The owner decision of 31 December 2026 names the server-declared Pulumi display step. The apply preview is that step. The server still refuses the form for each other step, and for `plan-apply`.
- **Does the plan phase need `unit:encrypt`?** Only for a plan that holds a secret value (RFC 164). This change does not grant it. The behavior without it is defined: the preview fails, and the job ends `failed` before an approval.
- **What does the launcher compare for the version?** The three numbers of `pulumi version`. A version that it cannot read is refused. A pre-release of 3.262.0 is older than 3.262.0.
- **Which steps need the version?** A Pulumi step that declares `plan-apply`, and a Pulumi step that changes resources. A plan job declares no `plan-apply`, so a preview runs with each version.
- **Is the empty state version of a new stack a version?** Yes. The comparison is an equality of two texts, and a stack with a checkpoint never has the empty text.
- **Does a person's `pulumi up` between the claim and the start apply under the approval?** No. That update changes the state version, and the start of the update of the job is refused.
- **Which approvals get the record?** Each approval of a phase whose plan is a Pulumi plan. An approval of an OpenTofu plan has no record, as today.
- **How large can the record be?** The server stores the SHA-256 of the whole sorted list, the two counts, and the first 200 entries. The refusal of decision 5 also applies when the summary of a change leaves values out.
