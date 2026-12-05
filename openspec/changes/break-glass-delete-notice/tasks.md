## 0. Confirm against the code

- [ ] 0.1 Confirm that break-glass-disable-notice is on main, with `BreakGlassNoticeStore`, `DisableBreakGlass` and the replay notice.
- [ ] 0.2 List each caller of `DeletePrincipal` with `rg -n '\.DeletePrincipal\(' --glob '*.go'`. Note each test that deletes a break-glass account. Name its function and line.
- [ ] 0.3 Confirm how the revocation journal records a delete in maintenance mode, and how the restore replays it (`internal/store/postgres/maintenance_revocations.go`, `internal/store/sqlite/maintenance_revocations.go`).

## 1. Failing tests first

- [ ] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.deleted`.
- [ ] 1.2 `pkg/principal/principaltest/breakglass_notice.go`: rows for `DeleteBreakGlassWithNotice`: commit, floor (ErrNoWorkingBreakGlass), object check, invalid notice, dedupe key held, audit entry, a namespace account with its two notices, and the plain-delete refusal.
- [ ] 1.3 Adapter internal tests in both dialects: a trigger aborts the insert of the notice. The account stays, and no audit entry of the delete exists.
- [ ] 1.4 `pkg/principal/breakglass_notice_test.go`: the rows of `DeleteBreakGlass`, as for `DisableBreakGlass`. A plain `DeletePrincipal` and `endNamespacePrincipal` of a break-glass target return ErrBreakGlassNeedsNotice.
- [ ] 1.5 `pkg/store/storetest/maintenance_break_glass.go`: delete in maintenance mode, restore, and expect exactly one `break-glass.deleted` notice in the restored outbox.
- [ ] 1.6 `internal/api/server`: a break-glass delete stores one notice; a person delete stores none; each NEW error answers 500 with its code and one failure entry.
- [ ] 1.7 Move the tests of task 0.2 to `DeleteBreakGlassWithNotice`. Each keeps its assertions.
- [ ] 1.8 `e2e/break_glass_test.go`: delete one of two accounts and read one `break-glass.deleted` notice from the outbox of @server.

## 2. Build

- [ ] 2.1 `pkg/notify/notify.go`: add `BreakGlassDeleted` and its line in `Types()`.
- [ ] 2.2 `pkg/principal`: add `DeleteBreakGlassWithNotice` to the port, `NoticeAttrDeletedAt`, and `DeleteBreakGlass`.
- [ ] 2.3 `pkg/principal/service.go` and `pkg/principal/namespace.go`: refuse a break-glass target in `DeletePrincipal` and `endNamespacePrincipal`, with a defense-in-depth comment.
- [ ] 2.4 Both SQL stores: add `DeleteBreakGlassWithNotice`, refuse a break-glass row in `DeletePrincipal`, and append the notice in the replay of a delete.
- [ ] 2.5 `internal/api/server/principals.go`, `deletePrincipal`: call `DeleteBreakGlass` for a break-glass target.

## 3. Side effects

- [ ] 3.1 `docs/guides/break-glass-accounts.md`: name the delete notice and its recipients.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `make e2e` passes, with the step of task 1.8.
- [ ] 4.3 The pull request body holds the output of the checks.
