## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. failing tests first

- [x] 1.1 Failing fact tests in NEW pkg/gate/pathfacts_test.go for touches, only, an empty list, a missing list and paths that are not clean. Check: `go test ./pkg/gate/ -run TestPathSet -count=1`
- [x] 1.2 Failing validation tests in NEW pkg/gate/pathset_test.go for count, ID grammar, glob grammar and size caps, through `PathSet.Validate` (NEW), and in the conformance case `path-set-fields-must-be-valid` of the store. Check: `go test ./pkg/gate/ -run TestPathSetValidation -count=1`
- [x] 1.3 Failing authorization tests in NEW internal/api/server/gate_pathsets_test.go with 403 and denial audit. Check: `go test ./internal/api/server/ -run TestPathSetRoutesAuthorization -count=1`
- [x] 1.4 Failing truncation tests in pkg/gate/facts_test.go that mark path facts unavailable. Check: `go test ./pkg/gate/ -run "TestPathSetTruncation|TestChangedPathsTruncation" -count=1`
  - [x] Test the producer with an incomplete path list and stale touches and only entries. No producer on main computes path facts from paths.changed. The document.truncated marker records later size limits. TestPathSetTruncation checks Cedar with supplied facts only.
- [x] 1.5 Failing race tests in the conformance suite of the store for one ID at two scopes (`concurrent-path-set-shadow`) and for a gate save against the delete of the path set that it reads (`concurrent-path-set-read-delete`). The case `unit-deleted-scope-not-found` of main covers a save at a deleted scope. Check: `go test ./internal/store/sqlite -run TestGateConformance/cases/concurrent -count=1`
- [x] 1.6 Failing encoding tests in pkg/gate/pathfacts_test.go for hostile pattern text and traversal paths. Check: `go test ./pkg/gate/ -run TestPathSetHostileInput -count=1`

## 2. implementation

- [x] 2.1 Implement the matching and the facts in NEW pkg/gate/pathfacts.go, and the save of a gate that reads a path set in NEW pkg/gate/pathreads.go. The store exists on main. Check: `go test ./pkg/gate/... -count=1`
- [x] 2.2 Wire the new path set routes at each scope with authorization actions and audit entries. Declare them in the route table of the adapter package (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` then writes internal/api/apidesc/openapi.json; never edit it by hand) and write the adapter in NEW internal/api/server/gate_pathsets.go. Check: `go test ./internal/api/server/ -run PathSet -count=1`
- [x] 2.3 Add glob samples to docs/reference/gate-config-api.md that a test in pkg/gate/pathfacts_test.go runs. Check: `go test ./pkg/gate/ -run TestPathSetGlobSamples -count=1`
- [ ] 2.4 Write the producer of the group paths, which reads the changed paths of a job from the Git host, and register it. Its errors give a warning in the record. Check: a test of the producer and one evaluation of `change.planned` with a path set.

## 3. Side effects (computed from main)

- [x] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. definition of done

- [x] 4.1 E2E step: with a fresh sign-in, make, list, read, replace and delete a path set at each scope level, and read one with an access token. Check: `make e2e E2E_FOCUS=TestPathSetRoutes`.
- [ ] 4.3 E2E step: check the facts for one file of the network module. BLOCKED by `evaluate-gates-on-pulumi-jobs`: no decision point with the group paths runs on main, so no route shows the facts. Check: `make e2e`.
- [ ] 4.2 Wiring, route, docs page and usability check from the docs page alone. Check: `make check`. Confirmed by: CI (the agent runs the fast checks only).
