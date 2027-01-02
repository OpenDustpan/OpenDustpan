---
version: 1
---

Issue: #5456.

## Why

**Persona: operator and developer.** An operator needs idle change orders to leave the open list without manual cleanup. A developer needs the expiry time in the API to mean that the server will act on it, and needs a revoked housekeeping grant to stop that action only in the affected namespace.

The user path is:

1. **API.** A developer reads `expiresAt`, then gets the change order after the hourly reconcile and sees state `expired` with an empty `expiresAt`.
2. **API.** An operator lists the built-in principal `housekeeping:changeorder-expiry` and its stored namespace grant, then revokes that grant. The next reconcile leaves the namespace's orders unchanged and writes a `denied` audit entry.
3. **Docs.** The change-order guide explains the 30-day idle timeout, the hourly schedule, the applying exception, and the grant that controls expiry.

Errors and the command that helps:

| Error | Meaning | Command that helps |
| --- | --- | --- |
| The order remains open after `expiresAt` | It saw a newer write, is `applying`, or its namespace grant is revoked or undecided. | `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}` and `GET /api/audit/entries?organization={namespace}` |
| The audit entry has outcome `denied` | `housekeeping:changeorder-expiry` lacks `changeorder:expire` on that namespace, or the server could not decide the grant. | `GET /api/dustpan/v1/namespaces/{namespace}/access-review?subject=principal:prn-housekeeping-changeorder-expiry` |

Evidence on main: `pkg/changeorder/agent.go` implements `Order.Expire`, both SQL adapters implement `ExpireChangeOrder`, and `docs/reference/change-orders-api.md` says that no schedule ends an idle order. `pkg/dustpan/schedules.go` has no `changeorder.reconcile` entry. The removed implementation in PR #5426 used the server instance ID and had no stored grant or authorization check; issue #5456 explicitly rejects that actor.

## What Changes

- Add the built-in service principal `housekeeping:changeorder-expiry`, the namespace role `housekeeping-changeorder-expiry`, and the single action `changeorder:expire`.
- Write the stored role grant and its audit entry in each namespace-creation transaction. An operator can list, audit, and revoke it like the other housekeeping grants.
- Add an expirer that pages through nonterminal orders. Immediately before each store expiry it authorizes `changeorder:expire` on the namespace as that principal. A refusal or authorizer error stops that namespace for the rest of the run and appends one `denied` entry; other namespaces continue.
- Expire only orders that pass `Order.Expire` at the run time. The store checks the current version and idle time again in its transaction. Each successful expiry appends one `changeorder:expire` audit entry with the housekeeping subject in that same transaction.
- Wire the durable schedule and kind `changeorder.reconcile`, version 1, every hour, through `pkg/dustpan`, with JSON run output and hostile schedule tests.
- Update the user documentation, housekeeping lists, SQLite and PostgreSQL baselines, SDK surface snapshot, and end-to-end coverage.

Out of scope: plan, review, approval, apply, and `ObserveJob` recovery. ADR 190 decision 12 also assigns lost `changeorder.sync` recovery to this schedule name; issue #5456 approves only the idle-expiry portion, so this change does not claim that the other portion is implemented.

## Usability

The API keeps the existing response shape. `expiresAt` remains the end of the current idle timeout, not a guarantee for an `applying` order or an order with a newer write. The guide gives the audit and access-review commands for a refused expiry. No new endpoint or CLI command is needed.

## ADR check

**ADR 190: Change orders: an object above jobs** (decision 12 is not owner-tagged).

- Decision: 12. Changed by: ADR 222, 225, 299, 300, 344, 365 and 401 as listed in `docs/adr/INDEX.md`. Current rule: ADR 190 with ADR 222, 225, 299, 300, 344, 365, 401.
- Quote: "A change order that is not terminal and that sees no write for 30 days ends `expired` (`changeorder.DefaultIdleTimeout`). The schedule `changeorder.reconcile` runs each hour."
- Effect: implements the idle-expiry portion and keeps the store's transition checks. The lost-sync portion remains outside issue #5456. Conflict: none.

**ADR 196: Change order ports, errors, fences and conformance suites** (not owner-tagged).

- Decisions: 6 and 7. Changed by: ADR 222 and 230. Current rule: ADR 196 with ADR 222, 230.
- Quote: "The store checks the namespace fence and appends the audit entries in the transaction of each write." and "The schedule `changeorder.reconcile` runs each hour."
- Effect: the expirer supplies the fence and one entry to the existing store port; both adapters keep their transactional conformance tests. Conflict: none.

**ADR 370, ADR 394, ADR 433 and ADR 467: housekeeping identity and grants** (owner-tagged decisions in ADR 370 and ADR 394).

- Changed by: ADR 394 changes ADR 370 decision 3; ADR 467 extends ADR 370 decision 2; ADR 433 changes ADR 394 decision 1. Current rule: ADR 370 with ADR 394, 467; ADR 394 with ADR 433; ADR 433.
- Quotes: "Each housekeeping purpose has its own built-in service principal"; "Each sweep has its own narrow action"; "Each new housekeeping purpose that acts inside a namespace adds its own namespace role."
- Effect: one new principal, one namespace role, one action, and one stored grant per namespace. The principal acts only in the server with credential kind `server`. Conflict: none.

**ADR 72: Scale out on one database with durable operations** (not owner-tagged).

- Decision: 3. Changed by: ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298 and 449. Current rule: ADR 72 with those ADRs.
- Quote: "A schedule is a row."
- Effect: the hourly reconcile uses the existing durable schedule and kind ports. Conflict: none.

**ADR 250: Defense in depth for security code** (not owner-tagged).

- Decisions: 3 and 4. Changed by: ADR 382 and 396. Current rule: ADR 250 with ADR 382, 396.
- Quote: "The test sends hostile input directly to that layer, as if every other layer had failed."
- Effect: `design.md` names the hostile test and guard-removal evidence for each layer. Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request** (not owner-tagged).

- Decision: 1. Changed by: ADR 315. Current rule: ADR 214 with ADR 315.
- Quote: "Docs in the same pull request."
- Effect: the change-order and housekeeping documentation lands here. Conflict: none.

## Open questions

Open questions: none. The issue chooses the actor, action, schedule name, interval, idle timeout, denial behavior, transactional audit behavior, and acceptance criteria. The purpose and role names follow the existing `changeorder` vocabulary. No new API endpoint, setting, dependency, or owner decision is needed.
