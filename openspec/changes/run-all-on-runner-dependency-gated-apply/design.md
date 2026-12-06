## Context

The change order core starts all apply jobs of an approved revision at once.
Revision 1 of a change order that discovery makes holds a checked edge list
(run-all-on-runner-discovery). This change starts each apply only after its
dependencies succeeded.

## Decisions

1. **An order value built from the checked edges.** The unexported type
   `applyOrder` is built only by `newApplyOrder(units, Edges)`. It takes the
   `Edges` value that `changeorder.NewEdges` checked, so it cannot hold a
   cycle or a unit outside the revision. Its one method `ready(ended)` gives
   the units whose dependencies all succeeded and whose apply did not start.
   A revision with no discovery job has an empty edge list, so every unit is
   ready at once and the behavior of ADR 190 decision 10 stays.
2. **The start of later applies is in the store transaction.** The
   transaction of `ObserveJob` that records a succeeded apply also records
   the units that are now ready. The operation `changeorder.sync` starts
   their apply jobs with the idempotency key
   `<change order ID>/<revision>/<unit ID>/apply`. So a lost operation, or
   two jobs that end at the same time, start each apply job one time only.
3. **The actor of a later apply is the requester of the apply.** The
   operation records the requester at the apply request. A later start that
   fails, for example after a grant changed, makes the apply of that unit
   `failed` with the reason (ADR 190 decision 10).
4. **A unit with no change does not hold back its dependents.** It has no
   apply job, so `ready` treats it as succeeded.

## Contract

Change order API, `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`:
the apply of each unit gets the value `waiting`, and the field `waitingFor`,
a list of stable unit IDs. The field is empty for every other value.

Go (`pkg/changeorder`): no new exported function. `applyOrder`,
`newApplyOrder` and `ready` are unexported.

No new endpoint, schema or error code.

## Layers

This change adds no guard of security code. The checks of the apply request
(ADR 190 decision 10) run for each unit before the transaction, as before.

## Risks

- A unit that waits on a slow dependency waits as long as that dependency
  runs. The view shows what it waits for.
- The change order core is not on main. This change cannot land before it.
