## Context

ADR 190 and ADR 196 give the change order core. Main has no `internal/changeorder`. Seven OpenSpec changes need the core. The core is security code (ADR 250): it decides the namespace of each unit, the authors and the refusals of an agent. A wrong rule lets a unit of one namespace join a change order of another namespace, or lets an agent create one. This change holds the domain values only. The NEW change `change-order-core-store` adds the port, the suite and the SQL adapters, and the NEW change `change-order-core-api` adds the service and the routes.

## Decisions

0. **Location.** The package is `internal/changeorder` until a port of it joins the store ports of `pkg/dustpan` (ADR 272 decision 4). The change `change-order-core-store` adds the port and moves the package to `pkg/changeorder`.

1. **Values with unexported fields.** The NEW `changeorder.Order` and the NEW `changeorder.Revision` have unexported fields and getters. Only the NEW `changeorder.NewOrder` makes a new value. Only the NEW `changeorder.Restore` rebuilds a stored value, and it runs the same checks. So an order with a bad title or a unit of another namespace cannot exist in memory.
2. **The checks of `changeorder.NewOrder`.** The title has 1 to 200 characters, with no control or hidden character. The description has at most 16 KiB. The creator has a stable principal ID and is not an agent. Revision 1 holds 1 to 100 units. Each unit is a unit reference with its stable unit ID set, in the namespace of the order, and in the list one time. The core never parses the tool's own name. An error wraps the NEW sentinel `changeorder.ErrInvalid` and names the first bad field.
3. **One table of transitions.** The NEW `changeorder.Next(from State, e Event) (State, error)` is a lookup in one map that holds the rows of ADR 190 decision 8. A pair that the map does not hold gives `changeorder.ErrTransition`. Any event on `applied`, `closed` or `expired` gives `changeorder.ErrFinished`. An `attach`, a `close` or a `reject-and-close` on `applying` gives the NEW sentinel `changeorder.ErrApplying`. The test table is written out apart from the code, row by row from the ADR, and checks each of the 108 pairs (9 states, 12 events).
4. **The rules of agents in one place.** The NEW `changeorder.CheckAgent(m Method, a Actor) error` gives `changeorder.ErrAgentDenied` for the NEW values `changeorder.MethodCreate` and `changeorder.MethodClose` when the actor has the kind `agent` or an agent reference. The NEW value `changeorder.MethodExpire` also gives `changeorder.ErrAgentDenied` for such an actor: ADR 196 decision 10 says that an agent can do the listed methods "and nothing else". The NEW values `changeorder.MethodGet` and `changeorder.MethodList` are allowed, because ADR 190 decision 14 says "An agent reads a change order". An unknown method gives `changeorder.ErrAgentDenied`, so the check fails closed. The later changes add their rows.
5. **Authors.** The NEW `changeorder.Order.Authors` returns the creator. `change-order-plans` adds each principal that attaches a revision (ADR 190 decision 4).
6. **Close as a value change.** The NEW `changeorder.Order.Close(c Closure) (Order, error)` checks the reason, then `CheckAgent`, then the author by stable principal ID, then `Next` with `EventClose`. It returns a new value with the closure and the version plus 1. The store of `change-order-core-store` writes that value in its transaction.
7. **Expiry as a value change.** The NEW `changeorder.Order.Expire(now time.Time) (Order, error)` gives `changeorder.ErrTransition` when the last write is after `now` minus `DefaultIdleTimeout`, and otherwise applies `Next` with `EventExpire`.
8. **No import of the job package.** `internal/changeorder` joins the depguard `domain` list. A NEW depguard rule `changeorder-no-job` refuses an import of the job package, (read only) `pkg/job`, in it (ADR 190 decision 1).

## Contract

