## Context

The change order core starts the plan jobs at each attach and the apply jobs
at the apply request. Discovery writes the change order and revision 1 with
the token of the discovery job. This change makes the plan jobs of that
revision run under the author, and proves the fan-out end to end.

## Decisions

1. **The core starts every job.** The attach of revision 1 starts the durable
   operation `changeorder.plan`, as for every change order. The apply request
   starts `changeorder.apply`. This change adds no start path of its own, so
   no second path can skip the checks of the core.
2. **The actor of the plan jobs is the author.** The operation
   `changeorder.plan` takes its actor from the authors of the change order,
   not from the caller of the attach. For a change order with a discovery
   job, the caller is the job token and the author is the requester of the
   discovery job. The token of the discovery job holds `changeorder:author`
   on the namespace only, and no `unit:run-plan`, so it cannot start a plan
   job by itself.

No structure is added. The structure of the core (one start path, the
idempotency keys and `job.Spec.Plan`) already makes a second job for a unit
and an apply of another plan impossible.

## Contract

No new port, exported type, endpoint, schema or error code. The change uses
`changeorder.plan`, `changeorder.apply`, the attach route and the apply route
of the change order core.

## Layers (defense in depth)

| Layer | Guard | Hostile test (removal test) | Denial entry |
| --- | --- | --- | --- |
| change order service | The plan operation takes the author as its actor and checks `unit:run-plan` of the author on each unit. | `TestDiscoveryPlanRunsAsAuthor` attaches with an author that has no `unit:run-plan` on one unit. | The unit plan is `failed` with the reason `denied`, and the denied audit entry names the action. |
| job service | A start of a unit job checks `unit:run-plan` of the principal. | `TestDiscoveryTokenCannotStartPlanJob` starts a plan job with the token of the discovery job. | The denied audit entry of the start. |

## Risks

- The change order core is not on main. This change cannot land before it.
