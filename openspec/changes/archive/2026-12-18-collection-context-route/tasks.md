## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" at its file and function on main. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add `internal/api/objectcontext/collection_hostile_test.go` (NEW) and `collection_fake_test.go` (NEW): the round trip, the stable ID on the authorization object, hostile names, damaged rows, no collection service, and the 403 with its denied audit entry. Check: `go test -race ./internal/api/objectcontext/` passes; on main the routes answer 404 for every request.

## 2. Implementation

- [x] 2.1 Add the rows, labels and resolver in `internal/api/objectcontext/routes.go`, `operations.go` and `target.go`. Guard removal tests: removing the name check fails `TestCollectionContextHostilePaths` (the store gets a read); removing the namespace, name or ID check of the row fails `TestCollectionContextRefusesDamagedRows`; removing `WithCollectionID` fails `TestCollectionContextNamesTheStableID`; removing the nil service check or the not-found mapping fails `TestCollectionContextWithoutCollectionService` or `TestCollectionContextHostilePaths`. Denial entry: `TestCollectionContextNeedsTheSetAction` reads the denied entry. Check: the mutation table in the pull request body.
- [x] 2.2 Classify `collection:set-context` in `pkg/access/access.go` (family data) and `pkg/access/roles.go` (maintainer), and remove it from the unclassified table in `pkg/access/access_test.go`. Check: `go test ./pkg/access/...` passes.
- [x] 2.3 Regenerate `internal/api/apidesc/openapi.json` with `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`, and the clients with `make clients-generate`. Check: `go test ./pkg/dustpan -run TestAPIDescriptionGolden` passes.

## 3. Docs

- [x] 3.1 Update `docs/guides/context.md` and `docs/reference/inventory-api.md`. Check: `make docs-lint` passes.

## 4. Definition of done

- [x] 4.1 Add the collection steps to the context scenario in `e2e/context_test.go`: set the owners of the collection of the unit that the real CLI made, read them, read them from the unit, clear them, and an unknown collection. Check: `go test -tags e2e -run 'TestCLIs/tofu' ./e2e/` passes on SQLite and PostgreSQL.
- [x] 4.2 Usability check: the guide section runs as written against the e2e server. Check: the e2e steps follow the section.
- [x] 4.3 `make check` reports zero findings. Confirmed by: CI.
