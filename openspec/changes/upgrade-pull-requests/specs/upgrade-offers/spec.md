## ADDED Requirements

### Requirement: Offer only on a call

The server SHALL open an upgrade offer only through a rollout call that a principal with `blueprint:roll-out` on the blueprint makes. The server SHALL NOT open an offer on its own.

#### Scenario: Publish makes no offer
- **WHEN** a namespace administrator publishes version 4 of a blueprint
- **THEN** the server opens no review request and stores no revision of origin `rollout`

#### Scenario: Rollout without the action
- **WHEN** a principal without `blueprint:roll-out` on the blueprint starts a rollout
- **THEN** the server answers 403 `access.denied`, opens no review request, and writes an audit entry with the outcome denied

### Requirement: One upgrade revision for each request in git

For each named request in the home `git`, the server SHALL store one revision with the origin `rollout`, the target version and the migrated answers. The revision SHALL start one write-back job.

#### Scenario: Offer to a request in git
- **WHEN** a rollout of version 4 names a request in the home `git` that pins version 3
- **THEN** the server stores a revision of origin `rollout` for version 4, starts one write-back job, and answers `offered` with the job and the branch

#### Scenario: Answers fail the submit checks
- **WHEN** the migrated answers of a request fail a submit check of version 4
- **THEN** the server skips the request with the reason `check-failed` and each failure, and stores no revision

### Requirement: Review request by default

The write-back job of a revision of origin `rollout` SHALL deliver as a review request, also when the request names `direct-push`.

#### Scenario: Request names direct push
- **WHEN** a rollout offers version 4 to a request whose home names `direct-push`
- **THEN** the job opens a review request and pushes no commit to the target branch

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
