## Context

RFC 56 makes an upgrade offer a write-back job of an upgrade revision. It needs no new executor (`docs/rfc/0056-upgrade-pull-requests.md:96-99`). ADR 407 decisions 8 and 9 (on main) accept RFC 56 decisions 1 to 11, with a review request as the default delivery. Three owner answers of 2026-12-05 apply: UO-2 (the actions of a rollout), UO-4 (who can allow a direct push, which amends ADR 407 decision 8) and UO-5 (a runner pool is required).

Three parts exist on main: the revision model (`internal/selfservice`), the job model (`pkg/job`) and the forge port (`pkg/forge`). Three parts do not: the request store and routes (change `blueprints`), the write-back executor (change `write-back`) and the rollout call (open question 1).

Provider and module pin upgrades are out of scope (RFC 56, "Scope (owner, 27 October 2026)").

## Decisions

1. **The server, not the caller, names the review request.** The rollout service builds the branch, the title and the body. The write-back executor uses them as given. No API body carries them.
2. **A review request is the default.** The rollout service sets `job.DeliveryReviewRequest` for each offer. It uses `job.DeliveryDirectPush` only when the namespace setting `rolloutDirectPush` is `true` and `Home.Delivery` of the request is `direct-push` (owner, 2026-12-05; section "Direct push for offers"). Each other case is a review request.
3. **The replace rule reads the origin.** A rollout cancels an in-flight revision only when its origin is `rollout`, its state is `awaiting-merge`, and its version is lower. Each other in-flight revision gives the skip `in-flight`.
4. **A close is a refusal for that version.** The rollout service reads the last revision of each request. A `rejected` revision of origin `rollout` for version N gives the skip `declined`, unless `offerAgain` names the request.
5. **The limits run before any write.** The service counts the named requests (at most 100) and the open offers of the namespace (at most 500) first. A failure returns `selfservice.ErrLimit` and writes nothing.
6. **Merge and close come from the forge events.** The webhook, the catch-up read at start and "Plan again" record them (ADR 299 decision 30). The change adds no poll (ADR 299 decision 29).
7. **Two actions for each changed unit (owner, 2026-12-05).** A rollout needs `blueprint:roll-out` on the blueprint and `unit:edit-inputs` on each unit that it changes. The rollout service checks both at the point of use, for each unit, before it writes any revision. A missing action on any unit refuses the whole rollout with `identity.ErrDenied` (403 `access.denied`) and one audit entry with the outcome denied. It names the unit and the missing action. ADR 117 decision 2 is not amended: this rule adds `blueprint:roll-out` to its `unit:edit-inputs`.
8. **The order of the checks.** The boundary check of the input comes first. Then the authorization (decision 7). Then the runner pool (section "Runner pool required"). Then the limits (decision 5). Then the writes. A caller without an action gets the denial, never 409 or 422.

## Runner pool required (owner, 2026-12-05)

The owner answer UO-5 of 5 December 2026: "Upgrade offers need a runner pool." ADR 407 decision 5 (on main): "A feature that needs the server to act needs a runner (owner, 2026-12-05)." "Without a runner, the feature is unavailable. The API says why".

- **Check.** The rollout service reads the pools of the namespace with `runner.PoolStore.Pools` (`pkg/runner/store.go:50`). It keeps the pools with the purpose `runner.PurposeJobs` (`pkg/runner/coordinator.go:85`). When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of decision 7. A caller without an action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`upgrade-pull-requests`). If another change lands the sentinel and the code first, this change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **Effect.** A refused rollout stores no revision, starts no job and opens no review request. The audit entry of the rollout records the outcome refused with the code `runner.pool-required`.
- **Fail closed.** An error of the pool read refuses the rollout. It never counts as a pool.

## Direct push for offers (owner, 2026-12-05)

The owner answer UO-4 of 5 December 2026 amends ADR 407 decision 8. The ADR amendment lands in its own pull request.

