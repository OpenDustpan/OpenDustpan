## 0. Confirm against the code

- [ ] 0.1 Confirm `pkg/session/service.go` has `AlertStore` (line 125) and that `createWithAlert` (line 333) fails closed on a store without it.
- [ ] 0.2 Confirm `internal/store/postgres/sessions.go:42` and `internal/store/sqlite/sessions.go:43` append the alert with `appendNotifications` in the transaction of the session.
- [ ] 0.3 Confirm `appendNotifications` (`internal/store/postgres/notifications.go:333`, `internal/store/sqlite/notifications.go:281`) and `countWorkingBreakGlass` (`internal/store/postgres/breakglass_floor.go:123`, `internal/store/sqlite/breakglass_floor.go:228`) take the queries of a transaction.
- [ ] 0.4 Confirm `DisablePrincipal` (`internal/store/postgres/principals.go:288`, `internal/store/sqlite/principals.go:307`) runs in `inRevokingTx` with `guardSiteAdministrator`.
- [ ] 0.5 Confirm `pkg/notify/notify.go` has `MembershipMassRemoval` and `Types()`, and that `pkg/notify` does not import `pkg/principal`.
- [ ] 0.6 Confirm `internal/api/server/principals.go` `disablePrincipal` (line 1053) calls `switchPrincipal` (line 1018), which reads the target at line 1025.
- [ ] 0.7 Confirm the change keep-two-working-break-glass is on main.
- [ ] 0.8 Confirm `principal.ParseKind` (`pkg/principal/principal.go:127`) and `principal.IDPrefix` (`pkg/principal/principal.go:184`).
- [ ] 0.9 Confirm `inRevokingTxOf` (`internal/store/postgres/maintenance_revocations.go:56`, `internal/store/sqlite/maintenance_revocations.go:48`) and `GetPrincipalBySubject` (`pkg/principal/store.go:55`).
- [ ] 0.10 List each caller of `DisablePrincipal` with `rg -n '\.DisablePrincipal\(' --glob '*.go'`. Confirm that `internal/signinsvc/refuse.go:292` calls the store directly. Note each test that disables a break-glass account.

## 1. Failing tests first

