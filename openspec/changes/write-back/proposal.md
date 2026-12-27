---
version: 10
---

Roadmap: `docs/roadmap.md:300` (Write-back).

## Why

**Persona: developer.** A Developer keeps unit config in git and edits one value from the API. The server commits the edit with the trailer of the job, so the team sees the change in git and the next plan shows it.

The user path this change must make work:

1. **API.** Developer edits a config value of a stack or workspace through the tool-neutral API.
2. **Server start.** Server validates the edit, fixes the base commit, and starts a write-back job. By default the job commits to the new branch `dustpan/<job ID>` and opens a review request. When the unit settings say `direct-push`, the job commits to the branch of the code location.
3. **API.** Developer reads the job, the commit and the review request. After the merge, or after a direct push, the next plan shows the edit.
4. **Docs page.** Developer follows the docs page for API config edits and write-back.
5. **E2e.** E2e drives the real binary over TLS against the fake forge and checks the commit trailer and the next plan.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| API edit names a file outside the editable config files | Edit refused: path is not an editable config file. The answer names the files that the unit settings allow. Fix the path and send the edit again. | `GET` of the settings of the unit (`docs/reference/unit-settings-api.md`) |
| The key changed on the branch after the start of the job | Job failed: the job names the file and the key, and no value. Send the edit again. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| A direct push finds that a teammate changed a different key of the same file | Job failed: the job names the file. Send the edit again, so that it starts from the new commit. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| Forge call fails during the deliver phase | Write-back failed on the forge. Read the job record for the error class, then send the edit again. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| API edit fails with 409 `runner.pool-required` | The namespace has no runner pool for jobs, so the server does not push the edit to the forge. No job starts. Make a pool, then send the edit again. | `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |

Evidence for the claims above:

- The unit settings hold the delivery, and its built-in value is `review-request`. Proof: pkg/unitsettings/effective.go and docs/reference/unit-settings-api.md
- An e2e file names unit settings. Proof: e2e/unit_settings_test.go
- A guide names the forge connection step. Proof: docs/guides/connect-github.md
- No e2e file in the pack names Forge. Proof: Forge e2e_count 0
- The Forge port and its conformance suite exist in the tree. Proof: pkg/forge and pkg/forge/forgetest

## What Changes

- API config edit of a unit starts a write-back job that commits only the edited keys, with the trailer of the job.
- The delivery is a review request by default. A direct push is an option of the unit settings. A start request cannot name a delivery.
- The merge or the close of the review request reaches the job. A close with no merge ends the job `rejected`.
- A commit with the trailer that the connection did not make fails the job and writes a `security` audit entry (issue 2466).
- Edits outside the editable config files fail before any forge call.
- A key that changed after the base fails the job with the key named.
- A retryable forge error retries, and a refused forge error fails the job.

Out of scope:

- Runner jobs, plan phases, and stored plans
- Pull request automation and apply after merge
- The values of a changed key in the answer of the job: the job names the file and the key. ADR 101 decision 3 says that the console shows both values. The console reads them from git with the rights of the person, in a change of its own (#5631)
- A check that an OpenTofu variable is sensitive: `*.tfvars.json` does not say it
- Nested key paths, HCL `.tfvars` files, and an edit of a secret value: an edit replaces the whole value of one top-level key, and the server refuses an edit of a Pulumi `secure` value
- Profile opens and secret handling in jobs

Depends on: the NEW port methods `Reviews.FindReview` and `Reviews.FindReviewCommit` in `pkg/forge`, which this change adds, and the new argument of `Reviews.DeleteBranch`. The job routes are on main.

## Usability

Where the path still costs the person time or surprises them:

- The Developer learns the editable files only after a refusal; the docs page shows the editable set first.
- The trailer is opaque until the docs page shows one commit with the job trailer.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The job model has the executor kind `write-back`, the phase `deliver`, the durable kinds and the lookup rule. Nothing claims `job.write-back`. (`pkg/job/executor.go`)
- The job store starts `job.abandon` only for a cancel, a rejection or an expiry after the record of a delivery. (`internal/store/jobstore/events.go (func followUpOf)`)
- The job store compares the whole specification and the request hash for an idempotency key. (`internal/store/jobstore/store.go (func sameKey)`)
- The server stores no email address of a principal. It stores the linked GitHub account. (`pkg/forgelink`)
- The planner refuses each executor but `runner`, and refuses edits. (`pkg/dustpan/jobservice.go (func checkPlanRequest)`)
- The Forge port binds the branch and the digest of the changes in the proof of a commit. (`pkg/forge/forge.go (func DeliveryOf)`)
- `runner.ErrPoolRequired` and the code `runner.pool-required` exist. (`pkg/runner/runner.go`, `internal/errcode/catalog_runner.go`)
- Write-back branch helper is tested. (`pkg/forge/review_test.go:71 (func TestIsWriteBackBranch)`)
- The GitHub commit trailer rule is tested. (`pkg/forge/github/commit_test.go:467 (func TestCommitNeedsATrailerInTheLastBlock)`)
- Blob retry backoff is tested. (`pkg/blob/retry_test.go:43 (func TestDeleteRetriedBacksOff)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 101: Two executors: write-back and runners** (not owner-tagged).

