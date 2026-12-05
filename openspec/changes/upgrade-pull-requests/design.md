## Context

RFC 56 makes an upgrade offer a write-back job of an upgrade revision. It needs no new executor (`docs/rfc/0056-upgrade-pull-requests.md:96-99`). ADR 407 decisions 8 and 9 (on main) accept RFC 56 decisions 1 to 11, with a review request as the default delivery. Three owner answers of 2026-12-05 apply: UO-2 (the actions of a rollout), UO-4 (who can allow a direct push, which amends ADR 407 decision 8) and UO-5 (a runner pool is required).

Three parts exist on main: the revision model (`internal/selfservice`), the job model (`pkg/job`) and the forge port (`pkg/forge`). Three parts do not: the request store and routes (change `blueprints`), the write-back executor (change `write-back`) and the rollout call (open question 1).

Provider and module pin upgrades are out of scope (RFC 56, "Scope (owner, 27 October 2026)").

## Decisions

1. **The server, not the caller, names the review request.** The rollout service builds the branch, the title and the body. The write-back executor uses them as given. No API body carries them.
2. **A review request is the default.** The rollout service sets `job.DeliveryReviewRequest` for each offer. It uses `job.DeliveryDirectPush` only when the namespace setting `rolloutDirectPush` is `true`, `Home.Delivery` of the request is `direct-push`, and the blueprint version allows `direct-push` (owner, 2026-12-05; section "Direct push for offers"). Each other case is a review request. Four layers enforce this. Each layer has its own scope, and the section "Direct push for offers" says what each layer stops.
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
- **Fresh authentication, always.** The change also needs a fresh authentication of the session, within the window `freshAuthSeconds` (ADR 227). The owner answer means always: the installation setting `freshAuthEnabled` cannot turn the check off. The check follows `freshAlways` and `requireAlwaysFresh` (`internal/api/server/freshness.go:331`, `:354`). The settings service builds its guard with `freshstep.NewGuard` (`pkg/freshstep/freshstep.go:77`) and a `freshstep.PolicyFunc` that always returns `true` (`pkg/freshstep/freshstep.go:25`). The check of the guard runs `sessionauth.Fresh` (`internal/sessionauth/sessionauth.go:313`) on `sessionauth.SignInFrom` (`internal/sessionauth/sessionauth.go:302`). A request with an access token has no sign-in, so it never passes. The site goes into `freshCallSites` (`pkg/freshstep/freshstep_test.go:47`), in the group "The proof of a person". A stale step returns the existing sentinel `setting.ErrFreshStepRequired` (`pkg/setting/setting.go:109`). The handler maps it to 403 `mfa.fresh-step-required` (`internal/errcode/catalog_mfa.go:15`). The refusal writes the entry that `freshAlways` writes: the action, the object and the outcome `failure` (`internal/api/server/freshness.go:338-340`). The change adds no new sentinel.
- **Record.** Each change of the setting writes an audit entry with the principal, the old value, the new value and the reason. The read of the setting names the principal and the time of the last change.
- **Effect.** With `rolloutDirectPush` set to `true`, an offer to a request whose `Home.Delivery` is `direct-push` commits to the target branch. Each other offer stays a review request. The rollout service reads the setting at the time of the offer. The store reads it again in the transaction of the revision write (layer 1).
- **Blueprint version.** When `Git.Deliveries` of version N (`internal/selfservice/blueprint.go:204`) is not empty and does not hold `direct-push`, the offer is a review request. Example: `deliveries: ["review-request"]`.
- **No delivery in the body.** The rollout body has no `delivery` field. The strict decoder (`textbody.Decode`, `internal/textbody/decode.go:160`) refuses it with 400 `request.body-invalid`. Only the server picks the delivery.
- **Home stays.** A rollout never changes `home` of the request. The offer reads `Home.Delivery`; it never writes it.
- **Record.** The audit entry and the answer item of a direct-push offer name the setting value, the principal that set it, the time of that change, and the direct-push home (connection, repository and ref).
- **Fail closed.** An error of the setting read in the rollout service, or an unknown stored value, gives a review request. An error of the read in the transaction of the store fails the offer (layer 1). So the result is a review request, or the offer fails. It is never a direct push. The store conformance suite runs both cases on SQLite and PostgreSQL.
- **No review request text.** A direct-push offer has a zero `job.ReviewRequest`. The replace rule and the `declined` rule read review requests only, so they do not apply to it. The `in-flight` rule applies while its job runs.

