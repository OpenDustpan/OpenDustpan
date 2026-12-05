---
version: 3
---

Roadmap: `docs/roadmap.md:388` (Upgrade pull requests). RFC 56 sets the scope of this change. The roadmap text of step 6 still names provider and module pins. That text is out of date, and a separate pull request fixes it.

## Why

**Persona: Namespace administrator** (the platform team that owns a blueprint). The administrator publishes version N of a blueprint. Many Self-service requests in the home `git` still pin an older version. Today each consumer team must find the new version and edit its request file by hand.

**Second persona: Developer** (the consumer team). The Developer owns the repository of a request. The Developer reviews the upgrade offer in the forge, and merges it or closes it. The merge is the consent (RFC 56 decision 3, ADR 407 decision 8).

This change builds the **upgrade offer** of RFC 56: a review request that a rollout opens for a request in the home `git`. It changes the blueprint version and the migrated answers in `request.json`.

The user path this change must make work:

1. **API.** The administrator lists the requests that pin a lower version: `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests?blueprint={blueprint}&blueprintVersion=lt:4`. Each item shows its home and the state of its last revision.
2. **API.** The administrator starts a rollout of version 4 for those requests, with a reason. The call needs `blueprint:roll-out` on the blueprint (RFC 56 decision 1). The path and the body of the call are open question 1.
3. **Server.** For each request in the home `git`, the server stores one upgrade revision with the origin `rollout`. The revision starts a write-back job that opens one review request on branch `dustpan/upgrade/<request ID>/v4`.
4. **Forge.** The Developer reads the title "Upgrade <blueprint> from version 3 to 4", the list of migrated inputs, and the diff of `request.json`. The Developer merges it. The team's CI renders and applies it, as for each request in git.
5. **API.** The administrator reads the rollout answer: each request is `offered` or skipped, with a reason (`in-flight`, `declined`, `no-upgrade-path`, or a failure of the submit checks).
6. **Docs page.** Both personas follow `docs/guides/upgrade-offers-in-git.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The rollout names more than 100 requests | 422 self-service.rollout-limit: the rollout names 101 requests. The limit is 100. Name fewer requests in each call. | `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests?blueprint={blueprint}&blueprintVersion=lt:{N}&limit=100` |
| The namespace has 500 open offers | 422 self-service.rollout-limit: the namespace has 500 open upgrade offers. The limit is 500. Wait for teams to merge or close offers. | `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests?blueprintVersion=lt:{N}` |
| The principal has no `blueprint:roll-out` | 403 access.denied: the action blueprint:roll-out on the blueprint is missing. Ask a namespace administrator for the grant. | `GET /api/dustpan/v1/me/grants` |
| A request has a revision in flight | Skipped with reason `in-flight`. The answer names the revision. Wait for the revision to end, then roll out again. | `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests/{request}` |
| The team closed an earlier offer of this version | Skipped with reason `declined`. Name the request in `offerAgain` to offer it again. | The rollout call with `"offerAgain": ["<request>"]` |
| The answers cannot move to version N | Skipped with reason `no-upgrade-path` and each failure of the submit checks. Ask the team to submit an update. | `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests/{request}` |
| The forge does not answer | The revision stays in its state. The job retries on the write-back queue. The job record gives the error class. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |
| A job start through the REST API sends `reviewRequest` | 400 request.body-invalid: send one JSON object with a known field set. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` |

Evidence for the claims above (proof against main):

