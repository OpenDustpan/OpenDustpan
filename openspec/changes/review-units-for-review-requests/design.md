## Context

The project owner decided on 5 December 2026 that Milestone 5 gives a temporary stack or workspace for each open review request. The server makes it for the review request and removes it when the review request closes. Pulumi Cloud calls this feature review stacks.

Main already has the review request record (`pkg/reviewrequest`), the forge port with the review states (`pkg/forge`, `forge.ReviewClosed`) and the run triggers (`pkg/trigger`). The changes `start-plan-on-push-review`, `report-plans-on-review-request` and `pull-request-automation-first-slice` give the plan of each push, one status and one summary comment.

Four points of this design waited for an answer. Each one names the part of the design that it changes. The owner answered points A and D on 5 December 2026 (ADR 407, Q55-1 and Q43-1). That ADR is in another pull request and not on main yet. Points B and C still wait. The change does not start until each point has an answer.

## Decisions

1. **A review unit belongs to one review request and one source unit.** The server stores the stable ID of the source unit, the stable ID of the review request and the stable ID of the review unit. The name is a label only. The default name is `<source name>-rr<number>`. A name that is taken gets the suffix `-2`, `-3` and so on, up to `-9`. Then the server makes no review unit and writes the reason `name-taken`.
2. **A namespace setting turns review units on.** The setting `reviewUnits.enabled` is `false` by default. A change of it needs `namespace:manage` and writes an audit entry. The API shows the effective value.
3. **No review unit for a fork.** A review request whose head repository has another forge ID than the repository of the source unit gets no review unit, at any event. The service reads the review request again through the forge port before each make. A read that fails makes no review unit. The server records the reason `fork-head` or `forge-unavailable` and writes an audit entry.
4. **Limits.** A namespace has at most 20 open review units. The 21st review request gets no review unit and the reason `limit`. The API shows the limit and the count.
5. **The removal on close.** When the review request closes or merges, the server removes the review unit. The removal writes an audit entry with the review request, the source unit and the review unit. A removal that fails keeps the review unit, marks it `removal-failed` and shows it in the list of review units.
6. **Plans of a review unit.** Each push to the review request starts a plan of the review unit through the job service, with the source kind `forge`. The rule of the namespace setting `reviewRequestPlans.profiles` applies to this plan. With the default `none`, the plan opens no profile.

Answered (owner, 2026-12-05):

- A. Whether the review unit applies with no person. Answer (ADR 407, Q55-1): yes, but only on the review units that the rule made, never on another unit. Every gate and every approval rule of the review unit applies to that apply. This amends ADR 267 decision 9. Decision 6 still gives plans only, because point B decides the credentials of an apply.
- D. Whether a review unit also gets a destroy time as a safety net, and what stays after a removal. Answer (ADR 407, Q43-1): when a review unit gets a destroy time, its `afterDestroy` value is required and has no default. The server refuses a review unit without it. Q43-3 of the same ADR makes a timed destroy unavailable without a runner.

Waits for an answer (from the open questions of the proposal):

- B. Which profile credentials and secrets an apply or a destroy of the review unit gets.
- C. Whether a review unit comes from a preview rule and a blueprint, or from the code location of the source unit. Decisions 1 and 2 follow the code location until the answer.

## Structure

- NEW package `pkg/reviewunit`: the model, the errors, the port `reviewunit.Store` and its conformance suite `reviewunittest`. Each write checks the namespace fence and appends its audit entry in the same transaction.
- NEW package `internal/reviewunitsvc`: the service that reads the forge events and makes and removes review units.
- The pure function `reviewunit.SameRepository(headRepoID, unitRepoID string) bool` decides the fork rule. It has its own table test.
- Like `pkg/trigger/dispatcher.go`, the service starts each plan through the job service only.

## Risks

- The code of a branch that is not protected runs in the plan of the review unit. The rule of `reviewRequestPlans.profiles` keeps the credentials away by default.
- A review request from a fork on a public repository must never make a review unit.
- A forgotten review unit costs money when an apply is allowed (point A). Decision 5 and point D cover the removal.
- An apply with no person reaches a unit that the rule did not make. The apply slice, after point B, needs a guard on the stable ID of the review unit and a hostile test for it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The service accepts only a forge event with a known review request ID, a known repository ID and a known state. | Send an event with an unknown state and an empty repository ID and show that no review unit is made. |
| encode or contain | The name of the review unit is built from the source name and the number only, and checked with the unit name rules. | Send a review request number that is not a positive integer and show the refusal. |
| limit | At most 20 open review units in a namespace. | Open 21 review requests and show that the 21st gets the reason `limit`. |
| authorize at point of use | The service checks the namespace setting and the head repository again before each make. | Turn the setting off between the event and the make and show that no review unit is made. |
| fail closed | A forge read that fails, and a head repository that differs, make no review unit, with an audit entry. | Make the forge read fail and show no review unit and an audit entry. |

## Diagrams

```mermaid
sequenceDiagram
participant F as Forge
participant S as Review unit service
participant U as Unit store
participant J as Job service
F->>S: review request opened or pushed
S->>F: read the review request again
S->>U: make the review unit (fence, audit)
S->>J: start a plan of the review unit
F->>S: review request closed or merged
S->>U: remove the review unit (fence, audit)
```

States of a review unit:

```mermaid
stateDiagram-v2
[*] --> open
open --> removed
open --> removal_failed
removal_failed --> removed
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Open to first plan start | 10 | seconds at p95 | one review request that matches one source unit |
| Close to removal | 60 | seconds at p95 | one review unit with no resources |

## Threat model

```mermaid
flowchart TB
subgraph Forge[Forge boundary]
F[Forge host]
end
subgraph Server[Server boundary]
S[Review unit service]
J[Job service]
end
F -->|review request events| S
S --> J
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Forge boundary | E | A review request from a fork makes a review unit and runs its code. | fail closed | `SameRepository` compares forge IDs; a missing or failed read makes no review unit. | Send a fork review request and a failed read and show no review unit. |
| Forge boundary | I | The plan of a branch that is not protected reads a cloud credential. | limit | The rule of `reviewRequestPlans.profiles` applies; the default opens no profile. | Start the plan with the default and show `job.ErrSecretsWithheld`. |
| Forge boundary | D | Many review requests make many review units. | limit | 20 open review units for each namespace. | Open 21 review requests and show the reason `limit`. |
| Server boundary | R | A review unit appears or goes with no record. | audit | Each make, removal and refusal writes an audit entry with its reason. | Read the audit log after each case. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Read the review request | The forge does not answer. | The next event of the review request tries again. | No review unit; reason `forge-unavailable`. |
| Make the review unit | The name is taken up to `-9`. | No retry. | No review unit; reason `name-taken`. |
| Remove the review unit | The removal fails. | Each later close event and the list route show it. | `removal-failed`. |

## Change impact

- NEW packages `pkg/reviewunit` and `internal/reviewunitsvc`, with a baseline table in each dialect.
- NEW routes under `/api/dustpan/v1/namespaces/{namespace}/review-units`.
- The summary comment of `report-plans-on-review-request` gets a line for the review unit.