The four layers of a direct push. Each layer does its check without help from the other layers (ADR 250). The scope of each layer is different, so each item says what the layer stops:

1. **Store.** `selfservice.Store.Submit` (`internal/selfservice/ports.go:47`) of a revision of origin `rollout` with `Revision.Delivery` `direct-push` reads `selfservice_namespace_settings` in the same transaction. It refuses with `selfservice.ErrInvalid` and writes nothing, unless the stored value is `true`. The refusal wraps the sentinel with text that names the setting: `fmt.Errorf("direct push not allowed: rolloutDirectPush is false: %w", selfservice.ErrInvalid)`. The store also refuses such a revision when `Request.Home.Delivery` is not `direct-push`: `fmt.Errorf("direct push not allowed: home delivery is not direct-push: %w", selfservice.ErrInvalid)`. A read error in the transaction fails the submit, and nothing is written. After the transaction rolls back, the rollout service writes an audit entry for the failed offer, with the refusal text as the reason. The store also refuses a revision of origin `rollout` that changes `Request.Home`, and a non-empty `Revision.Delivery` on a revision of another origin. Each adapter runs the conformance rows; each guard has a removal test. Stops: each direct-push revision of origin `rollout` that the setting or the home does not allow, also when a caller skips the rollout service.
2. **Job service.** `selfservice.StartRequestFor` (`internal/selfservice/request.go:235`) carries the origin into the job start as `job.StartRequest.Origin` `job.OriginRollout`. For that origin it takes the delivery from `Revision.Delivery`, never from `Home.Delivery` (`internal/selfservice/request.go:284`). An empty `Revision.Delivery` on a revision of origin `rollout` gives `job.DeliveryReviewRequest`, never `Home.Delivery`. The job start (`checkRequest`, `pkg/job/service_start.go:49`) refuses a start of origin `rollout` with delivery `direct-push` unless `StartRequest.DirectPush` holds a non-zero `job.DirectPushGrant` for the namespace of the unit. A grant has unexported fields. Only `job.NewDirectPushGrant` makes one. A forbidigo rule in `.golangci.yml` allows that call only in `internal/selfservicesvc/settings.go` (the settings read) and in the test files of `pkg/job` (section "Structure"). A refusal returns `job.ErrInvalid` and writes the refusal entry (`refusedEntry`, `pkg/job/service_start.go:404`) with the outcome denied. The guard has a removal test. Stops: a job start of origin `rollout` with `direct-push` and no grant for the namespace of the unit. It applies only to origin `rollout`. A start of another origin keeps the rules that it has on main.
3. **Executor.** For a job of source `self-service`, the write-back executor of change `write-back` uses `job.Spec.Delivery` as given. It never reads the unit setting `writeBack.delivery` (`pkg/unitsettings/unitsettings.go:134`, `pkg/unitsettings/effective.go:99`). The forge consumer that the unit settings service picks from that setting (`internal/unitsettingssvc/unitsettingssvc.go:517`) does not change the delivery of such a job. Example: unit `writeBack.delivery` `direct-push`, `rolloutDirectPush` `false`, home `review-request`: the job opens a review request. Stops: the path where the unit setting turns a self-service job into a direct push. It closes that path only. It does not read the namespace setting.
4. **Rollout service.** `internal/selfservicesvc/offers.go` picks `direct-push` only under the rule of decision 2, and fails closed on a read error. Stops: a direct-push offer at its source. It does not stop a revision or a job start that another caller makes.