- **Default.** Each offer is a review request. The NEW namespace setting `rolloutDirectPush` is `false` when no one set it. The read of the setting shows the effective value, also when no one set it.
- **Who.** Only a principal with `namespace:manage` on the namespace of the target unit can change the setting. The settings service checks the action at the point of use. A missing action gives `identity.ErrDenied` (403 `access.denied`) and an audit entry with the outcome denied.
- **Fresh authentication.** The change also needs a fresh authentication of the session, within the window `freshAuthSeconds` (ADR 227). The service checks it with `sessionauth.Fresh` (`internal/sessionauth/sessionauth.go:313`) on the sign-in of the request (`sessionauth.SignInFrom`). A request with an access token has no sign-in, so it never passes. A stale step gives the NEW sentinel `selfservice.ErrAuthStale` (403 `mfa.fresh-step-required`, `internal/errcode/catalog_mfa.go:15`) and an audit entry with the outcome denied.
- **Record.** Each change of the setting writes an audit entry with the principal, the old value, the new value and the reason. The read of the setting names the principal and the time of the last change.
- **Effect.** With `rolloutDirectPush` set to `true`, an offer to a request whose `Home.Delivery` is `direct-push` commits to the target branch. Each other offer stays a review request. The rollout service reads the setting at the time of the offer, in the transaction of the revision write.
- **Fail closed.** An error of the setting read, or an unknown stored value, gives a review request. It never gives a direct push.
- **No review request text.** A direct-push offer has a zero `job.ReviewRequest`. The replace rule and the `declined` rule read review requests only, so they do not apply to it. The `in-flight` rule applies while its job runs.

## Structure

The bug class: a caller sets the branch, title or body of a review request, and so opens a review request that the server did not make, or writes outside `dustpan/`.

The structure that makes it impossible:

- `job.ReviewRequest` has unexported fields `branch`, `title` and `body`. Only `job.NewReviewRequest(branch, title, body string) (ReviewRequest, error)` makes a non-zero value. The constructor calls `forge.ValidateReviewRequest` rules and requires the prefix `dustpan/upgrade/`.
- The zero value means "the executor names the branch, as today" (`pkg/job/jobtest/writeback.go:33`).
- `internal/api/jobs` has no field for it in `startBody`, and the decoder refuses unknown fields (`internal/api/jobs/start.go:316`). So the REST API cannot send it.
- The job service refuses a non-zero value when the source is not `self-service`. This is a guard, not a structure, because `StartRequest` has many internal callers. It has a removal test.
- `selfservice.OriginRollout` is a new constant of the closed type `Origin`. The existing validation of `Origin` refuses each other string.
- The setting `rolloutDirectPush` has one write path: `selfservicesvc.Settings.SetRolloutDirectPush`. It takes the principal from the context, never from the body. Its checks of `namespace:manage` and of the fresh authentication are guards, each with a removal test.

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

var ErrAuthStale = errors.New("the change needs a fresh authentication") // NEW

// NamespaceSettings is the Self-service setting of one namespace. NEW.
type NamespaceSettings struct {
	NamespaceID       namespace.ID // stable ID, never the name
	RolloutDirectPush bool         // default false
	UpdatedBy         string       // principal ID, empty when no one set it
	UpdatedAt         time.Time
}

