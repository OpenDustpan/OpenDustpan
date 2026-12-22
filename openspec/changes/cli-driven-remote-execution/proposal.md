---
version: 7
---

Roadmap: `docs/roadmap.md:304` (CLI-driven remote execution).

## Why

**Persona: developer.** A Developer runs OpenTofu against the server and wants tofu plan to run on a runner from the CLI and stream its log, with secret variables masked and a plain refusal of the apply until the apply design is decided.

The user path this change must make work:

1. **API.** Set execution-mode agent on the workspace through the API.
2. **CLI.** Run tofu plan with the cloud block and read the runner log in the CLI.
3. **CLI.** Read the refusal of tofu apply that names local execution.
4. **Docs page.** Follow the docs page for remote execution from setup to plan.
5. **E2e.** Run the real OpenTofu CLI against a workspace with execution-mode agent and a test runner.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| tofu plan on a workspace with execution-mode local runs locally | The workspace runs locally and never reaches a runner. Set execution-mode to agent through the API and run the plan again. | `tofu plan` |
| tofu apply on a speculative-only workspace is refused | The server answers with a JSON:API error that says it runs speculative plans only and names local execution. Run a plan, or run locally. | `tofu plan` |
| A principal without the run grant starts a run and gets no job | The server refuses the run and names the run grant on the workspace. Ask for the grant and run the plan again. | `tofu plan` |
| tofu plan with execution-mode agent in a namespace with no runner pool is refused with 409 `runner.pool-required` | The namespace has no runner pool for jobs, so no runner can run the plan. Make a pool, then run tofu plan again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- Runner protocol and domain code exist in the server. Proof: Pack code lists internal/api/runnerapi, pkg/runner and pkg/runner/runnertest.
- The e2e suite already drives runner and job paths. Proof: Pack e2e lists e2e/jobs_api_test.go, e2e/jobs_plan_test.go, e2e/job_reconcile_test.go and e2e/claim_gate_test.go.
- The workspace routes of the TFE-compatible API exist. Proof: Pack main lists the routes /api/v2/organizations/{}/workspaces/{} and /api/v2/workspaces/{}.
- The apply on a runner is not proved by the pack: the roadmap step says the apply needs a design. Proof: Roadmap step: ADR 254 serves plans only, and the apply stays open in RFC 30.

## What Changes

- Speculative plan of an agent workspace runs as a plan job on a runner with fixed arguments and the signed log read.
- Run variables stay sealed, reach only the runner of the claim, and never reach a log, an audit entry or an answer.
- Poll routes answer without 404 during a remote plan, and every apply route keeps the speculative-only refusal.

Out of scope:

- Runner pools, claims, leases, loss of a runner during a job
- Profiles and secrets providers
- Stored plans and the apply on a runner, so the roadmap apply part stays open
- Pull request automation and apply after the merge
- Console run page
- The remote backend

Depends on:

