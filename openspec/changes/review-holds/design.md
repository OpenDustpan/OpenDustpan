## Context

The change order core decides when apply jobs start: a person asks for the
apply of an approved revision, and the durable operation `changeorder.apply`
starts the apply jobs (ADR 190 decision 10). A change order that discovery
made has two new actors: the discovery job, whose token is the token of the
starting principal limited to the change order of this job, and the
requester, who is the author.
This change proves that neither can pass the review, and that the runner
cannot start an apply job.

## Decisions

1. **No new gate.** The review holds through the structure of the core: the
   only starter of an apply job of a change order is the operation
   `changeorder.apply`, and only the apply route of a person in `approved`
   starts it. The change adds no type, no route and no check to the job
   start. A second gate would be a second source of truth for the same rule.
2. **The tests are the deliverable.** Each actor gets a hostile test at each
   layer that it can reach: the HTTP handler of the reviews route, of the
   apply route and of the jobs start route, the change order service and the
   store transaction of the apply.
3. **The e2e step counts provider calls.** The e2e test provider records each
   apply call. The step checks zero apply calls and zero new state versions
   before the apply request, and one for each changed unit after it.

## Contract

No new or changed port, type, endpoint, schema or CLI output. The change uses:

- `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/reviews`
  (`changeorder:approve`).
- `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/apply`
  (`changeorder:apply`): `202` with the change order in `applying`; `409` for
  `ErrNotApproved` and `ErrPlanChanged`; `403` for a missing action.
- `POST /api/dustpan/v1/namespaces/{namespace}/jobs` (`unit:run-apply` on the
  unit for an apply job).

## Layers (defense in depth)

| Layer | Guard | Hostile test (removal test) | Denial entry |
| --- | --- | --- | --- |
| authorization | The discovery token is limited to one create and the attaches of revisions of the change order of its job. The grants of the starter cannot widen it. | `TestDiscoveryTokenCannotApproveOrApply` calls the reviews route, the apply route and the jobs start route for an apply job with the token, while the starter holds a role with approve, apply, the job start and `unit:write`. | `TestDiscoveryTokenDenialsAudited` reads 3 audit entries with the outcome `denied` and the token limit (`identity.ErrJobTokenOutsideChangeOrder`). |
| service | An author cannot approve (`ErrSelfApproval`). | `TestRequesterCannotApprove` calls the service with the requester, the handler skipped. | `TestRequesterSelfApprovalAudited` reads the refused review entry. |
| store | The apply transaction checks `approved` and the digest of the current revision. | `TestApplyRefusedBeforeApprovalAndOnOldDigest` calls the store with the service checks skipped. | `TestApplyRefusalAudited` reads the refused apply entry. |
| job start | An apply job of a change order starts only from `changeorder.apply`. The token limit refuses a direct start with the discovery token, whatever the starter holds. | `TestRunnerCannotStartFanOutApply` starts an apply job of a unit of the change order with the discovery token and with a runner token, while the starter holds a role with the job start. | The denied start entries. |

## Risks

- The change order core is not on main. This change cannot land before it.
- A later change that widens the token limit of a discovery job, or that
  lets the grants of the starter pass through it, would break these tests.
  That is their purpose.
