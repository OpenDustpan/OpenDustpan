---
version: 10
---

Issue: #1213.

## Why

**Persona: developer.** A developer pushes to a review request and wants a fresh plan for each stack and workspace that the change touches, without starting plans by hand.

The user path this change must make work:

1. **API.** Save a review-request-push trigger on the stack or workspace, with an optional paths filter.
2. **E2e.** Push to a review request on the fake forge and read the plan job.
3. **Console.** Read the plan job, its head commit and its log.
4. **Docs page.** Read the docs page for push plans and the fork rule.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A push from a fork starts nothing. | No plan starts and an audit entry records the fork push. | `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` |
| A push to a review request that touches no path of the filter starts nothing. | No plan starts. Compare the paths of the trigger with the changed files of the review request. | `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}` |
| A plan of a ref that is not protected, or a plan started by a commit hash or a file set, needs a cloud credential. | The plan fails with `job.ErrSecretsWithheld`. The text names the namespace setting `reviewRequestPlans.profiles` and its value `none`, and says that the setting is not available yet. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| A trigger is saved with an empty, absolute or escaping paths pattern. | The save is refused with a request error that names the pattern. | `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` |
| A push trigger save fails with 409 `runner.pool-required`. | The namespace has no runner pool for jobs, so a push cannot start a plan. Make a pool, then save the trigger again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- Trigger already stores LastSaver and LastSaverID. Proof: `Trigger` in pkg/trigger/trigger.go
- No Dispatcher.ReviewRequest exists yet. Proof: rg -n -F --glob '!*_test.go' 'Dispatcher.ReviewRequest' pkg internal cmd matches 0
- The source policy package exists. Proof: pkg/source exists true

## What Changes

- Trigger gains the Paths field. A trigger with no paths of its own stores none and watches the working directory of the code location of the unit. The API always shows the paths that the trigger watches and where they come from.
- The answer of a replaced plan says why it stopped: "replaced by the plan for" and the commit.
- A push plan acts as the run-as principal of the trigger. A trigger with no run-as principal starts no plan.
- Push intake matches units on repository and branch, filters on paths, refuses fork pushes with an audit entry and replaces the older plan of the same trigger.
- Started jobs record the source kind forge.
- Under the default `none` of the setting `reviewRequestPlans.profiles`, the ref of the plan decides for every source kind (owner, 2026-12-05; ADR 409 decision 1). A plan of a ref that is not protected opens no profile. A plan that starts by a commit hash or by a file set has no ref, so it opens no profile either. This holds for each source kind, not only `forge`. A plan that needs a credential fails with `job.ErrSecretsWithheld`, and the error names the setting `reviewRequestPlans.profiles`. No change builds the setting yet (ADR 405, Consequences), so the error says that the setting is not available yet. The change that builds the setting removes these words.
- The profile open checks the protection of the ref again. A ref that lost its protection after the job start opens no profile, and the server writes an audit entry.

Out of scope:

- Schedule and follows triggers
- Pre-merge apply and apply after the merge
- The full fork code policy in pkg/source
- The plan comment and the commit status on the review request
- The namespace setting `reviewRequestPlans.profiles`, its value `read`, its route and the facts of `profile.open`

Depends on:

- run-triggers
- git-host-webhook-intake-post
- add-job-service-routes-start-1
- write-state-version-unit-state-follows-trigger-start (task 2.4). It connects the run-as principal of a trigger to the job service. Until then, main refuses each start that no person makes, and this change keeps that refusal.

## Usability

Where the path still costs the person time or surprises them:

- A push that starts nothing surprises the author, so the trigger detail shows the repository, the branch and the paths filter.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Trigger domain stores LastSaver and LastSaverID. (`Trigger` in `pkg/trigger/trigger.go`)
- A person can save a trigger of the kind `review-request-push`. No push starts a plan. (`KindReviewRequestPush` in `pkg/trigger/trigger.go`)
- The trigger.Dispatcher port exists. It has no method for a push. (`Dispatcher` in `pkg/trigger/ports.go`)
- Two layers refuse each start that no person makes. (`start` in `pkg/trigger/dispatcher.go`, `StartPlan` in `pkg/trigger/jobstarter/jobstarter.go`)
- A save of a trigger of any kind that is on fails with 409 `runner.pool-required` in a namespace with no pool for jobs. (`checkPool` in `pkg/trigger/save_pool.go`)
- The receipt of a webhook of the Git host is stored. Nothing reads the receipts yet. (`ReceiveEvent` in `pkg/forge/receive.go`)
- Trigger test doubles build a Dispatcher. (`pkg/trigger/triggertest/doubles.go`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 267: Run triggers: three kinds, a plan only, started through the job service** (not owner-tagged).

- Decisions that apply: 9 (changed), 15 (current), 19 (changed).
- Changed by: ADR 273 changes decision 14; ADR 299 changes decisions 14 and 19; ADR 307 extends decision 8; ADR 310 changes decision 22; ADR 338 changes decision 14; ADR 369 changes decision 14; ADR 370 changes decision 14; ADR 407 changes decision 9; ADR 413 changes decision 9. Chain to the end: ADR 273, ADR 299, ADR 307, ADR 310, ADR 338, ADR 369, ADR 370, ADR 407, ADR 413, ADR 286, ADR 328, ADR 359, ADR 368.
- Current rule: this ADR, with ADR 273, 299, 307, 310, 369, 370, 407, 413. ADR 407 and ADR 413 let two other features start an apply. A push trigger still starts only a plan.
- Quote: "A trigger starts a plan and nothing else. The acceptance criteria name a plan for each kind. The port that a trigger uses to start a job can start a plan and nothing else."
- Quote: "A push records `forge`."
- Quote: "A unit matches when the review request targets the repository and the branch of its code location."
- Effect: The change starts only plans through the job service, records the source kind forge, and matches units on repository, branch and paths.
- Conflict: none.

**ADR 299: Review requests and change orders: one integration with the Git host** (owner-tagged: decisions 20 and 21).

- Decisions that apply: 20 and 21.
- Current rule: see the row of ADR 299 in `docs/adr/INDEX.md`.
- Quote: "A plan runs with credentials only when the opener and each pusher of its head are linked to a principal that holds `unit:run-plan`."
- Quote: "A review request from a fork gets no plan until a trusted person comments."
- Effect: A push plan checks the opener and each pusher. A push from a fork starts nothing. The comment of a trusted person is out of scope.
- Conflict: none. The two rules add to the profile rule of ADR 409.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged: decision 7).

- Decisions that apply: 7.
- Current rule: see the row of ADR 369 in `docs/adr/INDEX.md`.
- Quote: "A job that a run trigger starts acts and reads as the run-as principal of the trigger, not with the grants of the last saver."
- Effect: A push plan acts as the run-as principal of the trigger.
- Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 315 extends. Chain to the end: ADR 315.
- Current rule: this ADR, with ADR 315.
- Quote: "Docs in the same pull request. A pull request that adds or changes a feature that a person or a client can see adds or changes its page in the user documentation."
- Effect: The change ships its docs page in the same pull request.
- Conflict: none.

**ADR 405: Profile credentials in review request plans, and review units in Milestone 5** (owner-tagged: decisions 1 and 2).

- Decisions that apply: 1 (changed).
- Changed by: ADR 409 changes decision 1. Chain to the end: ADR 409.
- Current rule: this ADR, with ADR 409.
- Quote: "A plan with the source kind `forge` of a branch that is not protected opens no profile. A plan that needs a credential fails with `job.ErrSecretsWithheld`. The error names the setting."
- Effect: The change builds the default `none`, with the rule of ADR 409 decision 1. The setting value `read` comes in a later change.
- Conflict: none.

**ADR 409: The ref of a plan, one namespace for each view, ownership rule entries, server-made grants, upgrade offers and drafts** (owner, 2026-12-05).

- Decisions that apply: 1 (current).
- Changed by: none.
- Current rule: this ADR.
- Quote: "The ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile under `none`."
- Effect: The profile rule of this change reads the ref of the plan for every source kind. A plan of a ref that is not protected, a start by a commit hash and a start by a file set each open no profile under `none`.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- How does a push match units and what does it start? ADR 267 decisions 9, 15 and 19 answer it: a plan only, through the job service, source kind forge, match on repository and branch with the paths default.
- Does the change need new tooling? No. It is a field and a matcher in the trigger domain with conformance cases.
- Which plans of a ref that is not protected open no profile under `none`: only `forge` plans, or every source kind? Owner decision N4, option B (owner, 2026-12-05; amends ADR 405 decision 1; ADR 409 decision 1): "The ref decides for every source kind. An unprotected ref, or a start by hash or file set, opens no profile under `none`."
- Is the feature available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners, and the API says why. The refusal uses the code `runner.pool-required` (design.md, "Runner pool required").
- Does a trigger with no paths store the directory of the unit at the save? No. ADR 267 decision 19 says that the list defaults to the working directory of the code location. A copy at the save would keep the old directory after a change of the settings. The trigger stores no paths, and each read and each match takes the directory of that time. An issue comment on #1213 asks that the API shows the effective value.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
