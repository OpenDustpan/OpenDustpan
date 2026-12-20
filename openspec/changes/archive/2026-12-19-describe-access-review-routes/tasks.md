## 1. Move and describe

- [x] 1.1 Move the five access-review export routes under `/api/dustpan/v1/` and remove them from the not-moved list.
- [x] 1.2 Add a label for each route: operation ID, tag, object kind, query parameters and the page schema.
- [x] 1.3 Read only the declared query names in the export (`cursor` and `limit`, no `prefix`).
- [x] 1.4 Regenerate the API description with `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`.

## 2. Callers

- [x] 2.1 Use the new paths in the docs, the e2e steps, the e2e coverage list and the unit tests.
- [x] 2.2 Set the pattern on the requests of the route test, as the mux does, so that a resolver reads the declared query names.

## 3. Check

- [x] 3.1 A unit test observes a success answer of the collection export.
- [x] 3.2 `TestEveryRouteHasOneClass`, `TestAPIDescriptionDrift` and `make clients-check` pass.
- [x] 3.3 `make test-changed` passes.