- Decisions that apply: 3 (extended), 4 (current), 5 (current), 6 (current).
- Changed by: ADR 110 extends decision 3; ADR 130 extends decisions 12 and 14; ADR 131 extends decisions 2, 13 and 15; ADR 133 changes decision 10; ADR 133 extends; ADR 134 extends decisions 7, 10 and 13; ADR 164 extends decisions 7, 10, 14 and 15; ADR 300 changes decision 1. Chain to the end: ADR 110, ADR 130, ADR 131, ADR 133, ADR 134, ADR 164, ADR 300, ADR 210, ADR 218, ADR 222, ADR 225, ADR 286, ADR 305, ADR 308, ADR 343, ADR 139, ADR 204, ADR 350, ADR 199, ADR 330, ADR 166, ADR 247, ADR 248, ADR 335, ADR 351, ADR 354, ADR 299, ADR 360, ADR 282, ADR 310, ADR 353, ADR 328, ADR 359, ADR 368, ADR 304.
- Current rule: this ADR, with ADR 110, 130, 131, 133, 134, 164, 300.
- Quote: "Write-back runs in the server."
- Quote: "Write-back edits only the config of the unit."
- Quote: "Write-back does `apply` only."
- Quote: "The team's CI closes a write-back job."
- Effect: This change implements the write-back deliver phase in the server, the config-only edit rule, the apply-only rule, and the CI-close rule for the job.
- The consequence "Write-back needs no runner" does not hold: ADR 407 decision 5 (owner) needs a pool. The unit settings give write-back as the built-in executor when the namespace has no pool, and a start with edits is then refused with `runner.pool-required`. This change does not alter that built-in value.
- Conflict: none, with ADR 407 decision 5 as the newer rule.

**ADR 100: A shared job model on durable operations.**

- Decisions that apply: 7, 11, 12 and 15.
- Quote: "A review request that a person closes without a merge ends the job `rejected`, as a rejection in OpenDustpan does."
- Effect: This change records the merge and the close. It adds the handlers of `job.abandon` and `job.verify`.
- Extension of decision 12: `job.abandon` runs "after a cancel, a rejection or an expiry of a job that delivered". A commit can exist with no record of the delivery, so this change starts it also for a failed job and for a job with no record. The operation also writes a comment, keeps a branch that has another head, and stores its result in the job. The result does not change the state of the ended job: the store writes it with a fence and no event, as it writes the verification.
- ADR 464 changes decisions 7 and 14: a canceled job ends `canceled` when no change began. A canceled direct push that began ends `failed`, and its reason says that it is not known if the commit is on the branch.
- Extension of decision 6: a queued job has a wait reason when something holds it. A `dispatched` write-back job gets one too, `git-host-budget`, while it waits for its share of the calls to the Git host.
- ADR 439 changes decisions 7, 9 and 14 for an apply or a destroy that holds a state lock. A write-back holds no state lock, so ADR 439 does not apply to it. When nobody knows the result of a direct push, the reason of the job says so and never says that nothing was pushed. The next claim searches the branch before it commits.
- Conflict: none. The change adds cases and removes none.

- ADR 472 changes decision 15. After a squash or a rebase the delivered commit is not in the history. The check asks for the delivered commit, then for the merge commit that the host gives, and then for the edited values in the files. It records the rule that answered.

**ADR 336: The GitHub App is the author of a write-back commit** (owner-tagged, 2026-11-07).

- Decisions that apply: 1 to 4.
- Quote: "The message has a `Co-authored-by` trailer that names the person who asked."
- Quote: "The move does not touch the files that the write-back changes."
- Effect: The GitHub adapter does this on main. The executor gives it the person.
- Conflict: none.

