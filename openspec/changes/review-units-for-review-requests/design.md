## Context

A review unit is an ephemeral unit that a review request starts and ends (owner, 2026-12-05; ADR 412, not on main yet). The change `ephemeral-units` builds the model with the two origins `blueprint` and `review-request`. It gives the service calls `StartForReviewRequest` and `End`, the expiry, the destroy path and `afterDestroy`. This change is the trigger: it reads the forge events and calls those service calls.

Main already has the review request record (`pkg/reviewrequest`), the forge port with the review states (`pkg/forge`, `forge.ReviewClosed`) and the run triggers (`pkg/trigger`). The changes `start-plan-on-push-review` and `report-plans-on-review-request` give the plan of each push, one status and one summary comment.

All points of the earlier design have an answer (owner, 2026-12-05):

- A. Apply with no person: ADR 407 decision 6 lets a preview rule apply on its own forks. A review unit is not such a fork, so this change starts plans only.
- B. Credentials: ADR 413 (decision 6 below).
- C. Source of the definition: the code of the source unit at the head SHA (ADR 412). A blueprint is the origin that a developer starts.
- D. Time to live and `afterDestroy`: the time to live is a safety net, and `afterDestroy` is required (ADR 412, ADR 407 decision 3).

## Decisions

1. **A link record for each review unit.** `pkg/reviewunit` stores the stable IDs of the review request, the source unit and the ephemeral unit. It also stores the head SHA and the reason of a refusal. The name is a label only. The default name is `<source name>-rr<number>`. A name that is taken gets the suffix `-2` up to `-9`. Then the server starts no unit and records the reason `name-taken`.
2. **A namespace setting turns review units on.** The setting `reviewUnits` has the fields `enabled` (default `false`), `timeToLive` and `afterDestroy`. When `enabled` is `true`, `timeToLive` and `afterDestroy` are required and have no default. `timeToLive` is from 1 hour to the namespace maximum `ephemeralTimeToLive`. A change needs `namespace:manage` and writes an audit entry with the old and the new value. The API shows the effective values. Turning it on with no runner pool for jobs gives 409 `runner.pool-required`.
3. **No review unit for a fork.** The head repository of a review request can have another forge ID than the repository of the source unit. Then the review request gets no review unit, at any event. The service reads the review request again through the forge port before each start. A read that fails starts nothing. The server records the reason `fork-head` or `forge-unavailable` and writes an audit entry.
4. **Limits.** A namespace has at most 20 open review units. The 21st review request gets no review unit and the reason `limit`. The API shows the limit and the count.
5. **Lifecycle.** On open, the service calls `StartForReviewRequest` with the review request ID, the source unit, the head SHA and the values of the setting `reviewUnits`. The definition comes from the code of the source unit at the head SHA. On each push, the service records the new head SHA. It starts a plan of the review unit at that SHA through the job service, with the source kind `forge`. On close or merge, the service calls `End` with the reason `review-request-closed` or `review-request-merged`. The destroy, its approval wait, its retries and the failed state are those of `ephemeral-units`.
6. **Credentials of a plan (owner, ADR 413).** The plan of a review unit asks for the profile of its source unit, with the access `read`. The setting `reviewRequestPlans.profiles` applies first: under `none`, the plan opens no entry (ADR 409 decision 1). Otherwise, the plan opens only the read entries of the source unit that carry the flag "allowed for untrusted previews". An unflagged read entry opens only after a preview approval. A write entry never reaches the plan. An entry with no access has the effective access `read+write (default)` (ADR 413 decision 6). It is not a read entry, so it cannot carry the flag and never reaches the plan of a review unit. The proxy is recommended, never required.

## Structure

- NEW package `pkg/reviewunit`: the link record, the errors, the port `reviewunit.Store` and its conformance suite `reviewunittest`. Each write checks the namespace fence and appends its audit entry in the same transaction.
- NEW package `internal/reviewunitsvc`: the service that reads the forge events and calls `StartForReviewRequest` and `End`.
- The pure function `reviewunit.SameRepository(headRepoID, unitRepoID string) bool` decides the fork rule. It has its own table test.
- Like `pkg/trigger/dispatcher.go`, the service starts each plan through the job service only.

## Risks

- The code of a branch that is not protected runs in the plan of the review unit. Decision 6 keeps write entries and unflagged entries away from it.
- A review request from a fork on a public repository must never start a review unit.
- A forgotten review unit costs money. The end on close and the time to live of `ephemeral-units` cover it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The service accepts only a forge event with a known review request ID, a known repository ID and a known state. | Send an event with an unknown state and an empty repository ID and show that no unit starts. |
| encode or contain | The name of the review unit is built from the source name and the number only, and checked with the unit name rules. | Send a review request number that is not a positive integer and show the refusal. |
| limit | At most 20 open review units in a namespace. | Open 21 review requests and show that the 21st gets the reason `limit`. |
| authorize at point of use | The service checks the namespace setting and the head repository again before each start. | Turn the setting off between the event and the start and show that no unit starts. |
| fail closed | A forge read that fails, and a head repository that differs, start no unit, with an audit entry. | Make the forge read fail and show no unit and an audit entry. |

## Diagrams

```mermaid
sequenceDiagram
participant F as Forge
participant S as Review unit service
participant E as Ephemeral unit service
participant J as Job service
F->>S: review request opened
S->>F: read the review request again
S->>E: StartForReviewRequest (head SHA)
F->>S: push
S->>J: start a plan of the review unit at the head SHA
F->>S: review request closed or merged
S->>E: End (reason)
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Open to first plan start | 10 | seconds at p95 | one review request that matches one source unit |
| Close to destroy job start | 60 | seconds at p95 | one review unit |

## Threat model

```mermaid
flowchart TB
subgraph Forge[Forge boundary]
F[Forge host]
end
subgraph Server[Server boundary]
S[Review unit service]
E[Ephemeral unit service]
J[Job service]
end
F -->|review request events| S
S --> E
S --> J
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Forge boundary | E | A review request from a fork starts a review unit and runs its code. | fail closed | `SameRepository` compares forge IDs; a missing or failed read starts nothing. | Send a fork review request and a failed read and show no unit. |
| Forge boundary | I | The plan of a branch that is not protected reads a write credential or an unflagged entry. | limit | Decision 6: the plan asks with the access `read` and opens flagged read entries only. | Give the source unit a write entry, an entry with no access and an unflagged read entry; show that the plan opens none of them. |
| Forge boundary | D | Many review requests start many review units. | limit | 20 open review units for each namespace. | Open 21 review requests and show the reason `limit`. |
| Server boundary | R | A review unit appears or goes with no record. | audit | Each start, end and refusal writes an audit entry with its reason. | Read the audit log after each case. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Read the review request | The forge does not answer. | The next event of the review request tries again. | No review unit; reason `forge-unavailable`. |
| Start the review unit | The name is taken up to `-9`. | No retry. | No review unit; reason `name-taken`. |
| End the review unit | The destroy fails. | The retries of `ephemeral-units`. | The failed state of `ephemeral-units`. |

## Change impact

- NEW packages `pkg/reviewunit` and `internal/reviewunitsvc`, with a baseline table in each dialect.
- NEW routes `GET /api/dustpan/v1/namespaces/{namespace}/review-units` and `GET/PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units`.
- The summary comment of `report-plans-on-review-request` gets a line for the review unit.
