---
version: 3
---

Issue: #1993.

## Problem

The list of the HTTP routes that only reduce access is exported from the SDK package `pkg/maintenance`. It holds the `METHOD /path` strings of internal HTTP adapters, which the SDK port closure does not reach. Its doc says that it is "the only list" that the gate, the journal kinds and the route tests read. In production, two places read it: the maintenance gate of the runner management API and the idempotency middleware of the reducing routes. For the installation API, the store transaction of each method decides the behavior in maintenance mode. A person who adds a route to the list can think that the route now works in maintenance mode. The tests check only one direction: a store method that moves to the control path with no list entry passes.

## Evidence

- The list is exported from the SDK. Proof: `pkg/maintenance/reducing.go` on main, `func ReducingRoutes() []ReducingRoute`; `internal/tools/sdksurface/api.txt` lists both names.
- Production readers. Proof: `rg -n 'maintenance.ReducingRoutes' --glob '!*_test.go'` on main answers `internal/api/idempotent/idempotent.go:213` and `pkg/dustpan/maintenance.go:87` (and two comments in the store idempotency files).
- One direction only. Proof: `internal/api/server/revocations_test.go` on main checks that each listed installation route answers success in maintenance mode, and that each route with the shape of a reduction is listed. No test fails when a write route that is not on the list answers success in maintenance mode.

## Decisions

- Move `ReducingRoute` and `ReducingRoutes` to the new internal package `internal/reducingroute` as `Route` and `Routes`. The journal kinds (`Revoked...` and `Kinds`) stay in `pkg/maintenance`.
- The doc says which code reads the list in production, and that the store transaction decides the behavior of the installation API.
- Add the converse test `TestControlPathWritesAreOnTheList`: each write route of the installation API that answers success in maintenance mode is on the list, or is named in a table with its reason.
- No change of behavior. The list keeps the same entries.

Out of scope:

- The behavior of any route in maintenance mode.

## ADR check

- ADR 272 (the SDK surface): a name that the port closure does not reach is not exported from `pkg/`. This change removes two such names. No conflict.
- ADR 38 (online restore in maintenance mode): the reducing routes keep working in maintenance mode. The change keeps the entries and the gate. No conflict.

## Open questions

none

Considered: the name of the package (the issue asks for internal, next to the gate; the gate is in `pkg/dustpan`, a public package, so the list goes to its own internal package that the gate and the middleware import); a change of the entries (none: the test of each direction passes on the same entries).
