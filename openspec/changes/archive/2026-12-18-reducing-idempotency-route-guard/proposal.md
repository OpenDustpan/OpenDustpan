Issue: #3692.

## Why

**Persona: Site administrator.** An administrator revokes a token in maintenance mode. A route that passes `idempotency.Reducing` writes its idempotency record in maintenance mode. The stores do not check the route. A route that is not on `maintenance.ReducingRoutes` could pass `Reducing` and write in maintenance mode, and no test caught it. The shape test checks only the path shape.

## What Changes

- `HandleReducing` in `internal/api/idempotent` checks the pattern that the server mux matched (`http.Request.Pattern`) against `maintenance.ReducingRoutes`. For a pattern that is not on the list it returns `ErrNotReducingRoute`, runs nothing and writes no record. The server answers 500, so a wrong route table fails at its first keyed request and in its own test.
- The comments of both stores name this check in place of "No test checks".
- `TestHandleReducingRefusesAnOffListRoute` sends 7 hostile patterns straight to the middleware. It fails when the check is removed. `TestHandleReducingRunsAListedRoute` covers a listed route. The keyed own-token revoke test (`caller_routes_test.go`) runs the real route through the mux.

The issue proposes one helper that registers the routes. The only caller is one route, and the list is already the one source. The check makes a route outside the list impossible at run time, and the tests read the same list.

## Evidence

- Only caller: `rg -n "HandleReducing" --glob '*.go' internal pkg` finds `internal/api/server/tokens.go:609` and the method itself.
- With the check disabled, `TestHandleReducingRefusesAnOffListRoute` fails. With it, `go test -race ./internal/api/idempotent` passes.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none
