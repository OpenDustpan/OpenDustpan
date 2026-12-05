## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add store tests of the paged read of NamespacesWithList at 200 names and one past it, and at 1001 namespaces, in `internal/store/sqlite/ipallow_test.go` and `internal/store/postgres/ipallow_test.go`. Check: `go test -timeout 60m ./internal/store/sqlite ./internal/store/postgres -run NamespacesWithList -count=1`
- [ ] 1.2 SECURITY. Make NamespacesWithList read one page of at most 200 names (default 50) in `internal/store/sqlite/ipallow.go:45` and `internal/store/postgres/ipallow.go:43`, and change the port in `pkg/ipallow/ipallow.go`. Remove `MaxNamespacesWithList` and `ErrTooManyLists`. Regenerate `internal/db` with `make generate`. Check: `go test -timeout 60m ./internal/store/sqlite ./internal/store/postgres ./pkg/ipallow -count=1`
- [ ] 1.3 SECURITY. Make the gate read every page in `pkg/ipallow/gate.go:189 (func Gate.refusedNamespaces)` and fail closed on any page error. Check: `go test ./pkg/ipallow -count=1`
- [ ] 1.4 SECURITY. Hostile test: a gate whose NamespacesWithList fails on the second page returns an error and no scope. Test name TestGateFailsClosedOnPageError in `pkg/ipallow/gate_list_test.go`. Check: `go test ./pkg/ipallow -run TestGateFailsClosedOnPageError -count=1`
- [ ] 1.5 SECURITY. Hostile test: a namespace name with SQL text in the excluded names of the namespace list changes no other row, on sqlite and postgres. Test name TestPageNamespacesHostileLeftOut in the NEW files `internal/store/sqlite/namespace_page_hostile_test.go` and `internal/store/postgres/namespace_page_hostile_test.go`. Check: `go test -timeout 60m ./internal/store/sqlite ./internal/store/postgres -run TestPageNamespacesHostileLeftOut -count=1`
- [ ] 1.6 SECURITY. Hostile test: the namespace list from a refused address leaves out the refused namespace on each page, with and without a cursor, and answers an error when the gate read fails. Test name TestNamespaceListFromRefusedAddress in the NEW file `internal/api/server/namespaces_list_refused_test.go`. Check: `go test ./internal/api/server -run TestNamespaceListFromRefusedAddress -count=1`
- [ ] 1.7 SECURITY. Hostile test: a read of deleted units from a refused address leaves out no namespace by the excluded names; the gated check refuses each object of the refused namespace. Test name TestExclusionsOnlyOnNamespaceList in the NEW file `internal/api/server/exclusions_scope_test.go`. Check: `go test ./internal/api/server -run TestExclusionsOnlyOnNamespaceList -count=1`

## 2. Side effects (computed from main)

- [ ] 2.1 Set the round-trip budgets of the namespace list in `internal/servertest/roundtrips_test.go`. Check: the named file changes in the same pull request

## 3. Definition of done

- [ ] 3.1 Run the e2e step with an access token against GET /api/server/namespaces from a refused address, update the docs page, run the usability check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