**ADR 299: Review requests and change orders** (decision 30, not owner-tagged; decision 29, owner-tagged).

- Quote: "The `job.review-watch` poll of ADR 100 decisions 12 and 15 ends."
- Effect: The webhook and one catch-up read at a start, after a maintenance and after a store failure record the merge and the close. The operation `job.review-watch` reads one time after the delivery and does not poll.
- Conflict: none.

**ADR 407: decision 5** (owner-tagged, 2026-12-05).

- Quote: "Without a runner, the feature is unavailable. The API says why: it names the feature, the unit or the namespace, and the missing runner."
- Effect: The start and the deliver phase check for a runner pool for jobs.
- Conflict: none.

**ADR 103: Job gates, actions and audit entries** (decisions 1 and 2, not owner-tagged).

- Current rule: this ADR, with ADR 110, 126, 128, 138, 141, 142, 146, 148, 190, 212, 213, 222, 224, 225, 227, 299, 384, 401.
- Quote: "**A policy decision at start.**"
- Quote: "**Gates in front of a phase, of two types.**"
- Effect: The gates of a job apply to a write-back job as they are.
- Conflict: none.

**ADR 110: The Catalog** (decision 5, not owner-tagged).

- Current rule: this ADR, with ADR 210, 218, 222, 225, 286, 305, 308, 407.
- Quote: "A submit through the API starts a write-back job that commits the file, as a review request or a direct push."
- Effect: A Self-service request gives its own delivery and its own file. The rules of the REST route for the delivery and the files do not apply to it.
- Conflict: none.

**ADR 125: Agent changes go through the job model** (decision 2, not owner-tagged).

- Current rule: this ADR, with ADR 128, 210, 299, 354.
- Quote: "| `approve-first` on write-back | write-back | review request | deliver |"
- Effect: The jobs API sets no agent today, so no agent starts a write-back. A change that lets an agent start one must take the delivery from the mode and not from the unit settings.
- Conflict: none.

**ADR 271: The Forge port** (the port and its conformance suite, not owner-tagged).

- Current rule: this ADR, with ADR 286, 299, 300, 303, 336, 374.
- Quote: "Every adapter implements every method."
- Effect: The port `Reviews` gets two methods, and the interface `Prover` of the adapter gets a conformance suite. Each method has conformance cases, and the GitHub adapter implements them.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does an API config edit commit through write-back or run on a runner? ADR 101 decisions 3, 4 and 5 answer it. The API edit starts a write-back job in the server that commits unit config through the Forge port and runs apply only.
- What happens when an edit names a file that does not exist at the base commit? ADR 101 decision 3 with the ADR 110 extension answers it. The deliver phase reads each file at the base commit, creates a missing editable file, and fails the job when a key changed after the base.
- Does write-back run plan or destroy jobs? ADR 101 decision 5 answers it. The server refuses the start of a write-back job with the operation plan, destroy or refresh with ErrUnsupported; only apply commits.
- Does the commit go to the branch head or open a review request? ADR 101 decision 3 answers it. By default the commit goes to the new branch `dustpan/<job ID>` and the server opens a review request (`job.DeliveryReviewRequest`: "It is the default."). The unit settings can name `direct-push`. The commit then goes to the branch of the code location, and a refusal by branch protection fails the job.
- Who can choose a direct push? A principal that can change the unit settings (`unit:manage`). The start request has no field for the delivery, so a principal with only `unit:write-back` cannot skip the review.
- Which forge errors retry and which fail the write-back job without retry? Decided in the spec. Retryable is transport errors, timeouts, 429 and 5xx with bounded retry; refused is each other 4xx, with no retry.
- What exact trailer and author does the write-back commit carry? ADR 101 decision 3 and ADR 336 decision 1 answer it. The line needs the email address of the person, and a commit makes it visible to each reader of the repository. The guide says so. The commit has the line `Dustpan-Job: <job ID>`. Its author is the identity of the connection, and a `Co-authored-by` line names the person. The line uses the no-reply address of the linked github.com account. The server stores no verified email address, so issue #5630 holds that second step. With no address the message gives the display name only.
- Is the feature available in a namespace with no runner pool? No. Owner decision Q43-3 of 5 Dec 2026, recorded as ADR 407 decision 5: "Each feature that needs the server to act on a unit needs a runner." The API says why. The deliver phase pushes to the forge, so the server acts. The refusal uses the code `runner.pool-required` (design.md, "Runner pool required"). Write-back still runs in the server (ADR 101 decision 3); the pool is a condition of the feature only.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
