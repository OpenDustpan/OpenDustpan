## ADDED Requirements

### Requirement: Offer only on a call

The server SHALL open an upgrade offer only through a rollout call that a principal with `blueprint:roll-out` on the blueprint makes. The server SHALL NOT open an offer on its own.

#### Scenario: Publish makes no offer
- **WHEN** a namespace administrator publishes version 4 of a blueprint
- **THEN** the server opens no review request and stores no revision of origin `rollout`

#### Scenario: Rollout without the action
- **WHEN** a principal without `blueprint:roll-out` on the blueprint starts a rollout
- **THEN** the server answers 403 `access.denied`, opens no review request, and writes an audit entry with the outcome denied

### Requirement: Two actions for each changed unit

A rollout SHALL need `blueprint:roll-out` on the blueprint and `unit:edit-inputs` on each unit that it changes. The server SHALL check both actions at the point of use, for each unit, before it stores any revision. When one action is missing on any unit, the server SHALL refuse the whole rollout with 403 `access.denied`, SHALL store no revision, and SHALL write an audit entry with the outcome denied.

#### Scenario: Only the blueprint action
- **WHEN** a principal with `blueprint:roll-out` on the blueprint and no `unit:edit-inputs` on the unit starts a rollout of one request
- **THEN** the server answers 403 `access.denied`, stores no revision, and writes an audit entry with the outcome denied that names the unit and `unit:edit-inputs`

#### Scenario: Only the unit action
- **WHEN** a principal with `unit:edit-inputs` on each unit and no `blueprint:roll-out` on the blueprint starts a rollout
- **THEN** the server answers 403 `access.denied`, stores no revision, and writes an audit entry with the outcome denied

#### Scenario: One unit of many without the unit action
- **WHEN** a principal with `blueprint:roll-out` starts a rollout of three requests and has `unit:edit-inputs` on two of the three units only
- **THEN** the server answers 403 `access.denied` for the whole rollout, stores no revision for any of the three requests, and writes an audit entry with the outcome denied that names the third unit

### Requirement: Upgrade offers need a runner pool

A rollout SHALL fail when the namespace has no runner pool with the purpose `jobs`. The server SHALL answer 409 `runner.pool-required` with the errorArgs `purpose` (`jobs`) and `feature` (`upgrade-pull-requests`). The server SHALL run this check after the boundary check of the input and after the authorization check. The server SHALL store no revision, start no job, and write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool
- **WHEN** a principal with both actions on each unit starts a rollout in a namespace with no runner pool for jobs
- **THEN** the server answers 409 `runner.pool-required` with `purpose` `jobs` and `feature` `upgrade-pull-requests`, stores no revision, starts no job, and writes an audit entry with the code `runner.pool-required`

#### Scenario: No runner pool and no action
- **WHEN** a principal without `blueprint:roll-out` starts a rollout in a namespace with no runner pool for jobs
- **THEN** the server answers 403 `access.denied`, not 409, and stores no revision

#### Scenario: Pool read fails
- **WHEN** the read of the runner pools of the namespace fails
- **THEN** the server refuses the rollout, stores no revision and starts no job

### Requirement: One upgrade revision for each request in git

For each named request in the home `git`, the server SHALL store one revision with the origin `rollout`, the target version and the migrated answers. The revision SHALL start one write-back job.

#### Scenario: Offer to a request in git
- **WHEN** a rollout of version 4 names a request in the home `git` that pins version 3
- **THEN** the server stores a revision of origin `rollout` for version 4, starts one write-back job, and answers `offered` with the job and the branch

#### Scenario: Answers fail the submit checks
- **WHEN** the migrated answers of a request fail a submit check of version 4
- **THEN** the server skips the request with the reason `check-failed` and each failure, and stores no revision

### Requirement: Review request by default

The write-back job of a revision of origin `rollout` SHALL deliver as a review request. It SHALL deliver as a direct push only when the namespace setting `rolloutDirectPush` is `true`, the home of the request names `direct-push`, and the blueprint version does not limit its git deliveries to `review-request`. An error of the setting read SHALL give a review request, or the offer SHALL fail. It SHALL never give a direct push.

#### Scenario: Direct push when not allowed
- **WHEN** the namespace setting `rolloutDirectPush` is `false` and a rollout offers version 4 to a request whose home names `direct-push`
- **THEN** the job opens a review request and pushes no commit to the target branch

#### Scenario: Direct push when allowed
- **WHEN** the namespace setting `rolloutDirectPush` is `true` and a rollout offers version 4 to a request whose home names `direct-push`
- **THEN** the job commits to the target branch, opens no review request, and the answer item has `delivery` `direct-push`

#### Scenario: Allowed but the request names a review request
- **WHEN** the namespace setting `rolloutDirectPush` is `true` and a rollout offers version 4 to a request whose home names `review-request`
- **THEN** the job opens a review request

#### Scenario: Setting read fails
- **WHEN** the read of the namespace setting fails during a rollout, on SQLite or on PostgreSQL
- **THEN** each offer of the rollout is a review request, or the offer fails, and no offer is a direct push