## Structure

The bug class: a caller sets the branch, title or body of a review request, and so opens a review request that the server did not make, or writes outside `dustpan/`.

The structure that makes it impossible:

- `job.ReviewRequest` has unexported fields `branch`, `title` and `body`. Only `job.NewReviewRequest(branch, title, body string) (ReviewRequest, error)` makes a non-zero value. The constructor calls `forge.ValidateReviewRequest` rules and requires the prefix `dustpan/upgrade/`.
- The zero value means "the executor names the branch, as today" (`pkg/job/jobtest/writeback.go:33`).
- `internal/api/jobs` has no field for it in `startBody`, and the decoder refuses unknown fields (`internal/api/jobs/start.go:316`). So the REST API cannot send it.
- The job service refuses a non-zero value when the source is not `self-service`. This is a guard, not a structure, because `StartRequest` has many internal callers. It has a removal test.
- `selfservice.OriginRollout` is a new constant of the closed type `Origin`. The existing validation of `Origin` refuses each other string.
- The setting `rolloutDirectPush` has one write path: `selfservicesvc.Settings.SetRolloutDirectPush`. It takes the principal from the context, never from the body. Its checks of `namespace:manage` and of the fresh authentication are guards, each with a removal test.
- `job.DirectPushGrant` has unexported fields. Visibility cannot limit who calls `job.NewDirectPushGrant`, so a forbidigo rule does (CLAUDE.md, "Prefer unexported fields with a constructor"). The rule uses `analyze-types: true` (`.golangci.yml:554`), as the rules for `net/url` do (`.golangci.yml:542-543`): `pattern: ^job\.NewDirectPushGrant$` and `pkg: ^opendustpan\.org/opendustpan/pkg/job$`. One `path` exclusion, as in `.golangci.yml:774-777`, allows the call in `internal/selfservicesvc/settings.go` and in the test files of `pkg/job`: `path: ^(internal/selfservicesvc/settings\.go|pkg/job/[^/]+_test\.go)$`, with `text: NewDirectPushGrant`. It is `path`, not `path-except`: a `path-except` exclusion drops the findings outside the listed files, so it keeps only the findings in the allowed files. The pattern `^job\.NewDirectPushGrant$` also matches an unqualified call inside `pkg/job`, because `analyze-types` matches the call by its package. The declaration of the constructor gives no finding, so `pkg/job/direct_push_grant.go` is not in the list. Each other file of `pkg/job` that calls the constructor gives a finding. A scratch probe with golangci-lint v2.15.0 (the version in `Makefile:3`) showed each of these results. Task 2.13 shows them again on the real code.

What remains for golangci-lint: one forbidigo rule for `job.NewDirectPushGrant`. The `exhaustive` setting already covers a switch over `Origin`.

The rewrite of many call sites: `job.Spec{` literals are in 38 files and `job.StartRequest{` literals in 16 files (`rg -l 'job\.Spec\{' --type go | wc -l` gives 38; `rg -l 'job\.StartRequest\{' --type go | wc -l` gives 8, and 8 more in `pkg/job`). A struct-field preflight lands the fields first (`ReviewRequest` in both; `Origin` and `DirectPush` in `StartRequest`), with the fillfield fixer (`go fix -fixtool`, with and without `-tags e2e`). This change then drops those files from its touches.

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

// Origin is the origin of a start. Closed type. NEW.
type Origin string
const OriginRollout Origin = "rollout" // empty: no origin

// DirectPushGrant is the proof that the setting rolloutDirectPush was true
// at the settings read. Unexported fields: namespace, setBy, setAt. NEW.
type DirectPushGrant struct{ /* unexported */ }
func NewDirectPushGrant(ns namespace.ID, setBy string, setAt time.Time) (DirectPushGrant, error) // ErrInvalid; forbidigo: selfservicesvc/settings.go and pkg/job tests only
func (g DirectPushGrant) IsZero() bool

