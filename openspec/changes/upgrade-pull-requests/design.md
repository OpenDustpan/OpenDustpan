## Context

RFC 56 makes an upgrade offer a write-back job of an upgrade revision. It needs no new executor (`docs/rfc/0056-upgrade-pull-requests.md:96-99`). ADR 407 decisions 8 and 9 (on pull request #4747) accept RFC 56 decisions 1 to 11, with a review request as the default delivery.

Three parts exist on main: the revision model (`internal/selfservice`), the job model (`pkg/job`) and the forge port (`pkg/forge`). Three parts do not: the request store and routes (change `blueprints`), the write-back executor (change `write-back`) and the rollout call (open question 1).

Provider and module pin upgrades are out of scope (RFC 56, "Scope (owner, 27 October 2026)").

## Decisions

1. **The server, not the caller, names the review request.** The rollout service builds the branch, the title and the body. The write-back executor uses them as given. No API body carries them.
2. **A rollout forces the review request.** The rollout service sets `job.DeliveryReviewRequest` for each offer. It does not read `Home.Delivery` of the request (ADR 407 decision 8). The direct-push setting is open question 4.
3. **The replace rule reads the origin.** A rollout cancels an in-flight revision only when its origin is `rollout`, its state is `awaiting-merge`, and its version is lower. Each other in-flight revision gives the skip `in-flight`.
4. **A close is a refusal for that version.** The rollout service reads the last revision of each request. A `rejected` revision of origin `rollout` for version N gives the skip `declined`, unless `offerAgain` names the request.
5. **The limits run before any write.** The service counts the named requests (at most 100) and the open offers of the namespace (at most 500) first. A failure returns `selfservice.ErrLimit` and writes nothing.
6. **Merge and close come from the forge events.** The webhook, the catch-up read at start and "Plan again" record them (ADR 299 decision 30). The change adds no poll (ADR 299 decision 29).

## Structure

The bug class: a caller sets the branch, title or body of a review request, and so opens a review request that the server did not make, or writes outside `dustpan/`.

The structure that makes it impossible:

- `job.ReviewRequest` has unexported fields `branch`, `title` and `body`. Only `job.NewReviewRequest(branch, title, body string) (ReviewRequest, error)` makes a non-zero value. The constructor calls `forge.ValidateReviewRequest` rules and requires the prefix `dustpan/upgrade/`.
- The zero value means "the executor names the branch, as today" (`pkg/job/jobtest/writeback.go:33`).
- `internal/api/jobs` has no field for it in `startBody`, and the decoder refuses unknown fields (`internal/api/jobs/start.go:316`). So the REST API cannot send it.
- The job service refuses a non-zero value when the source is not `self-service`. This is a guard, not a structure, because `StartRequest` has many internal callers. It has a removal test.
- `selfservice.OriginRollout` is a new constant of the closed type `Origin`. The existing validation of `Origin` refuses each other string.

What remains for golangci-lint: nothing new. The `exhaustive` setting already covers a switch over `Origin`.

The rewrite of many call sites: `job.Spec{` literals are in 38 files and `job.StartRequest{` literals in 16 files (`rg -l 'job\.Spec\{' --type go | wc -l` gives 38; `rg -l 'job\.StartRequest\{' --type go | wc -l` gives 8, and 8 more in `pkg/job`). A struct-field preflight lands the field first, with the fillfield fixer (`go fix -fixtool`, with and without `-tags e2e`). This change then drops those files from its touches.

## Contract

### Go

```go
// pkg/job
type ReviewRequest struct{ /* branch, title, body: unexported */ }

func NewReviewRequest(branch, title, body string) (ReviewRequest, error) // ErrInvalid, forge.ErrTooLarge
func (r ReviewRequest) IsZero() bool
func (r ReviewRequest) Branch() string
func (r ReviewRequest) Title() string
func (r ReviewRequest) Body() string

// Spec and StartRequest each get:
//   ReviewRequest ReviewRequest
// The service returns ErrInvalid when ReviewRequest is not zero and Source is not SourceSelfService.
// It returns ErrInvalid when ReviewRequest is not zero and Delivery is not DeliveryReviewRequest.

// internal/selfservice
const OriginRollout Origin = "rollout"

type VersionFilter struct{ /* op ("eq" or "lt"), version: unexported */ }
func ParseVersionFilter(s string) (VersionFilter, error) // ErrInvalid

// ListFilter gets:
//   BlueprintVersion VersionFilter // zero value: no filter
```

The sentinels that the conformance suites require: `job.ErrInvalid` (`pkg/job/job.go`), `selfservice.ErrLimit` (`internal/selfservice/selfservice.go:42`), `selfservice.ErrInFlight` (`internal/selfservice/selfservice.go:55`).

### API

The request list (route of change `blueprints`) gets one query parameter:

- `GET /api/dustpan/v1/namespaces/{namespace}/self-service/requests?blueprintVersion=lt:4`
- Values: `N` or `lt:N`, with N from 1 to the highest version of the blueprint. Each other value gives 400 `request.invalid-query` (`internal/errcode/catalog_request.go:36`).
- Each item gets `home` (`"git"` or `"opendustpan"`) and `lastRevisionState` (a state of ADR 116 decision 2).
- Action: `self-service:read` on the namespace (`internal/selfservice/actions.go:211`). Paging and ETag as the list of change `blueprints`.

The rollout answer (the call is open question 1) gets, for each request:

```json
{"request": "req-...", "result": "offered", "revision": 3, "job": "job-...", "branch": "dustpan/upgrade/req-.../v4"}
{"request": "req-...", "result": "skipped", "reason": "in-flight", "revision": 2}
```

Skip reasons: `in-flight`, `declined`, `no-upgrade-path`, `pins-target-or-higher`, `absent`, `check-failed` (with `failures`). The body takes `offerAgain`: a list of request names, each also in `requests` or in the empty-list set.

Errors:

| Status | Code | When |
| --- | --- | --- |
| 403 | `access.denied` | No `blueprint:roll-out` on the blueprint. Audit entry with the outcome denied. |
| 422 | `self-service.rollout-limit` | More than 100 requests, or a 501st open offer. The message names the limit and the count. |
| 409 | `self-service.blueprint-stale` | The target version is retired or does not exist. |

### Stored schema

No new table. The request store of change `blueprints` stores the origin of a revision as text. It takes the value `rollout`. The open-offer count reads revisions of origin `rollout` in state `awaiting-merge` for a namespace. The change adds one index on (namespace, origin, state) to the revision table of that store, in the baseline schema of each dialect. No numbered migration.

### Review request text

- Branch: `dustpan/upgrade/<request ID>/v<N>`.
- Title: `Upgrade <blueprint> from version <v> to <N>`. CR and LF are removed. At most 256 bytes.
- Body: one line for each input that the migration set or dropped, `<input>: <old> -> <new>`, each value in a Markdown code span with backticks escaped. A link to the blueprint version. Then: "This change was offered by <principal> through a rollout. Merge it to accept the upgrade." Then: "Reason: <reason>". At most 64 KiB. A body above the limit lists the first inputs and the count of the rest.

## Risks

- The change depends on three changes that are not on main and on open question 1. The tasks keep U1 and U3 first, so they can land without the call.
- An offer to many repositories can hit the forge rate limit. The write-back queue paces the calls (ADR 100 decision 16).

## Quality attributes

- Predictable: the same rollout twice gives the same answer. The second call skips each request with `in-flight`.
- Scriptable: each skip has a fixed reason string. The list filter finds the remaining requests.
- Visible: each offer has a revision, a job and an audit entry with the principal and the reason.

## Threat model

| Threat | Layer | Defense | Test |
| --- | --- | --- | --- |
| A REST caller sets the branch or body of a review request | Boundary (HTTP) | The strict decoder refuses `reviewRequest` | `TestStartRefusesReviewRequestField` |
| An internal caller sets it with a source other than `self-service` | Service (`pkg/job`) | The start refuses it with `ErrInvalid` and an audit entry | `TestStartRefusesReviewRequestFromOtherSource` (removal test) |
| A branch outside `dustpan/upgrade/` | Type (`pkg/job`) | `NewReviewRequest` refuses it | `TestNewReviewRequestRefusesBranch` |
| A branch outside `dustpan/` at the forge | Adapter (`pkg/forge`) | `CloseReview` refuses a branch that is not a write-back branch (`pkg/forge/forge.go:357`) | existing `forgetest` case |
| A blueprint name or reason with Markdown or CR and LF | Contain (`selfservicesvc`) | Escape and remove CR and LF before the constructor | `TestOfferTextEscapes` |
| A rollout without the action | Authorize at use | The check of `blueprint:roll-out` on the blueprint in the service, with a denial entry | `TestRolloutRefusesWithoutAction` |
| A rollout cancels a revision of a consumer | Service | The replace rule reads origin `rollout` and state `awaiting-merge` | `TestRolloutNeverCancelsConsumerRevision` |
| Too many offers | Limit | The 100 and 500 checks run before any write | `TestRolloutLimitWritesNothing` |
| A forge that does not answer | Fail closed | The revision stays in its state, the job retries, and no state moves to `applied` | `TestOfferForgeDownKeepsState` |

A secret in the body is not a threat: no answer is secret (ADR 111 decision 3). The body still holds only answers and names.

## Failure modes

- The forge refuses the branch because it exists: `OpenReview` is idempotent for each branch (`pkg/forge/forge.go:335`). The job reuses the open review request.
- The server stops after the revision write and before the job start: the revision and the job start in one transaction, as a submit does.
- The cancel of an older offer fails with `job.ErrDelivered` (ADR 116 decision 10): the older offer was merged. The rollout skips the request with `in-flight`.
- A close arrives while the server is down: the catch-up read at start records it (ADR 299 decision 30).