### Requirement: Layers that refuse a direct push

The rollout service and the store write of the revision SHALL each refuse a direct push that the setting or the home of the request does not allow. The job service SHALL refuse a job start of origin `rollout` with a direct push and no grant of the settings read. Each of these checks SHALL work without help from the other layers. A store refusal SHALL name the reason, and the rollout SHALL write an audit entry for the failed offer with that reason.

#### Scenario: Setting read fails in the transaction of the store
- **WHEN** the store reads the namespace setting in the transaction of a direct-push revision of origin `rollout`, and the read fails
- **THEN** the offer fails, the store stores no revision, and no job starts

#### Scenario: Store refuses a direct push that the setting does not allow
- **WHEN** a revision of origin `rollout` with delivery `direct-push` reaches the store, and the stored setting `rolloutDirectPush` is `false`
- **THEN** the store refuses the write with the reason `direct push not allowed: rolloutDirectPush is false`, stores no revision, and starts no job
- **AND** the rollout writes an audit entry for the failed offer with the outcome failure and that reason

#### Scenario: Store refuses a direct push that the home does not name
- **WHEN** a revision of origin `rollout` with delivery `direct-push` reaches the store, the stored setting `rolloutDirectPush` is `true`, and the home of the request names `review-request`
- **THEN** the store refuses the write with the reason `direct push not allowed: home delivery is not direct-push`, stores no revision, and starts no job

#### Scenario: Rollout revision with no delivery
- **WHEN** the job start is built from a revision of origin `rollout` with an empty delivery, and the home of the request names `direct-push`
- **THEN** the job start has the delivery `review-request`, and never the delivery of the home

#### Scenario: Job start without a grant
- **WHEN** a job start of origin `rollout` with delivery `direct-push` has no grant from the settings read, or a grant of another namespace
- **THEN** the job service refuses the start with `ErrInvalid`, starts no job, and writes an audit entry with the outcome denied

### Requirement: The executor uses the delivery of the job

For a job of source `self-service`, the write-back executor SHALL use the delivery of the job as given. It SHALL NOT read the unit setting `writeBack.delivery` for that job.

#### Scenario: Unit setting asks for a direct push
- **WHEN** the unit setting `writeBack.delivery` is `direct-push`, the namespace setting `rolloutDirectPush` is `false`, and the home of the request names `review-request`
- **THEN** the job opens a review request and pushes no commit to the target branch

### Requirement: Only the server picks the delivery of an offer

The rollout body SHALL have no delivery field. A rollout SHALL NOT change the home of a request. A blueprint version that limits its git deliveries to `review-request` SHALL get review requests only.

#### Scenario: Blueprint version allows review requests only
- **WHEN** version 4 of the blueprint lists the git deliveries `["review-request"]` only, the setting `rolloutDirectPush` is `true`, and the home of the request names `direct-push`
- **THEN** the job opens a review request and pushes no commit to the target branch

#### Scenario: Rollout body with a delivery
- **WHEN** a client starts a rollout with a body that has the field `delivery`
- **THEN** the server answers 400 `request.body-invalid`, stores no revision, and starts no job

#### Scenario: Rollout keeps the home
- **WHEN** a rollout offers version 4 to a request whose home names `review-request`, with the setting `rolloutDirectPush` `true`
- **THEN** the home of the request is the same after the rollout as before it

### Requirement: Record of a direct-push offer

The audit entry and the answer item of a direct-push offer SHALL name the setting value, the principal that set it, the time of that change, and the home of the push.

#### Scenario: Record of a direct-push offer
- **WHEN** a rollout offers version 4 as a direct push
- **THEN** the audit entry and the answer item name the setting value `true`, the principal that set it, the time of that change, and the connection, repository and ref of the push

### Requirement: Only a namespace administrator allows a direct push

The server SHALL change the setting `rolloutDirectPush` only for a principal with `namespace:manage` on the namespace and a fresh authentication of the session. The fresh authentication SHALL be required always, also when the installation setting `freshAuthEnabled` is off. Each change SHALL write an audit entry with the principal, the old value, the new value and the reason. The read of the setting SHALL show the effective value, also when no one set it.

#### Scenario: Default value
- **WHEN** a client with `self-service:read` reads the setting of a namespace where no one set it
- **THEN** the answer shows `rolloutDirectPush` `false`

#### Scenario: Allow with the action and a fresh authentication
- **WHEN** a namespace administrator with `namespace:manage` and a fresh authentication sets `rolloutDirectPush` to `true` with a reason
- **THEN** the server stores the value and writes an audit entry with the principal, the old value, the new value and the reason

#### Scenario: Allow without namespace:manage
- **WHEN** a principal without `namespace:manage` on the namespace sets `rolloutDirectPush` to `true`
- **THEN** the server answers 403 `access.denied`, the setting stays `false`, and the server writes an audit entry with the outcome denied

#### Scenario: Allow without a fresh authentication
- **WHEN** a namespace administrator with `namespace:manage` sets `rolloutDirectPush` to `true` with a sign-in older than the fresh-authentication window, or with an access token
- **THEN** the server answers 403 `mfa.fresh-step-required`, the setting stays `false`, and the server writes an audit entry with the outcome failure