- RFC 56 limits the scope to blueprint versions. Proof: `docs/rfc/0056-upgrade-pull-requests.md:26-33`: "Upgrades of providers and modules in the code of a team, batch upgrade tooling with recipes for code changes, and server-driven upgrade waves are later work (issue 2037)."
- The offer is a Self-service feature and a write-back job. Proof: `docs/rfc/0056-upgrade-pull-requests.md:96-99`: "It needs no new executor: it is a write-back job of an upgrade revision."
- A revision has only two origins. Proof: `internal/selfservice/selfservice.go:252-261`: `OriginAPI = "api"` and `OriginGit = "git"`.
- No rollout code exists. Proof: `rg -n 'roll-out|rollouts|OriginRollout' --type go internal pkg` gives no match.
- The request list has no version filter. Proof: `internal/selfservice/request.go:184-195`: `ListFilter` has `Namespace`, `Blueprint`, `UnitID`, `States`, `After` and `Limit` only.
- A revision stores its blueprint version. Proof: `internal/selfservice/request.go:107`: `BlueprintVersion int`.
- A job spec has no review request field. Proof: `pkg/job/job.go:329-331`: `Edits []FileEdit` and `Delivery Delivery` only. `pkg/job/store.go:418-420`: the same two fields in `StartRequest`.
- The REST start refuses an unknown field. Proof: `internal/api/jobs/start.go:316`: `dec.DisallowUnknownFields()`.
- The REST start sets no edits and no delivery. Proof: `internal/api/jobs/start.go:372-374`: `Edits: nil, Delivery: ""` and `Source: job.SourceAPI`.
- The forge port opens and closes review requests on `dustpan/` branches only. Proof: `pkg/forge/forge.go:335` (`OpenReview`), `:357` (`CloseReview`), `:1156` (`WriteBackBranchPrefix = "dustpan/"`), `:1167` (`ValidateReviewRequest`).
- The forge limits a title to 256 bytes and a body to 64 KiB. Proof: `pkg/forge/forge.go:1147` and `:1150`.
- A cancel exists in the job service. Proof: `pkg/job/service_cancel.go:34`.
- No glossary entry "Upgrade offer". Proof: `rg -n 'Upgrade offer' GLOSSARY.md` gives no match.

## What Changes

- NEW type `job.ReviewRequest` (branch, title, body) with a constructor that checks it. A new field of that type on `job.Spec` and `job.StartRequest`. Only a start with the source `self-service` can set it. The REST start can never set it.
- NEW origin `rollout` for a Self-service revision (`selfservice.OriginRollout`).
- NEW offer step in the rollout service for requests in the home `git`: forced review-request delivery, the fixed branch, title and body, the `in-flight` and `declined` skips, `offerAgain`, the replace rule and the 500 open-offer limit.
- NEW filter `blueprintVersion` (`lt:N` and `N`) on `selfservice.ListFilter` and on the request list route. Each list item shows its home and the state of its last revision.
- NEW docs page `docs/guides/upgrade-offers-in-git.md`, a glossary entry "Upgrade offer", and e2e steps 1 to 5 of RFC 56.

Out of scope:

- Upgrades of provider and module pins in the code of a team. RFC 56 makes them later work (issue 2037). A team uses Renovate or Dependabot for them today.
- Change orders for requests in the home `opendustpan` (RFC 111, owner decision D7).
- Server-driven upgrade waves and batch upgrade tooling (RFC 56 scope).
- The console count for each version on the blueprint page. It ships in the console repository after the API.
- A direct-push setting for offers (open question 4). This change ships the default only: a review request.

Depends on:

- ADR 407 on main (open pull request #4747). It accepts RFC 56 decisions 1 to 11.
- `blueprints`: the request store, submit and the request list route.
- `write-back`: the write-back job and its deliver phase.
- A change for the rollout call of RFC 111 (it does not exist yet; open question 1).

## Usability

Where the path still costs the person time or surprises them:

- The administrator needs two calls: the list, then the rollout. The docs page shows both, with the filter `lt:N`.
- A skip reason names the request and the one call that helps. The answer lists each skip, so a script can act on it.
- The Developer sees a review request that a person did not write. Its body names the principal and the reason of the rollout, and says that the merge accepts the upgrade.
- A closed offer is a refusal. The docs page says how `offerAgain` makes a new offer.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Revision origins `api` and `git` (`internal/selfservice/selfservice.go:252-261`, `type Origin`).
- Revision states `awaiting-merge` and `rejected` (`internal/selfservice/state.go:32`, `:42`).
- One revision in flight (`internal/selfservice/selfservice.go:55`, `ErrInFlight`).
- The limit error (`internal/selfservice/selfservice.go:42`, `ErrLimit`).
- The home delivery and its default `review-request` (`internal/selfservice/document.go:49-57`, `Home.Delivery`).
- The list port (`internal/selfservice/ports.go:53`, `ListRequests`) and the cancel port (`internal/selfservice/ports.go:329`, `Cancel`).
- The actions `blueprint:publish`, `self-service:request`, `unit:edit-inputs`, `self-service:read` (`internal/selfservice/actions.go:23`, `:31`, `:36`, `:44`).
- The blueprint routes under `/api/dustpan/v1/self-service/blueprints/{namespace}/` (`internal/api/selfservice/selfservice.go:31-35`). No request route and no rollout route.
- The job delivery kinds (`pkg/job/job.go:281`, `:284`) and the job source `self-service` (`pkg/job/source.go:19`).
- The forge review calls (`pkg/forge/forge.go:335`, `:346`, `:357`, `:365`).
- The fake git host of the e2e suite (`e2e/githost.go`, `e2e/githubfake/`).

## ADR check

Each quote is copied from the file in `docs/adr/` on main, or from the branch of pull request #4747 for ADR 407.

- **ADR 407** (accepted 2026-12-05, on pull request #4747, not yet on main). Owner-tagged.
  - Decision 8: "A `rollout` upgrade is a review request by default (owner, 2026-12-05)." "The delivery of an upgrade offer is configurable." "The default is a review request." "Only the team that owns the target repository can allow a direct push for that repository." "This changes ADR 110 decision 5 for the origin `rollout` only."
  - Decision 9: "Decisions 1 to 11 of the "Proposal (2026-10-30)" of RFC 56 apply, with decision 3 as decision 8 of this ADR changes it".
  - Decision 5: "each feature that needs the server to act on a unit needs a runner." See open question 5.
  - Changed by: none. Current rule: this ADR. This change follows decisions 8 and 9. It does not build the direct-push setting (open question 4).
- **ADR 110** (records owner decisions of 17 October 2026). Decision 5: a submit in git "starts a write-back job that commits the file, as a review request or a direct push". Changed by: ADR 210, 218, 222, 225, 286, 305, 308, and ADR 407 decision 8 on #4747. Current rule (INDEX): "this ADR, with ADR 210, 218, 222, 225, 286, 305, 308". This change forces a review request for the origin `rollout` only, as ADR 407 decision 8 says.
- **ADR 111** (accepted 2026-10-17). Decision 3: "An answer is plain JSON ... never a secret." Decision 8: the write-back commits the bytes of `catalog.Document.Encode`. Current rule: with ADR 213, 286, 305. The body of an offer lists old and new values. This is safe only because no answer is secret.
- **ADR 116** (accepted 2026-10-17). Decision 3: one revision in flight (`catalog.ErrInFlight`). Decision 10: a cancel goes through `job.Service.Cancel`. Decision 13: the deadlines. Current rule: with ADR 222, 225, 286, 299. This change reuses each one.
- **ADR 117** (accepted 2026-10-17). Decision 2: "`unit:edit-inputs` | unit | Submit an update of the request of the unit, also an upgrade of its blueprint version." Changed by: ADR 210, 213, 222, 230, 286. Current rule: with ADR 210, 213, 222, 230, 286. The RFC 111 amendment for the origin `rollout` is not accepted. See open question 2.
- **ADR 286** decision 1 (owner): Catalog becomes Self-service. The change uses `internal/selfservice` and the error prefix `self-service.`.
- **ADR 299** (owner, 31 October and 1 November 2026). Decision 29: "No polling (owner)". Decision 30: "The webhook, the catch-up read at start and "Plan again" record the merge and the close of a write-back review request." This change reads merge and close only through these paths.
- **ADR 360** (owner, 18 October 2026). Decision 1 gives three paths to a new version. Its "Not decided" list names "The upgrade of providers and modules" and the form of migrations. See open question 3.

No conflict with an owner-tagged decision. The direct-push setting and the runner gate stay open questions.

## Open questions

1. **The rollout call does not exist and RFC 111 is not accepted.** RFC 56 decision 1 starts an offer "through the rollout call of RFC 111". RFC 111 is "discussing" (owner decision D7). Its path `/api/dustpan/v1/namespaces/{namespace}/blueprints/{blueprint}/rollouts` also differs from the blueprint routes on main (`/api/dustpan/v1/self-service/blueprints/{namespace}/...`).
   - Option A: wait for an accepted RFC 111 and its change. Cost: this change waits for D7.
   - Option B: define the rollout call for the home `git` only, in the shape of RFC 111, with the route under the Self-service prefix. RFC 111 says the offers in git "stay" if the owner refuses option 2. Cost: a later change adds the home `opendustpan` to the same call.
   - Option C: split U1 and U3 (the review request field and the filter) into a first change now. Offers wait for the call. Cost: two changes.
   - Recommendation: option C now, then option B. Who decides: the PM, as a scope decision. The route prefix follows ADR 210 and needs no owner.
2. **The action of an offer revision (security).** ADR 117 decision 2 requires `unit:edit-inputs` on the unit for an upgrade of the blueprint version. RFC 111 proposes that a revision of the origin `rollout` needs `blueprint:roll-out` and no unit action. That amendment is not accepted.
   - Option A: `blueprint:roll-out` on the blueprint only. Cost: amends ADR 117; the platform team edits files of other teams without a unit grant. The forge merge stays the consent.
   - Option B: `blueprint:roll-out` and `unit:edit-inputs` on each unit. Cost: the platform team needs a grant on each unit, and a rollout skips units without one.
   - Recommendation: none from the author. Who decides: the owner, because it is a security decision that amends ADR 117.
3. **The upgrade path of the answers.** RFC 111 question 2 (declared migrations in Expr) is not accepted. ADR 360 leaves the form of migrations open.
   - Option A: map the answers by name (ADR 360 path 1). Offer only when the result passes the submit checks. Else skip with `no-upgrade-path` and each failure.
   - Option B: wait for declared migrations.
   - Recommendation: option A now. A later change adds migrations behind the same skip reason. Who decides: the PM, provisional, because it follows an accepted ADR.
4. **Who can allow a direct push (security).** ADR 407 decision 8 says only the team that owns the target repository can allow it. ADR 407 leaves open how the server knows that team. ADR 408 decision 4 gives the ownership of units and groups.
   - Option A: ship the default only. The server refuses `direct-push` for the origin `rollout` until a later change. Cost: no direct push for teams that want it.
   - Option B: map the repository to the owner of its units (ADR 408). Cost: a security decision on a mapping that the ADRs do not give.
   - Recommendation: option A. Who decides: the owner, for the mapping. Option A follows the words of ADR 407 decision 8.
5. **Does the runner gate of ADR 407 decision 5 apply to an offer?** The server does not apply an offer: the team's CI applies it after the merge (RFC 56 decision 9). ADR 407 "Open conflicts" asks whether that CI path counts as a runner.
   - Option A: the gate does not apply. An offer is a write-back commit, and the server runs no plan.
   - Option B: the gate applies. A rollout skips a request whose unit has no runner.
   - Recommendation: option A. Who decides: the owner, because ADR 407 leaves the CI question to the owner.

Questions considered and answered:

- Does the server offer an upgrade on its own, for example at a publish? No. RFC 56 decision 1, accepted by ADR 407 decision 9.
- How does the server learn of a merge or a close? Through the webhook, the catch-up read at start and "Plan again" (ADR 299 decision 30). No polling (ADR 299 decision 29).
- Does a rollout cancel a revision that a consumer submitted? No. RFC 56 decision 7.
- Is the body safe to show old and new values? Yes. No answer is secret (ADR 111 decision 3). The body escapes Markdown (RFC 56 security test 2).
- Is this a feature of the registry? No. It is a Self-service feature (RFC 56 "Open questions").
