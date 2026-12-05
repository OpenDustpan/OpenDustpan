## 0. Confirm against the code

- [ ] 0.1 Confirm that break-glass-disable-notice is on main, with `BreakGlassNoticeStore`, `DisableBreakGlass` and `ErrBreakGlassNeedsNotice`.
- [ ] 0.2 List each caller with `rg -n '\.DeletePrincipal\(|\.DeleteNamespacePrincipal\(|removeStoredPrincipal\(' --glob '*.go'`. Note each test that deletes a break-glass account, with its function and line. On 2026-12-05 (main 5895df5d3), the callers of `DeleteNamespacePrincipal` are `internal/api/server/namespace_principals.go:277`, `pkg/principal/namespace.go:155`, `internal/store/postgres/breakglass_prewrite_internal_test.go:145`, `internal/store/{postgres,sqlite}/trustrules_test.go`, `pkg/principal/installation_reach_test.go:194`, `pkg/principal/principaltest/breakglass_count.go:185,199`, `pkg/principal/principaltest/namespace.go:277,290` and `pkg/store/storetest/delegation_namespace.go:205,216`. The one caller of `removeStoredPrincipal` is `pkg/principal/namespace.go:129`.
- [ ] 0.3 Confirm the path that deletes a namespace and ends its break-glass accounts. On 2026-12-05 (main 5895df5d3), no such path exists: no store method or route deletes a namespace, and only `EndPrincipal` sets `deleted_at_ms`. If a path exists, stop and report it: design decision 6 binds that path, and this change does not cover it.
- [ ] 0.4 Confirm on main that the delete routes of a principal are refused in maintenance mode, and state the result. On 2026-12-05 (main 5895df5d3), by reading the code: `DELETE /api/server/principals/{id}` is not in `maintenance.ReducingRoutes()` (`pkg/maintenance/reducing.go`). The store write runs in `inTx`, which returns `maintenance.ErrInMaintenance`. The server answers 503 with `maintenance.in-maintenance` and appends a failure entry, because the audit append has no state check. Run the row of task 1.6 to confirm it.

## 1. Failing tests first

- [ ] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.deleted`.
- [ ] 1.2 `pkg/principal/principaltest/breakglass_notice.go`: rows for `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice`. Rows: commit, floor (ErrNoWorkingBreakGlass), object check, invalid notice, dedupe key held, audit entry, the delete of a disabled account, and the maintenance-mode refusal. For `DeleteNamespaceBreakGlassWithNotice` also: its two notices, a fence of another namespace and a stale fence. Rows for the plain-delete refusal of `Store.DeletePrincipal` and of `Store.DeleteNamespacePrincipal`.
- [ ] 1.2a PostgreSQL concurrency row: two working break-glass accounts of one namespace. One goroutine disables the first with `DisableBreakGlassWithNotice`. One deletes the second with `DeleteNamespaceBreakGlassWithNotice`. Run 50 rounds. After each round, at least one working account stays.
- [ ] 1.3 Adapter internal tests in both dialects: a trigger aborts the insert of the notice. The account stays, and no audit entry of the delete exists.
- [ ] 1.4 `pkg/principal/breakglass_notice_test.go`: the rows of `DeleteBreakGlass`, as for `DisableBreakGlass`. A row with a fake store that returns `maintenance.ErrInMaintenance`: the service returns it and calls no other delete. Rows with a fake store that returns a break-glass record: `DeletePrincipal` and `DeleteNamespacePrincipal` (through `removeStoredPrincipal`) each return ErrBreakGlassNeedsNotice. Rows of `DeleteNamespaceBreakGlass`: the rows of `DeleteBreakGlass`, and an account of namespace B through namespace A returns ErrNotFound with no store write.
- [ ] 1.4a NEW `pkg/principal/export_test.go` (package principal): `EndNamespacePrincipalForTest` calls `endNamespacePrincipal`. Row in `pkg/principal/breakglass_notice_test.go`: a break-glass record returns ErrBreakGlassNeedsNotice, and the fake store records no `DeleteNamespacePrincipal` call. The row fails when the check of task 2.3 is removed.
- [ ] 1.5 `pkg/maintenance` route test: the list of reducing routes holds no delete route of a principal.
- [ ] 1.6 `internal/api/server`: a break-glass delete stores one notice. A person delete stores none. Each NEW error answers 500 with its code and one failure entry. In maintenance mode, a break-glass delete answers 503 with `maintenance.in-maintenance` and one failure entry, and stores no delete and no notice. Namespace route: an account of namespace B through the route of namespace A answers 404, stores nothing and writes one failure entry.
- [ ] 1.7 Move the tests of task 0.2 that delete a break-glass account to `DeleteBreakGlassWithNotice` or `DeleteNamespaceBreakGlassWithNotice`. Each keeps its assertions.
- [ ] 1.8 `e2e/break_glass_test.go`: delete one of two accounts and read one `break-glass.deleted` notice from the outbox of @server.

## 2. Build

- [ ] 2.1 `pkg/notify/notify.go`: add `BreakGlassDeleted` and its line in `Types()`.
- [ ] 2.2 `pkg/principal`: add `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice` to the port, `NoticeAttrDeletedAt`, `DeleteBreakGlass` and `DeleteNamespaceBreakGlass`. Set the texts of the four notice errors as design decision 7 says. Update each test that asserts an old text. Find them with `rg -n 'break-glass disable notice could not be stored|cannot write the break-glass disable notice|actor of the break-glass disable is not known|disabled only with its notice' --glob '*.go' --glob '*.md'`. On 2026-12-05 (main 274625dec), this finds no hit: the code of #4775 is not on main. Run it again after task 0.1.
- [ ] 2.3 `pkg/principal/service.go` and `pkg/principal/namespace.go`: refuse a break-glass target in `DeletePrincipal`, `removeStoredPrincipal` and `endNamespacePrincipal`, each with a defense-in-depth comment.
- [ ] 2.4 Both SQL stores: add `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice`. In PostgreSQL, the second runs in `inLockedFencedAuditedTx`. In SQLite, it runs in `inFencedAuditedTx`. Refuse a break-glass row in `DeletePrincipal` and in `DeleteNamespacePrincipal`.
- [ ] 2.5 `internal/api/server/principals.go` (`deletePrincipal`): call `DeleteBreakGlass` for a break-glass target. `internal/api/server/namespace_principals.go` (`deleteNamespacePrincipal`): read the target with `GetNamespacePrincipal`, and call `DeleteNamespaceBreakGlass` for a break-glass target (design decision 9). If the failure entry of a maintenance refusal has no reason, give it the reason `maintenance.in-maintenance`.

## 3. Side effects

- [ ] 3.1 `docs/guides/break-glass-accounts.md`: name the delete notice and its recipients. Say that maintenance mode refuses the delete, and that the disable works there.
- [ ] 3.2 `docs/reference/notification-destinations-api.md`, section "Deliveries": say that a sink dedupes `break-glass.deleted` on `dedupeKey`, as for `break-glass.disabled`.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `make e2e` passes, with the step of task 1.8.
- [ ] 4.3 The pull request body holds the output of the checks.