#### Scenario: Fresh authentication with the installation setting off
- **WHEN** the installation setting `freshAuthEnabled` is off and a namespace administrator with `namespace:manage` and an old sign-in sets `rolloutDirectPush` to `true`
- **THEN** the server answers 403 `mfa.fresh-step-required` and the setting stays `false`

### Requirement: Fixed review request text

The server SHALL name the branch `dustpan/upgrade/<request ID>/v<N>` and the title "Upgrade <blueprint> from version <v> to <N>". The body SHALL list each migrated input with its old and new value, link the blueprint version, and name the principal and the reason.

#### Scenario: Branch, title and body
- **WHEN** a rollout by principal `platform-bot` offers version 4 to a request of blueprint `network` at version 3
- **THEN** the branch is `dustpan/upgrade/<request ID>/v4`, the title is "Upgrade network from version 3 to 4", and the body names `platform-bot` and the reason

#### Scenario: Hostile text is contained
- **WHEN** the reason holds a CR, an LF, a backtick and a Markdown link
- **THEN** the title has no CR or LF, and the body shows the reason as escaped text

### Requirement: Only the server sets a review request

The job service SHALL refuse a start that sets a review request when its source is not `self-service`. The REST start SHALL refuse a body with the field `reviewRequest`.

#### Scenario: REST body with a review request
- **WHEN** a client sends `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with the field `reviewRequest`
- **THEN** the server answers 400 `request.body-invalid` and starts no job

#### Scenario: Internal start from another source
- **WHEN** a start with the source `api` sets a review request
- **THEN** the job service returns `ErrInvalid`, starts no job, and writes an audit entry with the outcome denied

### Requirement: No duplicate offer

The server SHALL skip a request with a revision in flight, with the reason `in-flight`, except for an unmerged offer of a lower version that a rollout made.

#### Scenario: Consumer revision in flight
- **WHEN** a rollout names a request with a consumer revision in state `awaiting-merge`
- **THEN** the server skips the request with the reason `in-flight` and does not cancel the revision

#### Scenario: Same rollout twice
- **WHEN** the same rollout runs two times
- **THEN** the second answer skips each offered request with the reason `in-flight`

### Requirement: A newer offer replaces an older one

When a rollout of version N+1 finds an unmerged offer of version N that a rollout made, the server SHALL cancel that revision through the job service, close its review request with the comment "Replaced by the offer of version <N+1>", and open the new offer.

#### Scenario: Replace an unmerged offer
- **WHEN** a request has an unmerged offer of version 4 and a rollout of version 5 names it
- **THEN** the server cancels the version 4 revision, closes its review request with the comment, and offers version 5

#### Scenario: Older offer merged meanwhile
- **WHEN** the cancel of the older offer fails because the forge merged it
- **THEN** the server skips the request with the reason `in-flight` and opens no new offer

### Requirement: A closed offer is a refusal

When a person closes an offer without a merge, its revision SHALL end `rejected`. A later rollout of the same version SHALL skip the request with the reason `declined`, unless the body names it in `offerAgain`.

#### Scenario: Declined offer skipped
- **WHEN** a team closed the offer of version 4 and a rollout of version 4 names the request again
- **THEN** the server skips the request with the reason `declined`

#### Scenario: Offer again
- **WHEN** the rollout names the same request in `offerAgain`
- **THEN** the server offers version 4 again

### Requirement: Limits before any change

A rollout SHALL hold at most 100 requests. A namespace SHALL have at most 500 open offers. The server SHALL run each limit check before it changes anything.

#### Scenario: 101 requests
- **WHEN** a rollout names 101 requests
- **THEN** the server answers 422 `self-service.rollout-limit` with the limit 100 and the count 101, and stores no revision

#### Scenario: 501st open offer
- **WHEN** a namespace has 500 open offers and a rollout would open one more
- **THEN** the server answers 422 `self-service.rollout-limit` with the limit 500, and opens no offer

### Requirement: Merge and close from forge events

The server SHALL record the merge and the close of an offer from the webhook, the catch-up read at start and "Plan again". The server SHALL NOT poll the forge.

#### Scenario: Close while the server is down
- **WHEN** a team closes an offer while the server is down
- **THEN** the catch-up read at the next start ends the revision `rejected`

#### Scenario: Forge does not answer
- **WHEN** the forge does not answer the open call
- **THEN** the revision stays in its state, and the job retries on the write-back queue

### Requirement: Filter requests by blueprint version

The request list SHALL take the filter `blueprintVersion` with the value `N` or `lt:N`. Each item SHALL show its home and the state of its last revision.

#### Scenario: Requests below version 4
- **WHEN** a client lists requests with `blueprintVersion=lt:4`
- **THEN** the answer holds each request that pins version 1, 2 or 3, each with `home` and `lastRevisionState`

#### Scenario: Bad filter value
- **WHEN** a client lists requests with `blueprintVersion=lt:x`
- **THEN** the server answers 400 `request.invalid-query`