- [ ] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.disabled`.
- [ ] 1.2 NEW `pkg/principal/principaltest/breakglass_notice.go`, `RunBreakGlassNoticeStore`. Rows:
  - Commit: the disable of one of two working accounts stores the disable, its audit entry and one notice. The notice has `working.remaining` 1.
  - Floor: the disable of the last working account is refused with ErrNoWorkingBreakGlass. No notice and no disable are stored.
  - Disabled: a disable of a disabled account is refused with ErrDisabled. No notice is stored.
  - Boundary: an invalid notice, and a notice in another scope, return notify.ErrInvalid. No disable is stored.
  - Object check: a person account is refused with ErrNotBreakGlass. Nothing is stored.
  - Dedupe: the outbox already holds the dedupe key. The result wraps ErrBreakGlassNoticeFailed. No disable is stored.
  - Audit entry: read the stored entry of the disable. It holds the changes `notice.type` `break-glass.disabled`, `notice.dedupe-key` and `working.remaining` 1.
  - One path: `Store.DisablePrincipal` of one of two working break-glass accounts returns ErrBreakGlassNeedsNotice. No disable, no audit entry and no notice are stored.
- [ ] 1.3 `internal/store/postgres` and `internal/store/sqlite`: run `RunBreakGlassNoticeStore` against each store.
- [ ] 1.4 NEW adapter internal tests in both dialects, with a trigger that aborts an insert (the pattern of `failAuditInserts`, main):
  - The insert into the notifications table fails. The account stays enabled, no audit entry of the disable exists, and the result wraps ErrBreakGlassNoticeFailed.
  - The insert of the audit entry fails. No notice exists, and the account stays enabled.
- [ ] 1.5 NEW `pkg/principal/breakglass_notice_test.go`. One table. The store is a fake. Rows:
  - Boundary: an ID with no `prn-` prefix, with a `/`, and of 65 bytes. Each is refused with ErrInvalid, and the store write is not called.
  - Boundary: the caller kind `robot` is refused. The empty caller kind gives `unknown`.
  - Boundary: an empty subject, a subject with CR or LF, and a subject of 257 bytes. Each is refused.
  - Encode: the store returns a display name with CR, LF and `<b>`. The summary equals the fixed template and holds no part of the name.
  - Object check: the store returns `BreakGlass` false. The result wraps ErrNotBreakGlass, and the store write is not called.
  - Actor: the fake store returns the record of the caller for its subject. `actor.id` is the `prn-` ID, and the summary holds no subject. An empty kind with ErrNotFound gives `unknown`. A lookup error refuses.
  - `DisablePrincipal` of a break-glass target returns ErrBreakGlassNeedsNotice. The store write is not called.
  - Fail closed: a store without the port. The result wraps ErrBreakGlassNoticeUnavailable, and no write is called.
  - Limit: the success row checks one notification with the keys `principal.id`, `actor.kind`, `actor.id` and `disabled.at` only. It checks the summary, the recipients, the severity and the dedupe key.
  - `WritesBreakGlassNotice` is true for a store with the port and false for one without it.
- [ ] 1.6 NEW `internal/api/server/break_glass_disable_notice_test.go`. Rows:
  - A disable of one of two working break-glass accounts stores one notice for the administrators.
  - A refused disable stores no notice.
  - A disable of a person that is not break-glass stores no notice.
  - The read of the target fails. No disable is stored, and one failure entry exists.
  - The stored kind of the target is `robot`. The answer is 500, no disable is stored, and one failure entry has the reason `principal.invalid`.
  - The store returns each NEW error. The answer is 500 with its code. No disable is stored. One failure entry has the action `server:manage-principals` and the reason of the code. One Warn log line names the account ID.
- [ ] 1.7 NEW `internal/signinsvc/breakglass_disable_test.go`. The lookup is stubbed to return a break-glass account. The store fake refuses with ErrBreakGlassNeedsNotice. The sign-in is refused, and the account stays enabled.
- [ ] 1.8 Change the tests from task 0.10 that disable a break-glass account with `DisablePrincipal`. They call `DisableBreakGlassWithNotice` instead. Candidates: `pkg/principal/principaltest/breakglass.go`, `pkg/principal/principaltest/breakglass_count.go` and `pkg/store/storetest/maintenance_break_glass.go`.
- [ ] 1.9 `pkg/dustpan`: a test of `newServerHandler` with a principal store that does not meet the port. One Warn log line exists.
- [ ] 1.10 `e2e/break_glass_test.go`, in `runNoWorkingBreakGlassOnStore`. Disable one of two accounts. Then read the outbox of @server with `readServerRecords` (main). It holds one notification of type `break-glass.disabled` with `working.remaining` 1. After the refused disable of the last account, no second notification exists.

## 2. Build

- [ ] 2.1 Add the NEW const `BreakGlassDisabled` to `pkg/notify/notify.go` and to `Types()`.
- [ ] 2.2 `pkg/principal`: add the NEW port `BreakGlassNoticeStore`, the errors `ErrNotBreakGlass`, `ErrBreakGlassNoticeFailed` and `ErrBreakGlassNoticeUnavailable`, and the attribute keys, as the design gives them.
- [ ] 2.3 `pkg/principal/service.go`: add `DisableBreakGlass` and `WritesBreakGlassNotice`, as the design gives them.
- [ ] 2.4 `pkg/principal/service.go`, `DisablePrincipal` (line 457): after `loadGuardedPrincipal`, refuse a break-glass target with ErrBreakGlassNeedsNotice. Add a defense-in-depth comment that names the store and the handler as the other layers.
- [ ] 2.5 `internal/store/postgres/principals.go`: add `DisableBreakGlassWithNotice`. Use `inRevokingTxOf`, and add the three audit changes in its function. Reuse `guardSiteAdministrator`, the disable logic of `DisablePrincipal`, `countWorkingBreakGlass` and `appendNotifications`.
- [ ] 2.6 `internal/store/postgres/principals.go`, `DisablePrincipal` (line 288): read the row at the start of the transaction, and refuse a break-glass row with ErrBreakGlassNeedsNotice. Add a defense-in-depth comment that names the service and the handler as the other layers.
- [ ] 2.7 `internal/store/sqlite/principals.go`: the same as tasks 2.5 and 2.6 (`DisablePrincipal` at line 307).
- [ ] 2.8 `internal/api/server/principals.go`, `disablePrincipal`: give it its own body, and keep `switchPrincipal` for the enable. Read the target and parse its kind before the store write. Refuse a failed read and an unknown kind. Call `DisableBreakGlass` for a break-glass target and `DisablePrincipal` for any other target.
- [ ] 2.9 `internal/api/server/principals.go`: `classifyBreakGlass` (line 1382) maps the three NEW notice errors to their codes. It maps ErrBreakGlassNeedsNotice to `principal.break-glass-notice-refused`.
- [ ] 2.10 `internal/api/server/audit.go`, `refusalReason` (line 57): map the three NEW errors to their codes, and the unknown kind to `principal.invalid`.
- [ ] 2.11 Add the three NEW codes `principal.break-glass-notice-failed`, `principal.break-glass-notice-refused` and `principal.break-glass-notice-unavailable` to `internal/errcode/catalog_principal.go`, with their specs.
- [ ] 2.12 `pkg/dustpan/area_installation.go`, `newServerHandler`: write the one Warn line of the design when `in.principals.WritesBreakGlassNotice()` is false.

## 3. Side effects

- [ ] 3.1 `docs/guides/break-glass-accounts.md`: name the notice, its recipients and where to read it. Name the refusal when the notice cannot be stored, and the Warn line at startup.
- [ ] 3.2 Run `make generate`. The three NEW codes change `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`. Commit the output of the generators. Never edit these files by hand.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `go test -race -timeout 60m ./pkg/principal/... ./internal/signinsvc/... ./pkg/store/... ./internal/store/postgres/... ./internal/store/sqlite/... ./internal/api/server/... ./pkg/notify/... ./pkg/dustpan/...` passes.
- [ ] 4.3 `make e2e` passes, with the step of task 1.10.
- [ ] 4.4 The pull request body holds the output of the checks.