// pkg/runner
var ErrPoolRequired = errors.New("the feature needs a runner pool") // NEW, or reused if another change lands it first
```

The sentinels that the conformance suites require: `job.ErrInvalid` (`pkg/job/job.go`), `selfservice.ErrLimit` (`internal/selfservice/selfservice.go:42`), `selfservice.ErrInFlight` (`internal/selfservice/selfservice.go:55`), `runner.ErrPoolRequired` (NEW) and `selfservice.ErrAuthStale` (NEW).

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

An `offered` item also gets `delivery` (`review-request` or `direct-push`). A direct-push item has no `branch`.

The NEW Self-service setting of a namespace:

- `GET /api/dustpan/v1/self-service/settings/{namespace}`: `{"rolloutDirectPush": false, "updatedBy": null, "updatedAt": null}`. Action: `self-service:read` on the namespace.
- `PUT /api/dustpan/v1/self-service/settings/{namespace}` with `{"rolloutDirectPush": true, "reason": "..."}`. Action: `namespace:manage` on the namespace, and a fresh authentication. The strict decoder refuses each other field. The reason is 1 to 512 bytes, with no CR or LF.

Errors:

| Status | Code | When |
| --- | --- | --- |
| 403 | `access.denied` | No `blueprint:roll-out` on the blueprint, or no `unit:edit-inputs` on one changed unit. Audit entry with the outcome denied. No revision. |
| 409 | `runner.pool-required` | The namespace has no runner pool with the purpose `jobs`. errorArgs `purpose` (`jobs`) and `feature` (`upgrade-pull-requests`). Audit entry with the outcome refused. No revision. |
| 422 | `self-service.rollout-limit` | More than 100 requests, or a 501st open offer. The message names the limit and the count. |
| 409 | `self-service.blueprint-stale` | The target version is retired or does not exist. |

The setting route:

| Status | Code | When |
| --- | --- | --- |
| 400 | `request.body-invalid` | An unknown field, a missing reason, or a reason with CR or LF. |
| 403 | `access.denied` | No `namespace:manage` on the namespace. Audit entry with the outcome denied. |
| 403 | `mfa.fresh-step-required` | No fresh authentication in the window, or an access token. Audit entry with the outcome denied. |

### Stored schema

One NEW table `selfservice_namespace_settings` (namespace ID, `rollout_direct_push`, updated by, updated at), in the baseline schema of each dialect. It keys on the namespace ID, never the name. No row means the default `false`. The request store of change `blueprints` stores the origin of a revision as text. It takes the value `rollout`. The open-offer count reads revisions of origin `rollout` in state `awaiting-merge` for a namespace. The change adds one index on (namespace, origin, state) to the revision table of that store, in the baseline schema of each dialect. No numbered migration.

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
| A rollout with `unit:edit-inputs` on each unit but no `blueprint:roll-out` | Authorize at use | Both actions are required; one is not enough | `TestRolloutNeedsBothActions` (row "unit action only") |
| A rollout with `blueprint:roll-out` but no `unit:edit-inputs` | Authorize at use | Both actions are required; one is not enough | `TestRolloutNeedsBothActions` (row "blueprint action only", removal test) |
| A rollout of many units where one unit lacks `unit:edit-inputs` | Authorize at use, for each unit | The check runs for each unit before any write; the rollout is refused and stores nothing | `TestRolloutNeedsBothActions` (row "one unit of many"), `TestRolloutUnitDenialAudited` |
| A rollout in a namespace with no runner pool for jobs | Fail closed | `runner.ErrPoolRequired` after the authorization check; no revision, no job | `TestRolloutWithoutRunnerPoolStoresNothing` (removal test) |
| A pool read that fails | Fail closed | The error refuses the rollout | `TestRolloutPoolReadErrorRefuses` |
| An allow of a direct push without `namespace:manage` | Authorize at use | The settings service checks the action, with a denial entry | `TestSetRolloutDirectPushNeedsManage` (removal test), `TestSetRolloutDirectPushDenialAudited` |
| An allow of a direct push without a fresh authentication, or with an access token | Fresh authentication | `sessionauth.Fresh` on the sign-in of the request; `ErrAuthStale` and a denial entry | `TestSetRolloutDirectPushNeedsFreshAuth` (removal test) |
| An offer to a request that names `direct-push` while the setting is `false` | Service | The rollout service uses a review request | `TestOfferDirectPushNotAllowedOpensReview` |
| An unknown stored value or a read error of the setting | Fail closed | A review request | `TestOfferSettingReadErrorOpensReview` |
| A rollout cancels a revision of a consumer | Service | The replace rule reads origin `rollout` and state `awaiting-merge` | `TestRolloutNeverCancelsConsumerRevision` |
| Too many offers | Limit | The 100 and 500 checks run before any write | `TestRolloutLimitWritesNothing` |
| A forge that does not answer | Fail closed | The revision stays in its state, the job retries, and no state moves to `applied` | `TestOfferForgeDownKeepsState` |

A secret in the body is not a threat: no answer is secret (ADR 111 decision 3). The body still holds only answers and names.

## Failure modes

- The forge refuses the branch because it exists: `OpenReview` is idempotent for each branch (`pkg/forge/forge.go:335`). The job reuses the open review request.
- The server stops after the revision write and before the job start: the revision and the job start in one transaction, as a submit does.
- The cancel of an older offer fails with `job.ErrDelivered` (ADR 116 decision 10): the older offer was merged. The rollout skips the request with `in-flight`.
- A close arrives while the server is down: the catch-up read at start records it (ADR 299 decision 30).
