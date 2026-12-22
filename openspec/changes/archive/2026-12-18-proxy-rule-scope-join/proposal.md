---
version: 1
---

Issue: #3549.

## Why

**Persona: namespace administrator.** An administrator saves a proxy rule set on the namespace and another on a unit. The proxy of each job of the unit joins the two sets. The save must refuse two sets that the proxy cannot join, so that a save that answers 200 never makes every proxy session of the unit fail.

Fault on main (3ce8086):

1. `PUT .../proxy-rules` on the namespace and `PUT .../units/{unit_id}/proxy-rules` each check their own document only. Both save `{"rules":[{"id":"a",...}]}` with 200.
2. `GET .../units/{unit_id}/proxy-rules` and `.../rendered` concatenate the two sets in `jobproxysvc.Joined` and show both rules.
3. The proxy session joins the sets with `jobproxy.Join` (`internal/proxysessionsvc/proxysessionsvc.go` `render`), which refuses an ID that two sets use and two modes for one host and port. Each session of the unit fails with `rules-not-renderable`.

## What Changes

- A save checks the set against the stored sets of the other scope with `jobproxy.Join`, in the order of the proxy session (the namespace set first): for a unit, the set of its namespace; for the namespace, the set of each of its units. A conflict answers 422 `request.body-invalid`. The message names the proxy rule and the other scope.
- Two layers run the check, each alone: the service before the write (`jobproxysvc.Service.Put`), and the store in the transaction of the write, after the fence check locks the namespace (`rulestore.RuleStore.Put`, new sentinel `rulestore.ErrScopeConflict`). A save of the namespace and a save of a unit cannot both store sets that conflict.
- The port gets `ListUnits(ctx, ns)`: the stored set of each unit of a namespace, in unit ID order. Both SQL adapters implement it with one new query; the conformance suite covers it.
- The handler writes a denied audit entry for a refused save of this kind: the refusal rests on stored state, not on the request alone.
- The joined read (`Joined`, `Rendered`) uses `jobproxy.Join` too. Stored sets that cannot be joined fail closed with 500 (`jobproxysvc.ErrNotJoinable`), as a stored set that does not parse does. So the reads and the proxy session use one join, and an ID names one rule. That also removes the wrong scope label of `render` for an ID in two scopes.

Upgrade path: none. No tag shipped (ADR 72).

## ADR check

- **ADR 330 decision 4:** "The proxy rule sets of the scopes of a unit are joined." Not owner-tagged. `docs/adr/INDEX.md` lists no change of ADR 330 that changes decision 4. Effect: the save and the read now use the same join as the proxy session. Conflict: none.
- **ADR 250 (security code):** check at the boundary, fail closed, write each denial to the audit log. Effect: the check runs in the service and in the store, a read of sets that cannot be joined fails closed, and a refused save writes a denied entry. Conflict: none.
- **ADR 72:** no upgrade code for a shape that no tag shipped. `git tag` on main lists no tag. Conflict: none.

## Open questions

none

Considered:

- Refuse at save, or render one rule? The issue allows both. Refusal at save keeps one rule per ID and per host and port, as `jobproxy.Join` documents; a silent choice of one rule would be a hidden rule.
- Race between a namespace save and a unit save: the store check runs inside the fenced transaction, which locks the namespace row (PostgreSQL `GetFailoverVersionForUpdate`; SQLite writes are serial).