- NEW files `internal/changeorder/changeorder.go`, `internal/changeorder/next.go`, `internal/changeorder/errors.go` and `internal/changeorder/agent.go`.
- NEW `changeorder.ID` (the prefix `cho-` and 26 characters of base32, from the NEW `changeorder.NewID`).
- NEW `changeorder.State` with nine values: `planning`, `plan-failed`, `in-review`, `approved`, `applying`, `partially-applied`, `applied`, `closed` and `expired`. The NEW method `changeorder.State.Terminal` is true for the last three.
- NEW `changeorder.Event` with twelve values: `plans-ready`, `plan-failed`, `attach`, `requirements-met`, `thread-opened`, `signature-void`, `apply`, `jobs-ended-all-succeeded`, `jobs-ended-some-failed`, `reject-and-close`, `close` and `expire`.
- NEW `changeorder.Actor` with the fields `PrincipalID`, `Subject`, `Kind` and `Agent`. `PrincipalID` is the stable ID of the principal (the field `ID` of `principal.Principal`, like `pkg/principal/principal.go`). `Subject` is a display copy only. `Agent` is the agent reference, empty for a person. ADR 196 decision 8 gives the service an actor with the agent reference. No caller in this stack sets it: the REST API has no agent reference, and the agent tool set has no tool for change orders (ADR 190 decision 14). `CheckAgent` checks it, so a later agent tool is refused too.
- NEW `changeorder.NewOrder(in Input, now time.Time) (Order, error)`, with the NEW `changeorder.Input` (`Namespace`, `Title`, `Description`, `Creator`, `Units`). The lint rule `argument-limit` of `.golangci.yml` allows at most five arguments, so the fields go in one struct.
- NEW `changeorder.Record` (the stored fields) and NEW `changeorder.Restore(r Record) (Order, error)`.
- NEW getters on `changeorder.Order`: `ID`, `Namespace`, `Title`, `Description`, `Creator`, `Authors`, `State`, `Version`, `Current`, `Closure`, `CreatedAt` and `UpdatedAt`.
- NEW getters on `changeorder.Revision`: `Number` and `Units`.
- NEW `changeorder.Closure` with the fields `By`, `Reason` and `At`. An empty reason gives `changeorder.ErrReasonRequired`. The author check compares the stable principal ID, never the subject.
- NEW `changeorder.Method` with the values `create`, `get`, `list`, `close` and `expire`.
- NEW sentinels in `internal/changeorder/errors.go`: `ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrTransition`, `ErrFinished`, `ErrApplying`, `ErrLimit`, `ErrReasonRequired`, `ErrNotAuthor` and `ErrAgentDenied`.
- NEW constants: `MaxOpenPerNamespace = 1000`, `MaxOpenPerUnit = 16`, `MaxRevisions = 100`, `MaxUnits = 100`, `MaxTitle = 200`, `MaxDescription = 16 << 10`, `MaxReason = 1000`, `MaxSubject = 300` and `DefaultIdleTimeout = 30 * 24 * time.Hour`. A close reason has 1 to 1,000 characters with no control or hidden character other than a newline.
- NEW helpers: `changeorder.ParseID`, `changeorder.ParseState`, `changeorder.States`, `changeorder.Events`, `changeorder.State.Known`, `changeorder.Event.Known` and `changeorder.Order.ExpiresAt` (the time of the last write plus `DefaultIdleTimeout`, and false for a terminal state).
- An actor whose kind is not empty and not one of `identity.Kinds` counts as an agent for `CheckAgent`, so the check fails closed.
- `changeorder.Order.Close` checks the reason first, then `CheckAgent`, then the other fields of the closure, so an agent gets `ErrAgentDenied` and not `ErrInvalid`.
- No port, no table and no route in this change.

## Structure

- Unexported fields with constructors: an invalid order cannot exist in memory. `changeorder.Restore` runs the same checks on a stored row, so a damaged row is refused and never served.
- `changeorder.Next` is the only place that decides a state. `changeorder.Order.Close` and `changeorder.Order.Expire` call it, and no other code sets a state.
- depguard keeps `internal/changeorder` free of (read only) `pkg/job`, of drivers and of HTTP. No custom check and no new tool (ADR 364).

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Domain values (`changeorder.NewOrder`, `changeorder.Restore`) | Allowlist checks of title, description and units; namespace of each unit; no duplicate unit; stable unit ID set; creator not an agent. | NEW `TestNewOrderHostile`: a title of 201 characters; a title with a newline, a right-to-left mark or a NUL; a description of 16 KiB plus 1; 0 units; 101 units; a duplicate unit; a unit of another namespace; a unit with no stable ID; a creator with no stable ID; an agent creator. NEW `TestRestoreHostile`: the same cases on a stored record, with an explicit case of a stored creator with the kind `agent` and one with an agent reference. Each gives `changeorder.ErrInvalid`. |
| Transitions (`changeorder.Next`) | One table; terminal states; `applying`. | NEW `TestNextTable`: each of the 108 pairs against the table of ADR 190 decision 8, written out apart from the code. NEW `TestNextHostile`: an unknown state and an unknown event give `changeorder.ErrTransition`. |
| Agents (`changeorder.CheckAgent`) | Create and close refused for an agent; an unknown method refused. | NEW `TestCheckAgent`: each method, `changeorder.MethodExpire` included, with a person, with the kind `agent`, with an agent reference, and an unknown method. |
| Close and expiry (`changeorder.Order.Close`, `changeorder.Order.Expire`) | Reason, agent, author by stable ID, idle time, `Next`. | NEW `TestCloseHostile`: no reason, an agent, a person who is not an author, a person with the same subject but another principal ID, a terminal order, an order in `applying`. NEW `TestExpireHostile`: a write 29 days ago, an order in `applying`, a terminal order. |

Each guard has a removal test: remove the guard and its hostile test fails. The pull request body lists the guard and the test of each pair.

## Risks

- The `changeorder.Order` type grows in later changes. Each later change adds fields with its own constructor checks, so each one passes its tests alone.
- A change order stays `planning` until `change-order-plans` lands. No tag ships before that, so no user sees it.