- add-job-service-routes-start-1 (on main)
- add-job-session-paths-runner-2 (on main)
- launcher-opentofu-credentials (#5659): the tool step gets the address and the credentials of the server.
- The read of the namespace by a job token. Today the job token cannot read the `entitlement-set` of its namespace, so a step with the `cloud` block fails in `tofu init`. The session of the job token work builds this.

## Usability

Where the path still costs the person time or surprises them:

- The Developer must find execution-mode in the workspace settings without reading server logs.
- The tofu apply refusal must name the one next step: run a plan, or run locally.
- The streamed log must show job progress in the CLI without opening the console.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Workspace lock mismatch refusal exists. (`internal/errcode/catalog_workspace.go:12`)
- Workspace locked refusal exists. (`internal/errcode/catalog_workspace.go:15`)
- Runner not-found refusal exists. (`internal/errcode/catalog_runner.go:16`)
- Context of a workspace survives a rename in tests. (`pkg/dustpan/context_test.go:504`)

## What main does not have

A read of main at `8375a57` on 22 December 2026 found these gaps. The first version of this change did not name them. `design.md` gives the design of each one, and `tasks.md` gives one pull request for each one.

- **No file set.** `git grep -il 'fileset' -- pkg internal` finds no package. ADR 199 decides the format, and no code writes or reads it.
- **No code for a job with no git commit.** `job.Location` needs a repository and a ref (`pkg/job/location.go`), and `jobPlanner.checkLocation` refuses a start with no location.
- **No source for the launcher.** The session answers `Source: nil` (`internal/api/runnerapi/session.go`), and the launcher refuses an assignment with a source (`unsupported` in `pkg/launcher/run/run.go`). `give-runner-jobs-their-code` (#5574) brings git packs. It brings no file set.
- **No secret input of a job.** `job.Spec` has no field for run variables, and `job.Step.Env` is not secret.
- **No source kind `cli`** in `job.SourceKinds`.
- **No run record.** A run that a gate refuses has no job, so the adapter needs a stored run.
- **No `execution-mode` of a workspace.** `workspaces.go` writes `local` for each workspace.

## ADR check

**ADR 452: The remote apply of OpenTofu runs as one job and waits at the terminal** (owner-tagged (all decisions)).

- Decisions that apply: 5 (the form of the run ID), 7 and 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The path is `/api/v2/logs/<job ID>/<phase>/<expiry>/<MAC>`."
- Effect: The log URL of the plan has this form. This change keeps the refusal of each apply route until `opentofu-remote-apply` lands.
- Conflict: none.

**ADR 199: File sets: snapshots of sources with no git commit** (owner-tagged: the owner accepted option A of RFC 74).

- Decisions that apply: 1 to 5, 7, 8 and 9 (current).
- Changed by: ADR 286 changes; ADR 310 extends decision 1. Chain to the end: ADR 286, ADR 310.
- Current rule: this ADR, with ADR 286, 310.
- Quote: "The launcher checks the manifest against the digest, and the tar file against the manifest, before it writes to the work directory."
- Effect: The upload becomes a file set. This change has no mounts.
- Conflict: none.

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 254: Remote execution for OpenTofu starts with speculative plans on runners** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current), 3 (current), 4 (changed), 5 (current), 7 (current), 8 (current), 9 (current), 10 (current).
- Changed by: ADR 300 changes decision 6; ADR 310 extends decision 4; ADR 310 extends decision 5; ADR 350 changes decision 4. Chain to the end: ADR 300, ADR 310, ADR 350.
- Current rule: this ADR, with ADR 300, 310, 350.
- Quote: "Slice 1 serves speculative plans only. It serves no apply."
- Quote: "Each workspace keeps `execution-mode` `local` until a person with the action to manage the workspace sets it to `agent` through the API (ADR 17)."
- Quote: "The server refuses a configuration version with `speculative=false` with a JSON:API error"
- Effect: The change keeps slice 1: speculative plans only, opt-in per workspace, file set upload, plan job with change.propose gates, secret run variables, refusal of every apply route, poll answers without 404, and e2e with the real CLI. The apply mapping stays open per decision 10.
- Conflict: none.

**ADR 300: PM answers on runs, recorded** (not owner-tagged).

- Decisions that apply: 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "OpenTofu sends no token to `log-read-url`. The log read therefore uses an HMAC-signed URL."
- Effect: The log read keeps the short-lived signed URL bound to one job, phase, principal and cap, with the check of job read logs at mint and at read.
- Conflict: none.

**ADR 350: OpenDustpan runners replace HCP Terraform agents, and a gap in security is a documented gap** (owner-tagged (all decisions)).

- Decisions that apply: 4 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Until the RFC is accepted, ADR 254 decision 4 holds: the server does not serve the TFE agent pool API."
- Effect: The change does not serve the TFE agent pool API and adds no agent pool path.
- Conflict: none.

## Open questions

none

Each question below has a provisional answer by the PM decision rule (a benchmark, no persona upset or an escape hatch, not wrong after a step back). The owner reviews them on 14 Nov. No provisional answer changes the words of an owner decision.

1. The roadmap step says tofu apply runs the apply on a runner, but the apply design is open. Does the owner accept this change as the plan slice only, with the apply as a later item?
   - Options: Accept the plan slice now and split the apply into a later item after the apply ADR; Hold this change until the apply design is accepted.
   - Provisional decision (owner review 14 Nov): Accept the plan slice now and split the apply into a later item after the apply ADR.
   - Reason: The apply needs decisions on approvals, gates, stored plan and auto-approve that no ADR makes yet. The plan slice is safe alone and fails closed. Benchmark: Google: ship the smallest safe slice first and leave the wider surface for a later change.
   - Persona impact: The Developer gets remote plans now and a clear refusal of the apply; no current flow breaks. Escape hatch: The operator sets the workspace back to execution-mode local and the CLI runs locally.
2. How do is-confirmable and actions/apply map to the approvals and gates of change apply, including auto-approve and the saved plan of -out?
   - Options: Map them to change apply approvals and gates and apply the stored plan of the run; Run the apply as a plain job without approvals and gates.
   - Provisional decision (owner review 14 Nov): Map them to change apply approvals and gates and apply the stored plan of the run.
   - Reason: ADR 254 decision 10 names this mapping as open and it needs its own ADR before any apply ships. Benchmark: AWS: IAM needs an explicit allow before a mutating action runs; HCP Terraform needs an approval before a confirmable apply.
   - Persona impact: The Developer sees the same tofu apply flow with a wait for approval when a rule needs one. Escape hatch: Set the workspace back to execution-mode local.

Questions considered and answered:

- What does the CLI do on an `agent` workspace of a namespace with no runner pool? ADR 254 decision 2 says that `operations` is `true` only when the namespace has a runner pool. With `operations` `false`, the CLI runs the plan on the workstation and says nothing about the pool. So the server refuses `execution-mode` `agent` with 409 `runner.pool-required` while the namespace has no pool for jobs. It answers the same error to a start. And it refuses the removal of the last pool for jobs while a workspace of the namespace is `agent` (lead, 2026-12-22), so the CLI never plans on the workstation without a message.
- Can a runner start a remote run inside its own plan? The checkout has the `cloud` block, and the workspace says `agent`. OpenTofu then would start a second remote run. The plan step sets `TF_FORCE_LOCAL_BACKEND`, which makes the `cloud` block use the server for the state only. The e2e step proves it, and the server refuses a run that a job token starts.

- Does remote execution change workspaces that never opted in? ADR 254 decision 2: each workspace keeps execution-mode local until a person sets it to agent through the API.
- How are run variables and logs kept secret? ADR 254 decision 5 and ADR 300 decision 6: seal variables in the job spec, mask them in the log, read the log through a signed URL checked at mint and at read.
- Does this change add the apply on a runner? No. ADR 254 decisions 7 and 10 keep the apply refused and open for the apply design. This change records it as an open question for the owner.
- Is a remote plan available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners, and the API says why. The refusal uses the NEW code `runner.pool-required` (design.md, "Runner pool required").

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