// StartRequest gets:
//   Origin     Origin
//   DirectPush DirectPushGrant
// The service returns ErrInvalid when Origin is OriginRollout and Source is not SourceSelfService.
// It returns ErrInvalid, with a denial entry, when Origin is OriginRollout, Delivery is
// DeliveryDirectPush, and DirectPush is zero or names another namespace.

// internal/selfservice
const OriginRollout Origin = "rollout"

type VersionFilter struct{ /* op ("eq" or "lt"), version: unexported */ }
func ParseVersionFilter(s string) (VersionFilter, error) // ErrInvalid

// ListFilter gets:
//   BlueprintVersion VersionFilter // zero value: no filter

// Revision gets:
//   Delivery job.Delivery // origin rollout only; empty for each other origin

// A stale fresh step returns setting.ErrFreshStepRequired (pkg/setting/setting.go:109). No new sentinel.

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

The sentinels that the conformance suites require: `job.ErrInvalid` (`pkg/job/job.go`), `selfservice.ErrLimit` (`internal/selfservice/selfservice.go:42`), `selfservice.ErrInFlight` (`internal/selfservice/selfservice.go:55`), `runner.ErrPoolRequired` (NEW) and `setting.ErrFreshStepRequired` (`pkg/setting/setting.go:109`).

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

An `offered` item also gets `delivery` (`review-request` or `direct-push`). A direct-push item has no `branch`. It has `directPush`: the setting value, the principal that set it, the time of that change, and the home of the push:

```json
{"request": "req-...", "result": "offered", "revision": 3, "job": "job-...", "delivery": "direct-push",
 "directPush": {"rolloutDirectPush": true, "updatedBy": "usr-...", "updatedAt": "2026-12-05T10:00:00Z",
                "home": {"connection": "github", "repository": "team/infra", "ref": "main"}}}
```

The rollout body has no `delivery` field. The strict decoder refuses it, and each other unknown field, with 400 `request.body-invalid`.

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
| 403 | `mfa.fresh-step-required` | No fresh authentication in the window, or an access token, also when `freshAuthEnabled` is off. Sentinel `setting.ErrFreshStepRequired`. Audit entry as `freshAlways` writes it (outcome `failure`). |

### Stored schema

