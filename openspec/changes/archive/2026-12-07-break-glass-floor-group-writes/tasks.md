## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Confirm that NewBreakGlassWrite of the change break-glass-floor-other-writes is on main. Check: the pull request body lists the differences, or says that there are none. Confirmed by: pull request 4894 (section Differences from task 0.1).

## 1. Failing tests first

- [x] 1.1 Write the failing conformance cases of the guard in pkg/store/storetest/break_glass_group_writes.go (NEW), run by every adapter, in a table: a removal of a break-glass member from the group that gives the grant, when it leaves one working account, is refused with ErrNoWorkingBreakGlass and the membership stays; the same removal when two stay passes; a deletion of that group when it leaves one working account is refused and the group, its memberships and its grants stay; a removal from a group with no admin-role grant never counts; a removal below the floor that does not lower the count passes; a group with the role admin on namespace A changes no count of namespace B; two parallel removals when three working accounts exist commit at most one. Check: `go test ./internal/store/sqlite/ -run BreakGlassGroupWrites -count=1` (NEW test) fails on main.
- [x] 1.2 Write the failing HTTP tests in NEW file internal/api/server/break_glass_group_floor_test.go: DELETE of a member and DELETE of a group answer 409 with principal.no-working-break-glass and write an audit entry; the same writes answer 204 when two working accounts stay. Check: `go test ./internal/api/server/ -run '^TestBreakGlassFloorGroupWrites$' -count=1` (NEW) fails on main.
- [x] 1.3 Write a service test in pkg/principal: with a store that returns ErrNoWorkingBreakGlass, DeleteGroup and RemoveMember return it unchanged. Check: `go test ./pkg/principal/ -run '^TestGroupWritesKeepBreakGlassRefusal$' -count=1` passes.

## 2. Build

- [x] 2.1 In DeleteGroup and RemoveMember of internal/store/sqlite/principals.go and internal/store/postgres/principals.go, read the current admin-role grants and the active break-glass members of the group in the transaction, and call NewBreakGlassWrite and Enforce before and after the write for each affected scope. Keep guardSiteAdministrator. Check: `go test ./internal/store/sqlite/ -run BreakGlassGroupWrites -count=1` passes, and `go test -timeout 60m ./internal/store/postgres/ -run BreakGlassGroupWrites -count=1` passes (PostgreSQL test packages run one at a time).
- [x] 2.2 Add ErrNoWorkingBreakGlass to the doc of Store, DeleteGroup and RemoveMember in pkg/principal/store.go. Check: `rg -n 'ErrNoWorkingBreakGlass' pkg/principal/store.go` finds four lines: the doc of Store, DeleteGroup and RemoveMember, and the doc of DisablePrincipal, which had the sentinel before this change. Confirmed by: pull request 4894 (merge 234dbcc6b).
- [x] 2.3 Add the removal of a member from a group and the deletion of a group to the list of the guarded writes in docs/guides/break-glass-accounts.md. Say that a direct grant to each break-glass account avoids a refusal on a group write. Check: `make docs-lint` passes.

## 3. Side effects (computed from main)

- [x] 3.1 Confirm that the API description and the clients do not change, and that internal/api/server/principals.go keeps its mapping of the sentinel. Check: `make clients-check` shows no change, and `git diff --stat origin/main -- internal/api/apidesc/` is empty. Confirmed by: `git diff --stat 234dbcc6b^1 234dbcc6b -- internal/api/apidesc/` is empty on the merge of pull request 4894, and internal/api/server/principals.go still maps the sentinel (lines 532 and 1439).

## 4. Definition of done

- [x] 4.1 Check the wiring, the audit entries and the usability walk-through. Check: `make check` passes with zero findings. Confirmed by: CI (green on the merge of pull request 4894, 234dbcc6b)
