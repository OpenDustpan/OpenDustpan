## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Write the failing conformance cases of the guard in pkg/store/storetest/break_glass_other_writes.go (NEW), run by every adapter: a revoke of the grant of a break-glass account that leaves one working account is refused with ErrNoWorkingBreakGlass; the same revoke when two stay passes; a revoke that does not lower the count passes below the floor; a revoke of a grant that is not a break-glass grant never counts. Check: `go test ./internal/store/sqlite/ -run BreakGlassOtherWrites -count=1` (NEW test) fails on main.
- [x] 1.2 Add a regression case for RemovePasskey to pkg/store/storetest/break_glass_other_writes.go (lead, 2026-12-06): with exactly two working break-glass accounts, remove the only live passkey of one of them. Assert both that the error is mfa.ErrLastCredential and that the working count (the count function of the change keep-two-working-break-glass) is still two. Add a second row: the removal of one of two live passkeys passes and the count is still two. The case passes on main, and fails if leavesLive stops refusing. Do not add a count to RemovePasskey. Check: `go test ./internal/store/sqlite/ -run BreakGlassOtherWrites -count=1` runs the passkey rows and they pass.
- [x] 1.3 Write the failing HTTP tests in NEW file internal/api/server/break_glass_floor_test.go: the revoke answers 409 with principal.no-working-break-glass and writes an audit entry. The access handler calls its store directly, so the revoke has no service layer and no service test. Check: `go test ./internal/api/server/ -run '^TestBreakGlassFloorOtherWrites$' -count=1` (own top-level test, NEW) fails on main.

## 2. Build

- [x] 2.1 Call the set of the change keep-two-working-break-glass in RevokeGrant in internal/store/sqlite/access.go and internal/store/postgres/access.go, only for the grants that make a break-glass account work. Check: `go test ./internal/store/... -run BreakGlassOtherWrites -count=1` passes on sqlite and postgres.
- [x] 2.2 Not applicable (lead, 2026-12-06): RemovePasskey gets no count, because ErrLastCredential of main refuses first (design decision 5). Leave internal/store/passkeystore/passkeystore.go unchanged. Check: `git diff --stat origin/main -- internal/store/passkeystore/` is empty.
- [x] 2.3 In the doc comment of WorkingBreakGlassCounter in pkg/principal/breakglass_count.go, remove the text that says an installation-level IP allowlist must join the count. Say instead that the count does not read the IP allowlists. Check: `rg -n 'allowlist must join' pkg/principal` finds nothing.
- [x] 2.4 Map ErrNoWorkingBreakGlass to 409 with the code principal.no-working-break-glass in internal/api/server/access.go. internal/api/server/passkeys.go keeps its mapping of main. Check: `go test ./internal/api/server/ -run '^TestBreakGlassFloorOtherWrites$' -count=1` passes.
- [x] 2.5 Add the list of the guarded writes to docs/guides/break-glass-accounts.md. Say that the last live passkey of a break-glass account cannot be removed, so a passkey removal keeps the floor; add a passkey first, then remove the old one. Say that the guard does not count network reach: an IP allowlist can leave every break-glass person outside, and the way out is host recovery. Check: `make docs-lint` passes.

## 3. Side effects (computed from main)

- [x] 3.1 Confirm that the API description and the clients do not change. The route table declares 2xx answers only (`internal/api/apidesc/collect.go`, `Label.WithStatus`), and each route has one `default` error answer. Do not change the route table and do not regenerate a file. Check: `make clients-check` shows no change, and `rg -n 'principal.no-working-break-glass' internal/api/apidesc/openapi.json` finds the code in the error code list. Confirmed by: the driver's gates.

## 4. Definition of done

- [x] 4.1 Check the wiring and the audit entries. The guide walk is in person-steps (break-glass-floor-other-writes 4.1). Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only)
