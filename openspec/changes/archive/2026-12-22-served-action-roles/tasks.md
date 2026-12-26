## 1. Tests

- [x] 1.1 Add `TestEveryRouteActionHasAHolder` and `TestRouteHolderCheckFailsOnAMutation` in `pkg/dustpan/route_roles_test.go`. Check: the first one fails on main with 13 routes.
- [x] 1.2 Add `pkg/access/served_action_roles_test.go`: the holders of the four actions, and the scope of each grant. Check: `go test ./pkg/access`.
- [x] 1.3 Add `e2e/role_holder_routes_test.go`: four persons with a role call the routes. Check: `go test -tags e2e -run TestRoleHoldersReachBlueprintsAndModelConnection ./e2e`.

## 2. Code

- [x] 2.1 Add `blueprint:publish` and `blueprint:retire` to the catalog of `pkg/identity/identity.go`. Check: `go test ./pkg/identity`.
- [x] 2.2 Classify the four actions in `pkg/access/access.go`, and give `blueprint:read` to each role with `unit:read` in `pkg/access/roles.go`. Check: 1.1 and 1.2 pass.

## 3. Docs

- [x] 3.1 Update `docs/guides/roles-and-grants.md`, `docs/guides/principals-and-groups.md`, `docs/guides/agent-connection.md`, `docs/guides/publish-a-blueprint.md` and `docs/reference/self-service-api.md`. Check: `make docs-lint`.
