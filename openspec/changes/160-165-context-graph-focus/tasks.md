## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing server test for GET unit focus with neighbor bounds and folds in NEW file `internal/api/inventory/focus_routes_test.go`. Check: BLOCKED by NEW focus route and EdgeReader adapter; test will call NEW GET focus route with access token and gate unit:read once wired.

## 2. Build

- [ ] 2.1 Add the NEW graph `EdgeReader` adapter (port `graph.EdgeReader` at `pkg/graph/graph.go:183`) in NEW file `internal/api/inventory/edge_reader.go`. It reads through the existing `dependency.Store` methods `Dependents` and `Sources`, one call for each unit and hop, and cuts the answer to `limit+1` edges in the adapter. No interface changes. Cost: one query for each unit for each hop. Check: `graphtest.RunEdgeReader` passes on the adapter and a table test covers the window limit and the cross-namespace edge.
- [ ] 2.2 Wire the NEW focus route `GET /api/inventory/namespaces/{namespace}/units/{tool}/{unit_id}/graph/focus` in the route table of `internal/api/inventory` with authorization and limits, and write the handler in NEW file `internal/api/inventory/focus_handlers.go`. The existing context routes are not changed. Declare the route in the route table (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` then writes `internal/api/apidesc/openapi.json`; never edit it by hand). Check: route tests assert the NEW focus route with `unit:read`, the 404 and the limit behavior.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Add e2e step for context read and focus on one stack and one workspace in NEW file e2e/context_focus_test.go. Check: BLOCKED by NEW focus route; e2e will call GET /api/dustpan/v1/namespaces/{}/units/{}/context with personal token plus NEW focus route once wired.
- [ ] 4.2 Write docs page for context and focus in NEW file docs/guides/context-and-focus.md. Check: Docs page shows context and focus calls with exact output. `make docs-lint` passes on each edited guide.
- [ ] 4.3 Run usability check from docs page alone plus full checks. Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only)
