Issue: #4100.

Roadmap: the change order core of ADR 190, the base of each change order feature. Decisions: ADR 190 decisions 1, 2, 3, 4, 7, 8, 12, 14; ADR 196 decisions 1 and 10.

## Why

**Persona: developer, and the platform engineer who builds on the core.** A developer wants one record for a change to many units of one namespace. The record holds the units, the state and who created it. Today no change order exists on main. Seven OpenSpec changes depend on the core, and each says that no change builds it yet.

This change is the first of a stack of three:

1. `change-order-core` (this change): the domain values of the NEW package `internal/changeorder`, the table of transitions, the rules of agents and the sentinel errors.
2. `change-order-core-store`: the store port, its conformance suite with a reference adapter in memory, and the SQLite and PostgreSQL adapters.
3. `change-order-core-api`: the actions, the service, the routes, the audit entries, the expiry schedule, the e2e test and the docs page.

The user path this change must make work:

1. **Library.** The service builds a NEW `changeorder.Order` with the NEW `changeorder.NewOrder`. The constructor refuses a bad title, a too long description, an empty unit list, a duplicate unit and a unit of another namespace.
2. **Library.** A caller asks the NEW `changeorder.Next` for each event. A pair that the table does not allow gives the NEW `changeorder.ErrTransition`, and each event on a terminal state gives the NEW `changeorder.ErrFinished`.
3. **Library.** The service calls the NEW `changeorder.CheckAgent` before each write. An agent that creates or closes a change order gets the NEW `changeorder.ErrAgentDenied`.

Errors the person may hit: none in this change. The values and the table return sentinel errors. The HTTP status of each sentinel comes in `change-order-core-api` (ADR 197 decision 5).

Evidence for the claims above:

- No package `internal/changeorder` exists on main. Proof: `rg -l 'package changeorder' --type go .` gives no file.
- Main names the change order only as a decision point and a review mode. Proof: `pkg/gate/gate_test.go:30` (`changeorder.review`) and `pkg/reviewrequest/reviewrequest.go:68` (`ModeNoChangeOrders`).
- The consumers wait for the core. Proof: `rg -n 'no OpenSpec change builds it yet' openspec/changes` lists `run-all-on-runner-fanout-plan-apply-jobs`, `run-all-on-runner-dependency-gated-apply`, `failure-in-one-unit` and `record-names-cause`.

## Location (ADR 272)

ADR 272 decision 4 says: "A package is SDK only when it is `pkg/dustpan`, when it declares a type that the port closure reaches, or when it is the conformance suite of a port that the closure reaches. Any other package moves to `internal/`." Its consequences say: "A package returns to `pkg/` in the pull request that makes `NewServer` take its port." This change has no port, so `make sdk-surface` refuses a package `pkg/changeorder` that no type of `pkg/dustpan` reaches. The values land in `internal/changeorder`. The change `change-order-core-store` adds the port `changeorder.Store` to the store ports of `pkg/dustpan` and moves the package to `pkg/changeorder` in the same pull request.

## What Changes

- NEW package `internal/changeorder` with the NEW types `changeorder.ID` (prefix `cho-`), `changeorder.Order`, `changeorder.Revision`, `changeorder.State`, `changeorder.Event`, `changeorder.Actor` and `changeorder.Closure`.
- NEW constructor `changeorder.NewOrder` and NEW `changeorder.NewRevision`. Each value has unexported fields, so an order with a bad field cannot exist.
- NEW `changeorder.Next`: the one table of transitions of ADR 190 decision 8, with all nine states.
- NEW sentinel errors of ADR 196 decision 1 that the core uses: `ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrTransition`, `ErrFinished`, `ErrApplying`, `ErrLimit`, `ErrReasonRequired`, `ErrNotAuthor`, `ErrAgentDenied`.
- NEW `changeorder.CheckAgent` with the rows of ADR 196 decision 10 for the methods of this stack.
- NEW constants of ADR 190 decision 12 and ADR 197 decision 8: `MaxOpenPerNamespace` (1,000), `MaxOpenPerUnit` (16), `MaxRevisions` (100), `MaxUnits` (100), `DefaultIdleTimeout` (30 days). Two NEW bounds limit the text that the audit log keeps: `MaxReason` (1,000 characters of a close reason) and `MaxSubject` (300 bytes of the subject of an actor).
- NEW method `changeorder.Order.Close` and NEW method `changeorder.Order.Expire`: each applies `Next`, checks the author or the idle time, and returns the new value.
- `.golangci.yml`: `internal/changeorder` joins the `domain` list of depguard, and a NEW rule refuses an import of (read only) `pkg/job` in it (ADR 190 decision 1).

Out of scope:

- The store port and the SQL adapters (the NEW change `change-order-core-store`).
- Plan revisions after revision 1, plan jobs, the attach, the observation of jobs, and the durable operations of plans and syncs (ADR 191, ADR 190 decisions 5, 6, 9, 11, 15). They come in the NEW change `change-order-plans`. Until then, a change order stays `planning` and expires after `DefaultIdleTimeout`.
- Reviews, signatures, requirements, `Approved` and the binding levels (ADR 192, ADR 225, ADR 299 decisions 9 to 12). They come in the NEW change `change-order-reviews`.
- Threads, replies, drafts and redaction (ADR 193, ADR 198). The agent rows of `CheckAgent` for drafts and replies come with them.
- The apply request and its durable operation. They come in the NEW change `change-order-apply`.
- Policy, analysis, the review view and the cause diff (ADR 194, ADR 195, ADR 222 to ADR 230).
- History, blame and retention (ADR 198). The merge queue and the Git host (ADR 299).
- The agent draft of ADR 344. ADR 344 says that the refusal of `Create` by an agent stays until a later ADR.

Depends on: none.

## Usability

Where the path still costs the person time or surprises them:

- A change order stays `planning` until `change-order-plans` lands. The docs page of `change-order-core-api` says so in one line.
- `NewOrder` names the first bad field in its error, so a script author sees which field to fix.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The unit reference with its stable unit ID. (`pkg/identity/identity.go:1740 (Object.UnitID)`)
- The agent kind of a principal. (`pkg/identity/identity.go:91 (KindAgent)`)
- The check that a principal acts as a person. (`pkg/identity/identity.go:136 (Principal.ActsAsPerson)`)
- The change order as a decision point only. (`pkg/gate/gate_test.go:30`)

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 190: Change orders: one reviewed change across many units** (owner-tagged: decisions marked (owner); ADRs 191 to 198 give the parts).

- Decisions that apply: 1 (current), 2 (current), 3 (current), 4 (changed), 7 (current), 8 (current), 12 (changed), 14 (changed).
- Changed by: ADR 222; ADR 225 changes decisions 6 and 7; ADR 299 changes decisions 4, 9, 10, 12 and 14; ADR 300 changes decision 10; ADR 344 changes decision 14; ADR 365 refines decision 10; ADR 401 extends decision 3 and changes decision 10. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365, 401.
- Quote: "A change order (`changeorder.Order`) has an ID with the prefix `cho-`, a namespace, a title (1 to 200 characters), a description (at most 16 KiB of Markdown)"
- Quote: "A unit of another namespace fails with `changeorder.ErrInvalid`. Each plan revision holds 1 to 100 units, and each unit one time."
- Quote: "`changeorder.Next` is the only place that decides a transition."
- Quote: "A namespace has at most 1,000 change orders that are not terminal. A unit is in at most 16 of them."
- Effect: The constructor and `Next` hold these rules. The limits are constants here, and `change-order-core-store` checks them in the transaction. In this change the authors are the creator only, because no attach exists yet.
- Conflict: none.

**ADR 344: An agent drafts a change order, and a person confirms it** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The code and the suite that refuse `Create` by an agent (`changeorder.ErrAgentDenied`) change only when that later ADR lands."
- Quote: "It does not attach a plan, approve, request changes, reject or close."
- Effect: `CheckAgent` refuses `Create` and `Close` by an agent.
- Conflict: none.

**ADR 196: Change order ports, errors, fences and conformance suites** (not owner-tagged).

- Decisions that apply: 1 (changed), 10 (current).
- Changed by: ADR 222 changes decisions 1 and 5; ADR 230 changes decisions 1 and 5. Chain to the end: ADR 222, ADR 230.
- Current rule: this ADR, with ADR 222, 230.
- Quote: "`changeorder.CheckAgent` holds the rule of ADR 190 decision 14"
- Quote: "| `Create`, `Attach`, `Resolve`, `Reopen`, `StartApply`, `Close` | `ErrAgentDenied` |"
- Effect: This change adds the sentinels that the core uses and the agent rows of create and close. The gate errors of ADR 222 and ADR 230 are not in this change.
- Conflict: none.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: The constructor, `Next` and `CheckAgent` each refuse hostile input alone, with their own hostile tables.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Can the core ship without plan revisions? Yes. A change order holds revision 1 with its units in `planning`. `change-order-plans` adds the plan jobs.
- Who is an author in this change? The creator only. ADR 190 decision 4 adds each principal that attaches a revision, and `Attach` comes in `change-order-plans`.
- Does `internal/changeorder` import (read only) `pkg/job`? No. ADR 190 decision 1 forbids it, and depguard checks it.
- Does `Order` hold reviews and threads now? No. Each later change adds its own fields with its own constructor checks.
- Does an agent create a change order? No. ADR 344 keeps the refusal until a later ADR.

Drafted by the PM from ADR 190 and ADR 196.