One NEW table `selfservice_namespace_settings` (namespace ID, `rollout_direct_push`, updated by, updated at), in the baseline schema of each dialect. It keys on the namespace ID, never the name. No row means the default `false`. The revision table of the request store gets the column `delivery` (empty, or the delivery of a revision of origin `rollout`). The submit of a direct-push revision reads the settings row in its own transaction. The request store of change `blueprints` stores the origin of a revision as text. It takes the value `rollout`. The open-offer count reads revisions of origin `rollout` in state `awaiting-merge` for a namespace. The change adds one index on (namespace, origin, state) to the revision table of that store, in the baseline schema of each dialect. No numbered migration.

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
| An allow of a direct push without a fresh authentication, or with an access token, or with `freshAuthEnabled` off | Fresh authentication, always | A `freshstep.Guard` with a policy that always requires the step; `sessionauth.Fresh` on the sign-in; `setting.ErrFreshStepRequired` and the `freshAlways` refusal entry | `TestSetRolloutDirectPushNeedsFreshAuth` (removal test, rows "setting off" and "access token") |
| An offer to a request that names `direct-push` while the setting is `false` | Service (layer 4) | The rollout service uses a review request | `TestOfferDirectPushNotAllowedOpensReview` |
| A blueprint version that allows `review-request` only | Service (layer 4) | The rollout service uses a review request | `TestOfferDirectPushBlueprintReviewOnly` |
| A rollout body that names a delivery | Boundary (HTTP) | The strict decoder refuses the field `delivery` with 400 | `TestRolloutRefusesDeliveryField` |
| An unknown stored value or a read error of the setting in the service | Fail closed (layer 4) | A review request | `TestOfferSettingReadErrorOpensReview` |
| A direct-push revision of origin `rollout` reaches the store while the setting is `false` | Store, in the transaction (layer 1) | `Submit` reads `selfservice_namespace_settings` in the transaction and refuses with `ErrInvalid`; nothing is stored | conformance row `RolloutDirectPushNotAllowed` (SQLite, PostgreSQL), `TestSubmitDirectPushNeedsSetting` (removal test) |
| A direct-push revision of origin `rollout` reaches the store while `Home.Delivery` is not `direct-push` | Store, in the transaction (layer 1) | `Submit` refuses with `ErrInvalid` and the text `home delivery is not direct-push`; nothing is stored | conformance row `RolloutDirectPushHomeReview` (SQLite, PostgreSQL), `TestSubmitDirectPushNeedsHome` (removal test) |
| A store refusal of an offer leaves no record | Record (layer 4) | The rollout service writes an audit entry for the failed offer, with the outcome failure and the refusal text as the reason; no revision is stored | `TestOfferStoreRefusalAudited` |
| A read error of the setting in the transaction of the store | Fail closed (layer 1) | The submit fails and stores nothing; never a direct push | conformance row `RolloutDirectPushReadError` (SQLite, PostgreSQL) |
| A rollout revision that changes `home` of the request | Store (layer 1) | `Submit` refuses it with `ErrInvalid` | conformance row `RolloutKeepsHome`, `TestOfferKeepsHome` |
| A job start of origin `rollout` with `direct-push` and no grant from the settings read | Job service (layer 2) | `checkRequest` refuses with `ErrInvalid` and a denial entry; only `internal/selfservicesvc/settings.go` and the tests of `pkg/job` can call `job.NewDirectPushGrant` (forbidigo) | `TestStartRolloutDirectPushNeedsGrant` (removal test, rows "zero grant" and "grant of another namespace"), task 2.13 probes |
| A file of `pkg/job` other than a test calls `job.NewDirectPushGrant` | Lint (layer 2) | The forbidigo rule gives a finding; the declaration file is not excluded | task 2.13 probe `pkg/job/grant_lint_probe.go` |
| `StartRequestFor` takes `Home.Delivery` for a rollout revision | Job start builder (layer 2) | For origin `rollout` it takes `Revision.Delivery` only; an empty `Revision.Delivery` gives `job.DeliveryReviewRequest` | `TestStartRequestForRolloutIgnoresHomeDelivery` (rows "review-request" and "empty") |
| The unit setting `writeBack.delivery` is `direct-push` for a self-service job | Executor (layer 3) | The executor uses `job.Spec.Delivery` as given for source `self-service` | `jobtest` row `SelfServiceIgnoresUnitDelivery` |
| A rollout cancels a revision of a consumer | Service | The replace rule reads origin `rollout` and state `awaiting-merge` | `TestRolloutNeverCancelsConsumerRevision` |
| Too many offers | Limit | The 100 and 500 checks run before any write | `TestRolloutLimitWritesNothing` |
| A forge that does not answer | Fail closed | The revision stays in its state, the job retries, and no state moves to `applied` | `TestOfferForgeDownKeepsState` |

A secret in the body is not a threat: no answer is secret (ADR 111 decision 3). The body still holds only answers and names.

## Failure modes

- The forge refuses the branch because it exists: `OpenReview` is idempotent for each branch (`pkg/forge/forge.go:335`). The job reuses the open review request.
- The server stops after the revision write and before the job start: the revision and the job start in one transaction, as a submit does.
- The cancel of an older offer fails with `job.ErrDelivered` (ADR 116 decision 10): the older offer was merged. The rollout skips the request with `in-flight`.
- A close arrives while the server is down: the catch-up read at start records it (ADR 299 decision 30).
