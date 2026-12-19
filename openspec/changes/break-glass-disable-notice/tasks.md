## 0. Confirm against the code

- [x] 0.1 Confirm `pkg/session/service.go` has `AlertStore` (line 125) and that `createWithAlert` (line 333) fails closed on a store without it. Evidence (main 287a757): `AlertStore` is at `pkg/session/service.go:125`, and `createWithAlert` checks the port at line 333.
- [x] 0.2 Confirm `internal/store/postgres/sessions.go:42` and `internal/store/sqlite/sessions.go:43` append the alert with `appendNotifications` in the transaction of the session. Evidence: `internal/store/postgres/sessions.go:58` and `internal/store/sqlite/sessions.go:62`.
- [x] 0.3 Confirm `appendNotifications` (`internal/store/postgres/notifications.go:333`, `internal/store/sqlite/notifications.go:281`) and `countWorkingBreakGlass` (`internal/store/postgres/breakglass_floor.go:123`, `internal/store/sqlite/breakglass_floor.go:228`) take the queries of a transaction.
- [x] 0.4 Confirm `DisablePrincipal` (`internal/store/postgres/principals.go:288`, `internal/store/sqlite/principals.go:307`) runs in `inRevokingTx` with `guardSiteAdministrator`.
- [x] 0.5 Confirm `pkg/notify/notify.go` has `MembershipMassRemoval` and `Types()`, and that `pkg/notify` does not import `pkg/principal`. Evidence: `MembershipMassRemoval` at `pkg/notify/notify.go:131`, `Types()` at line 140. `pkg/notify` does not import `pkg/principal`.
- [x] 0.6 Confirm `internal/api/server/principals.go` `disablePrincipal` (line 1053) calls `switchPrincipal` (line 1018), which reads the target at line 1025. Superseded: task 2.8 gave `disablePrincipal` its own body (`internal/api/server/principals.go:1167`); it reads the target through `DisableTarget` before the write.
- [x] 0.7 Confirm the change keep-two-working-break-glass is on main.
- [x] 0.8 Confirm `principal.ParseKind` (`pkg/principal/principal.go:127`) and `principal.IDPrefix` (`pkg/principal/principal.go:184`).
- [x] 0.9 Confirm `inRevokingTxOf` (`internal/store/postgres/maintenance_revocations.go:56`, `internal/store/sqlite/maintenance_revocations.go:48`) and `GetPrincipalBySubject` (`pkg/principal/store.go:55`).
- [x] 0.10 List each caller of `DisablePrincipal` with `rg -n '\.DisablePrincipal\(' --glob '*.go'`. Confirm that `internal/signinsvc/refuse.go:292` calls the store directly. Note each test that disables a break-glass account.
- [x] 0.11 Confirm the replay of `RevokedPrincipal`: `internal/store/postgres/maintenance_revocations.go:364` (replayPlan), `:483` (replayRevocations), `:526` (the kept branch) and `:573` (keptBreakGlassEntry); `internal/store/sqlite/maintenance_revocations.go:208`, `:337`, `:380` and `:432`. Confirm that the journal time `at` is the time of the original entry. Evidence: the replay calls `replayDisableNotice` (`internal/store/postgres/maintenance_revocations.go:653`, `internal/store/sqlite/maintenance_revocations.go:411`) with the journal entry. `notifystore.ReplayDisable` uses the journal time `r.At` for the dedupe key.
- [x] 0.12 Confirm that `db.New(tx)` on the transaction of `finishSwap` (`internal/store/postgres/restore.go:360`) reads and writes the restored live schema through the `search_path`. Find the `db.New(tx)` call of `finishSwap` and the replay call on main, and record their lines. A line number in this task is not evidence. Confirm that the `notifications` table is a backup table, not a control table (`pkg/backup/backup.go:243`). Evidence: `finishSwap` calls `replayRevocations` with the restore ID (`internal/store/postgres/restore.go:416`), and `notifications` is a backup table (`pkg/backup/backup.go:269`). The storetest rows of tasks 1.11 and 1.12 read the restored outbox in both dialects.
- [x] 0.13 Confirm `countWorkingBreakGlassInNamespace` (`internal/store/postgres/breakglass_floor.go:131`, `internal/store/sqlite/breakglass_floor.go:302`), `GetNamespaceID` (both generated query packages), `notify.NewNamespaceScope` (`pkg/notify/scope.go:28`) and the `Admins` rule of `pkg/notify/ports.go:565`.
- [x] 0.14 Confirm `IsBootstrap` (`internal/firstadminsvc/service.go:164`) and the fields `Admin`, `Kind` and `TokenID` of `identity.Principal` (`pkg/identity/identity.go:44`).
- [x] 0.15 Confirm the source of the restore ID: `backup.RestoreID` and `ParseRestoreID` (`pkg/backup/restore_record.go:26`, `pkg/backup/restore_operation.go:311`), and `ApplyRestoreArea` of both dialects as the production source. PostgreSQL: its `swapPlan` literal (`internal/store/postgres/restore_operation.go:842`). SQLite: its `swapPlan` literal (`internal/store/sqlite/restore_operation.go:831`), the type `swapPlan` (`internal/store/sqlite/restore.go:132`) and the call of `replayStagedRevocations` (`internal/store/sqlite/restore.go:537`). Confirm that `ApplyStaging` and `ApplyStagingKeepingAccess` have no production caller. If a production caller exists, stop and report to the PM. The known storetest row `testRestoreKeepsOneBreakGlass` replays a break-glass disable through `ApplyStaging` (`revStageAndApply`, `pkg/store/storetest/maintenance_revocations.go:1370`). It is part of this change: task 1.8 moves it to `ApplyRestoreArea`. Move in the same way each other storetest row that replays a break-glass disable through `ApplyStaging`. The known rows, checked on main (274625dec): Evidence: `ApplyRestoreArea` gives the restore ID to the replay in both dialects. `ApplyStaging` and `ApplyStagingKeepingAccess` have callers only in test suites (`pkg/backup/backuptest`, `pkg/store/storetest`). The rows of this task apply through `applyNoticeBackup` (`ApplyRestoreArea`).
  - `pkg/store/storetest/restore.go:814`, the row "replace refuses a replay that leaves one of two" of `testRestoreRefusesTooFewWorkingBreakGlass`. It disables through `disableBreakGlassForRestore` (line 1076) and applies through `ApplyStaging` (line 887). Task 1.8 moves it.
  - `pkg/store/storetest/restore.go:821`, the keep-access row "keep access allows a replay that cannot lower the kept live data". It disables through `disableBreakGlassForRestore` and applies through `ApplyStagingKeepingAccess` (line 1000). Task 1.8 moves it. The lines 814, 821, 878, 964, 1000 and 1076 are the same on main 2ed38da89.
  - Check these rows. Each disables a break-glass account through `DisablePrincipal`, and task 1.8 changes it when it must: `pkg/backup/restore_breakglass_test.go:358`, `internal/store/postgres/breakglass_prewrite_internal_test.go:128`, `pkg/principal/breakglass_test.go:57`, `:61` and `:74`, `pkg/principal/breakglass_add_test.go:430` and `pkg/principal/breakglass_guard_test.go:414`.
- [x] 0.16 Confirm whether `principals.namespace` has a foreign key to `namespaces` in both dialects (`internal/store/postgres/migrations/0168_baseline.sql:1146`, `internal/store/sqlite/migrations/0168_baseline.sql:197`). On main (checked 2026-12-05) neither baseline has this foreign key. Then a missing namespace row fails the replay only through the error of `GetNamespaceID`. Do not add a foreign key in this change. Write the result in the pull request body. Result (main 287a757): the foreign key exists now (`internal/store/postgres/migrations/0168_baseline.sql:2956`, `principals_namespace_id_fkey`). The missing-namespace fixture moves to task 5.3.
- [x] 0.17 Confirm on main that the error chain of the swap keeps the error of the replay, as the design gives it ("The error chain of the swap"). If a step formats the error with `%v`, stop and report to the PM. Evidence: `testDisableReplayWithoutID` (`pkg/store/storetest/maintenance_break_glass.go:630`) asserts `errors.Is(err, principal.ErrBreakGlassNoticeFailed)` on the error of the swap in both dialects.

## 1. Failing tests first

- [x] 1.1 `pkg/notify/notify_test.go`: `Types()` holds `break-glass.disabled`. NEW row, the second layer of design decision 17. First, the positive control: a `break-glass.disabled` notification in a valid namespace scope (`NewNamespaceScope(namespace.NewID(), "team-a")`) passes `Validate`. Then `NewNamespaceScope("", "team-a").Validate()` wraps notify.ErrInvalid, and a `break-glass.disabled` notification in that scope fails `Validate` with notify.ErrInvalid. The row fails when the `namespace.ParseID` check of `Scope.Validate` is removed.
- [x] 1.2 NEW `pkg/principal/principaltest/breakglass_notice.go`, `RunBreakGlassNoticeStore`. Rows: Done: `pkg/principal/principaltest/breakglass_notice.go` (commit with the audit changes, dedupe in both scopes, boundary, object check, disabled target, stale, unknown and disabled actors, the bootstrap rows), `testGenericDisableRefused` (one path), the floor rows of `pkg/principal/principaltest/breakglass.go` and `breakglass_count.go` (installation and namespace floor). The namespace rows use a namespace account, so the commit row checks the namespace count, the namespace copy and the change `namespace.id`.
  - Commit: the disable of one of two working accounts stores the disable, its audit entry and one notice. The notice has `working.remaining` 1.
  - Floor: the disable of the last working account is refused with ErrNoWorkingBreakGlass. No notice and no disable are stored.
  - Disabled: a disable of a disabled account is refused with ErrDisabled. No notice is stored.
  - Boundary: an invalid notice, and a notice in another scope, return notify.ErrInvalid. No disable is stored.
  - Object check: a person account is refused with ErrNotBreakGlass. Nothing is stored.
  - Dedupe: the outbox already holds the dedupe key. The result wraps ErrBreakGlassNoticeFailed. No disable is stored.
  - Audit entry: read the stored entry of the disable. It holds the changes `notice.type` `break-glass.disabled`, `notice.dedupe-key` and `working.remaining` 1.
  - One path: `Store.DisablePrincipal` of one of two working break-glass accounts returns ErrBreakGlassNeedsNotice. No disable, no audit entry and no notice are stored.
  - Namespace floor: the disable of the last working break-glass account of a namespace is refused with ErrNoWorkingBreakGlass. No notice is stored.
  - Namespace count: the disable of one of two working accounts of a namespace stores `working.remaining` 1. A working installation account does not change the count.
  - Namespace notice: the outbox of the namespace holds one notice for `Recipient{Admins: true}`, and the outbox of @server holds one. Both have the same dedupe key and the attribute `namespace.id`. The audit entry holds the change `namespace.id`.
  - Namespace dedupe: the outbox of the namespace already holds the dedupe key. The result wraps ErrBreakGlassNoticeFailed. No disable is stored.
- [x] 1.3 `internal/store/postgres` and `internal/store/sqlite`: run `RunBreakGlassNoticeStore` against each store.
- [x] 1.4 NEW adapter internal tests in both dialects, with a trigger that aborts an insert (the pattern of `failAuditInserts`, main): Done except the missing-namespace rows: `TestBreakGlassNoticeStoreRollback` (both dialects, a trigger on `notifications` and on `audit_entries`) and `TestBreakGlassNamespaceNoticeEmptyID` (both dialects, the seam `AppendBreakGlassNamespaceNoticeForTest`). The two missing-namespace rows (live and replay) now meet the foreign key of task 0.16, so they move to task 5.3.
  - The insert into the notifications table fails. The account stays enabled, no audit entry of the disable exists, and the result wraps ErrBreakGlassNoticeFailed.
  - The insert of the audit entry fails. No notice exists, and the account stays enabled.
  - The two missing-namespace rows below use a namespace that holds no row with a foreign key to `namespaces`. On main the principals, passkeys, grants and group rows (`principal_groups`, `group_members`, `group_mappings`) have no such key. The test never deletes principals, passkeys, grants or group rows. When the namespace holds rows of a table with such a key, delete only those rows first with raw SQL. Never turn off foreign-key checks globally: no `PRAGMA foreign_keys = OFF`, and no `session_replication_role`. The raw delete of the namespace row asserts that it removed exactly one row.
  - Both rows assert `errors.Is(err, namespace.ErrNotFound)`, `errors.Is(err, principal.ErrBreakGlassNoticeFailed)` and `!errors.Is(err, notify.ErrInvalid)`.
  - Live, missing namespace: seed two working break-glass accounts of a namespace. Delete the namespace row with raw SQL. Call `DisableBreakGlassWithNotice` for one account. Assert the error as above. The account stays enabled. Count with raw SQL the `break-glass.disabled` rows of the notifications table in every scope, not only @server: the count is 0. No audit entry of the disable exists.
  - Replay, missing namespace. The sequence:
    1. Seed two working break-glass accounts of a namespace.
    2. Take the backup.
    3. Enter maintenance mode.
    4. Disable one of the two accounts with `DisableBreakGlassWithNotice`. The live disable succeeds, because the live namespace row exists.
    5. Record the live outbox (every scope) and the live principals.
    6. Stage the backup on the same store, as `runBreakGlassKeepAccessCase` does (`pkg/store/storetest/restore.go:956`). The live journal of step 4 is in that store, so the replay reads it. Use a real restore ID: start and claim a restore operation on that store, as the storetest helpers `mustStartRestoreOp` and `mustClaimRestoreOp` do (`pkg/store/storetest/restore_operation.go:91`, `:103`). Do not use `newStagedRestore`: it stages into a second store.
    7. In the STAGED data, delete the namespace row with raw SQL (PostgreSQL: the staging schema of the area; SQLite: the staged file of the area).
    8. Call `ApplyRestoreArea` with that area and `backup.PlainSwap(false)` (`pkg/backup/restore_operation.go:712`). Assert the error that it returns, as above.
  - After the rollback of the replay row, assert three things. First, no notice with `actor.id` `restore-replay` or with the `restore.id` of this restore exists in any scope: count the rows with raw SQL. Second, the live outbox and the live principals equal the records of step 5. Third, no replay audit entry exists.
  - Each of the two rows must fail when the error check after `GetNamespaceID` is removed. Show this for each row in each dialect.
  - Helper, empty namespace ID: one row in each dialect, through a NEW seam in `export_test.go` (`internal/store/postgres/export_test.go`, `internal/store/sqlite/export_test.go`). The row tests the helper in a disable transaction. Seed two working break-glass accounts of a namespace. The seam runs one write transaction of the store. In it, the seam runs the disable write of one account. Then it calls `appendBreakGlassNamespaceNotice` with an empty namespace ID, the real namespace name and a valid notice. This is the case where `GetNamespaceID` fails silently: no read error and an empty ID.
  - The helper row asserts `errors.Is(err, notify.ErrInvalid)`. The account stays enabled. A raw SQL count of the `break-glass.disabled` rows of the notifications table in every scope is 0. The row fails when the `n.Validate` call in the helper is removed.
  - The helper writes no audit entry. Live, the handler writes the one audit entry of `servePrincipalChange`, with the outcome `failure`. The helper row of task 1.6 asserts it. Replay, the failed restore writes its failure entry (`pkg/backup/restore_steps.go:1115`).
- [x] 1.5 NEW `pkg/principal/breakglass_notice_test.go`. One table. The store is a fake. Rows: Done: `TestDisableActorAndCapability`, `TestDisableBreakGlassServiceGuards`, `TestDisableGrantBeforeLookup`, `TestDisableBreakGlassServiceBoundary` and `TestDisableBreakGlassPassThrough` in `pkg/principal/breakglass_notice_test.go`. The summary template holds only IDs and fixed words (`BreakGlassDisableNotice`), so no display name can reach it.
  - Boundary: an ID with no `prn-` prefix, with a `/`, and of 65 bytes. Each is refused with ErrInvalid, and the store write is not called.
  - Boundary: the caller kind `robot` is refused with ErrInvalid.
  - Boundary: an empty subject, a subject with CR or LF, and a subject of 257 bytes. Each is refused.
  - Encode: the store returns a display name with CR, LF and `<b>`. The summary equals the fixed template and holds no part of the name.
  - Object check: the store returns `BreakGlass` false. The result wraps ErrNotBreakGlass, and the store write is not called.
  - Actor: the fake store returns the record of the caller for its subject. `actor.id` is the `prn-` ID, and the summary holds no subject. A lookup error other than ErrNotFound refuses, and the store write is not called.
  - Bootstrap: `Admin` true, an empty kind, an empty `TokenID` and ErrNotFound give `actor.kind` and `actor.id` `bootstrap-token`.
  - Bootstrap refused: an empty kind with `Admin` false, an empty kind with a `TokenID`, and an empty kind with a stored record. Each returns ErrBreakGlassActorRefused, and the store write is not called.
  - Deleted record: a known kind and ErrNotFound (the record is deleted). The result is ErrBreakGlassActorRefused, and the store write is not called.
  - Namespace reach: a caller that is not an administrator and has no reach to the namespace of the account is refused by `loadGuardedPrincipal`. The store write is not called.
  - Pass-through: the store fake returns an error that wraps ErrBreakGlassNoticeFailed and namespace.ErrNotFound. `DisableBreakGlass` returns an error with both in its chain (`errors.Is` for each). The service cannot see a missing namespace row. The store rows of task 1.4 test that case.
  - `DisablePrincipal` of a break-glass target returns ErrBreakGlassNeedsNotice. The store write is not called.
  - Fail closed: a store without the port. The result wraps ErrBreakGlassNoticeUnavailable, and no write is called.
  - Limit: the success row checks one notification with the keys `principal.id`, `actor.kind`, `actor.id` and `disabled.at` only. It checks the summary, the recipients, the severity and the dedupe key.
  - `WritesBreakGlassNotice` is true for a store with the port and false for one without it.
- [x] 1.6 NEW `internal/api/server/break_glass_disable_notice_test.go`. Rows: Done: `internal/api/server/break_glass_disable_notice_test.go`. `TestBreakGlassDisableFailure` also checks the one Warn line that names the account.
  - A disable of one of two working break-glass accounts stores one notice for the administrators.
  - A refused disable stores no notice.
  - A disable of a person that is not break-glass stores no notice.
  - The read of the target fails. No disable is stored, and one failure entry exists.
  - The stored kind of the target is `robot`. The answer is 500, no disable is stored, and one failure entry has the reason `principal.invalid`.
  - The store returns each NEW error. The answer is 500 with its code. No disable is stored. One failure entry has the action `server:manage-principals` and the reason of the code. One Warn log line names the account ID.
  - Helper: the store returns an error that wraps ErrBreakGlassNoticeFailed and notify.ErrInvalid, as for a failed `appendBreakGlassNamespaceNotice`. One audit entry has the outcome `failure` and the reason `principal.break-glass-notice-failed`.
- [x] 1.7 NEW `internal/signinsvc/breakglass_disable_test.go`. The lookup is stubbed to return a break-glass account. The store fake refuses with ErrBreakGlassNeedsNotice. The sign-in is refused, and the account stays enabled. Done: `internal/signinsvc/service_test.go:1200`.
- [x] 1.8 Change these tests on main. Each store test that disables a break-glass account calls `DisableBreakGlassWithNotice` instead of `DisablePrincipal`, through a type assertion to `principal.BreakGlassNoticeStore`. Each service test calls the service method `DisableBreakGlass` instead of the service `DisablePrincipal`. A failed type assertion calls `t.Fatal`. It never calls `t.Skip`. Each test keeps its ErrNoWorkingBreakGlass assertion. Add `backup.RestoreOperations` and `backup.RestoreStaging` to `RevocationStore` (`pkg/store/storetest/maintenance_revocations.go:46`) and to `breakGlassRestoreStore` (`pkg/store/storetest/restore.go:795`). The lines are checked against main (merge-base 110918495). Done: the rows call `disableWithNotice`, `disableForReplay` or `DisableBreakGlass`, and apply through `applyNoticeBackup`. The change of lines 878 and 964 from `t.Skip` to `t.Fatal` is dropped (rewritten to match main): `TestRestoreConformance` of `pkg/store/storetest` runs the suite against an in-memory store that keeps no principals, and it fails with `t.Fatal`. Both SQL adapters run these rows and do not skip them.
  - `RevocationStore` gets a compile check. The assertions `var _ storetest.RevocationStore = (*revocationStore)(nil)` (`internal/store/postgres/postgres_test.go:2450`, `internal/store/sqlite/sqlite_test.go:1815`) then fail to compile for a store without the restore ports.
  - `breakGlassRestoreStore` gets no compile check. The suite reaches it with a runtime type assertion (`pkg/store/storetest/restore.go:874`, `:875` and `:962`). A failed assertion calls `t.Fatal`, so no row skips.
  - `pkg/principal/principaltest/breakglass.go`, `testNoWorkingBreakGlassRefused`: lines 105, 109 and 127.
  - `pkg/principal/principaltest/breakglass.go`, `testBreakGlassDisabledOrEndedDoNotCount`: lines 147 and 151.
  - `pkg/principal/principaltest/breakglass.go`, `testBreakGlassRuleIsForBreakGlassOnly`: line 176 disables `prn-1`, which is not a break-glass account. It stays on `DisablePrincipal`.
  - `pkg/principal/principaltest/breakglass.go`, `testBreakGlassParallel`: lines 254 and 255. The two calls stay parallel through the barrier of the file, and `assertOneRefused` still accepts ErrNoWorkingBreakGlass. On main cdaf189a4, the barrier is `runParallel`. PR #4814 renames it to `RunParallelWrites`, with the same `principal.Store` argument. Use the name that main has when the build starts.
  - `pkg/principal/principaltest/breakglass.go`, `testBreakGlassParallelDelete`: line 274. It stays parallel with the delete, through the same barrier.
  - `pkg/principal/principaltest/breakglass.go`, `testBreakGlassParallelNamespaceDelete`, only if PR #4814 is on main: each `DisablePrincipal` call of its `disable` helper calls `DisableBreakGlassWithNotice`. Its namespace delete stays on `DeleteNamespacePrincipal`. On main cdaf189a4, this function does not exist.
  - `pkg/principal/principaltest/breakglass_count.go`, `LastBreakGlassOfNamespaceRefused`: lines 183, 192 and 197. These are namespace accounts.
  - `pkg/principal/principaltest/breakglass_count.go`, `countDisabled`: line 609.
  - `pkg/store/storetest/maintenance_break_glass.go`, `testBreakGlassInMaintenance`: lines 41 and 47.
  - `pkg/store/storetest/maintenance_break_glass.go`, `testRestoreKeepsOneBreakGlass`: line 92. It also restores through the durable restore operation: `ApplyRestoreArea` with a staging area of a real restore ID, as `newStagedRestore` does (`pkg/store/storetest/restore_staging.go:50`). It does not use `revStageAndApply` (line 98). Add the assertion: the restored outbox holds exactly one `break-glass.disabled` notice, for `prn-bg-a`, and no notice for the kept `prn-bg-b`.
  - `pkg/store/storetest/restore.go`, `testRestoreRefusesTooFewWorkingBreakGlass`: the row at line 814. `disableBreakGlassForRestore` (line 1069, the disable at line 1076) calls `DisableBreakGlassWithNotice`. The row applies through `ApplyRestoreArea` with a staging area of a real restore ID, not through `ApplyStaging` (line 887). It keeps its ErrNoWorkingBreakGlass assertion.
  - `pkg/store/storetest/restore.go`, the keep-access row at line 821, "keep access allows a replay that cannot lower the kept live data". It replays a break-glass disable through `ApplyStagingKeepingAccess` (line 1000), which gives no restore ID. It applies through `ApplyRestoreArea` with `backup.PlainSwap(true)` and a staging area of a real restore ID instead.
  - `pkg/store/storetest/restore.go`, lines 878 (`runBreakGlassRestoreCase`) and 964 (`runBreakGlassKeepAccessCase`): change `t.Skip` to `t.Fatal`.
  - The service tests call the service `DisableBreakGlass`: `pkg/principal/breakglass_test.go` lines 57, 61 and 74, and `pkg/principal/breakglass_guard_test.go` line 414. The fake store of these tests meets `principal.BreakGlassNoticeStore`. `pkg/principal/breakglass_add_test.go` line 430 calls the store directly, so it calls `DisableBreakGlassWithNotice`.
  - The rows that task 0.15 names, when they disable a break-glass account.
  - Any other test that task 0.10 finds.
- [x] 1.9 `pkg/dustpan`: a test of `newServerHandler` with a principal store that does not meet the port. One Warn log line exists. Done: `pkg/dustpan/breakglass_notice_warn_internal_test.go` tests `warnNoBreakGlassNotice`, which `newServerHandler` calls.
- [x] 1.10 `e2e/break_glass_test.go`, in `runNoWorkingBreakGlassOnStore`. Disable one of two accounts. Then read the outbox of @server with `ServerRecords` (main). It holds one notification of type `break-glass.disabled` for the account. The seeded accounts of `SeedBreakGlass` have no passkey and no hardware key, so `working.remaining` is 0 (rewritten to match main). After the refused disable of the last account, no second notification exists. Done: `checkDisableNotices`.
- [x] 1.11 `pkg/store/storetest/maintenance_break_glass.go`, NEW row: enter maintenance mode and call `DisableBreakGlassWithNotice` for one of two working accounts. The disable, its audit entry and one notice are stored. This shows that `appendNotifications` commits in the `inRevokingTxOf` transaction in maintenance mode. Done: `testBreakGlassInMaintenance`.
- [x] 1.12 `pkg/store/storetest/maintenance_break_glass.go`, NEW row: take a backup, enter maintenance mode, disable one of two working accounts with notice, restore the backup, and read the restored outbox. The row restores through the durable restore operation: `ApplyRestoreArea` with a staging area of a real restore ID. It holds exactly one `break-glass.disabled` notice for the account, with the original dedupe key, the actor `restore-replay`, the working count after the replay, `restore.id` (the ID of the restore operation) and `journal.id` (the ID of the journal entry). The replay audit entry has the changes `restore.id` and `journal.id` with the same values. Add a row for a namespace account: one notice in each of the two scopes. The namespace copy has the scope ID (`Scope.ID()`) of the namespace of the account. Each of the two notices has `restore.id`, `journal.id` and `namespace.id`. This row also restores through `ApplyRestoreArea` with a real restore ID. Done: `testRestoreKeepsOneBreakGlass` and the scope rows of `pkg/store/storetest/maintenance_break_glass.go`.
- [x] 1.13 Adapter tests in both dialects: a replay of a break-glass disable with an empty restore ID, and with an ID that `ParseRestoreID` refuses. Each fails, and no notice and no replay entry is stored. Done: `TestReplayDisableIdentity` (`internal/store/notifystore/disable_test.go`) and `testDisableReplayWithoutID` in both dialects.
- [x] 1.14 `pkg/store/storetest/maintenance_break_glass.go`, NEW row: take a backup first. Then disable one of two working accounts with notice in maintenance mode. Then restore that backup through `ApplyStaging`. The restore fails, because `ApplyStaging` gives no restore ID. The live principals and the live outbox are the same as before the restore. Done: `testDisableReplayWithoutID`.

## 2. Build

- [x] 2.1 Add the NEW const `BreakGlassDisabled` to `pkg/notify/notify.go` and to `Types()`.
- [x] 2.2 `pkg/principal`: add the NEW port `BreakGlassNoticeStore`, the errors `ErrNotBreakGlass`, `ErrBreakGlassNoticeFailed`, `ErrBreakGlassNoticeUnavailable`, `ErrBreakGlassNeedsNotice` and `ErrBreakGlassActorRefused`, the attribute keys and the fixed actors, as the design gives them.
- [x] 2.3 `pkg/principal/breakglass_notice.go`: add `DisableBreakGlass` and `WritesBreakGlassNotice`, as the design gives them. `DisableBreakGlass` calls `loadGuardedPrincipal` and has the explicit bootstrap check of design decision 16.
- [x] 2.4 `pkg/principal/service.go`, `DisablePrincipal` (line 457): after `loadGuardedPrincipal`, refuse a break-glass target with ErrBreakGlassNeedsNotice. Add a defense-in-depth comment that names the store and the handler as the other layers.
- [x] 2.5 `internal/store/postgres/principals.go`: add `DisableBreakGlassWithNotice` and the helper `appendBreakGlassNamespaceNotice` of design decision 17. Use `inRevokingTxOf`, and add the three audit changes in its function. Reuse `guardSiteAdministrator`, the disable logic of `DisablePrincipal`, `countWorkingBreakGlass`, `countWorkingBreakGlassInNamespace`, `GetNamespaceID` and `appendNotifications`. For a namespace account, append the second notice in the scope of the namespace. Wrap an error of the helper with ErrBreakGlassNoticeFailed. Done: `internal/store/postgres/breakglass_notice.go`. The removal test of `n.Validate` is `TestBreakGlassNamespaceNoticeEmptyID`. The removal tests of the check after `GetNamespaceID` move to task 5.3 with their rows.
  - Removal tests: the helper row of task 1.4 fails when `n.Validate` is removed. The two missing-namespace rows of task 1.4 fail when the error check after `GetNamespaceID` is removed.
  - Denial-entry test: the helper row of task 1.6 asserts the one failure entry with the reason `principal.break-glass-notice-failed`.
- [x] 2.6 `internal/store/postgres/principals.go`, `DisablePrincipal` (line 288): read the row at the start of the transaction, and refuse a break-glass row with ErrBreakGlassNeedsNotice. Add a defense-in-depth comment that names the service and the handler as the other layers.
- [x] 2.7 `internal/store/sqlite/principals.go`: the same as tasks 2.5 and 2.6 (`DisablePrincipal` at line 307). Done: `internal/store/sqlite/breakglass_notice.go` and `internal/store/sqlite/principals.go`.
- [x] 2.7a `internal/store/postgres/maintenance_revocations.go` and `internal/store/sqlite/maintenance_revocations.go`: when the replay of a `RevokedPrincipal` entry changes a break-glass row, append one `break-glass.disabled` notice in the replay transaction, as design decision 18 gives it. Give the restore ID from the swap to the replay in both dialects. SQLite: add the field `restore backup.RestoreID` to `swapPlan` (`internal/store/sqlite/restore.go:132`). Set it from `a.Restore` in `ApplyRestoreArea` (`internal/store/sqlite/restore_operation.go:831`). Give it through `swapStaged`, `fenceStagedFile` and `applyStagedFence` to `replayStagedRevocations`. PostgreSQL: the same field, set in `ApplyRestoreArea` (`internal/store/postgres/restore_operation.go:842`). Add `restore.id` and `journal.id` to the notice and to the replay audit entry. Parse the restore ID before the append, with a defense-in-depth comment. Removal test: each adapter row of task 1.13 fails when the `ParseRestoreID` call before the append is removed. Show this in each dialect. Failure-entry test: a NEW row in `pkg/backup` with a store fake whose `ApplyRestoreArea` returns the error of a refused restore ID. The restore fails and writes its failure entry (`pkg/backup/restore_steps.go:1115`). For a namespace account, the replay also builds and appends the namespace copy with `appendBreakGlassNamespaceNotice` of task 2.5, in the replay transaction. SQLite calls it with `db.New(tx)`, the `q` of `replayRevocations` (`internal/store/sqlite/maintenance_revocations.go:343`). PostgreSQL calls it with `db.New(tx)` on the transaction of `finishSwap`. Done: `replayDisableNotice` in both dialects.
- [x] 2.8 `internal/api/server/principals.go`, `disablePrincipal`: give it its own body, and keep `switchPrincipal` for the enable. Read the target and parse its kind before the store write. Refuse a failed read and an unknown kind. Call `DisableBreakGlass` for a break-glass target and `DisablePrincipal` for any other target.
- [x] 2.9 `internal/api/server/principals.go`: `classifyDisable` maps the three NEW notice errors to their codes. It maps ErrNotBreakGlass, ErrBreakGlassNeedsNotice and ErrBreakGlassActorRefused to `principal.break-glass-notice-refused`.
- [x] 2.10 `internal/api/server/audit.go`, `refusalReason` (line 57): map the three NEW errors to their codes, and the unknown kind to `principal.invalid`.
- [x] 2.11 Add the three NEW codes `principal.break-glass-notice-failed`, `principal.break-glass-notice-refused` and `principal.break-glass-notice-unavailable` to `internal/errcode/catalog_principal.go`, with their specs.
- [x] 2.12 `pkg/dustpan/area_installation.go`, `newServerHandler`: write the one Warn line of the design when `in.principals.WritesBreakGlassNotice()` is false.

## 3. Side effects

- [x] 3.1 `docs/guides/break-glass-accounts.md`: name the notice, its recipients and where to read it. Say "namespace" where the text means a namespace account, and name the namespace copy of the notice. Name the notice that a restore replays. Name the refusal when the notice cannot be stored, and the Warn line at startup.
- [x] 3.2 Run `make generate`. The three NEW codes change `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`. Commit the output of the generators. Never edit these files by hand.
- [x] 3.3 `docs/reference/notification-destinations-api.md`, section "Deliveries": say that a sink dedupes on `dedupeKey`, not on the notification ID only. Say that a restore can deliver a notice again: the restored outbox can hold a notice that a sink got before, and the replay can append a notice with a new ID and the same dedupe key. Name the attributes `restore.id` and `journal.id` of a replayed notice.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings.
- [ ] 4.2 `go test -race -timeout 60m ./pkg/principal/... ./internal/signinsvc/... ./pkg/store/... ./internal/store/postgres/... ./internal/store/sqlite/... ./internal/api/server/... ./pkg/notify/... ./pkg/dustpan/...` passes.
- [ ] 4.3 `make e2e` passes, with the step of task 1.10.
- [ ] 4.4 The pull request body holds the output of the checks.

## 5. Scope and outstanding checks

This change covers manual disable, automatic expiry and restore replay.
Only a change from enabled to disabled produces a notice.
A task that combines implementation with missing evidence stays open.

The HTTP gate checks the installation action before dispatch. The service
checks grant reach before the target lookup and again on the write path.
The SQL transaction checks the actor record, target, floor and scope.
Authentication, proof checks and grant decisions occur outside that
transaction. A credential or grant can expire or be revoked between
the decision and commit. The store does not receive a fresh proof.
The transaction queues notices. Delivery uses the existing outbox worker.


- [x] 5.1 Reconcile design decision 13 with temporary administrator expiry. Both stores
  use `DisablePrincipalForExpiry` and replay `RevokedTempAdmin` separately from
  `RevokedPrincipal`. The current expiry tests require the disable when another
  account is enabled. Keep the existing floor, revocation and retry behavior.
- [x] 5.2 Resolve the service principal for `temp-admin-expiry` from the
  housekeeping catalog for the scheduled sweep, expiry on use and the host
  sweep. Keep audit attribution. Cover failed inserts, denied use, retry and
  replay with the original dedupe key in both stores.
- [ ] 5.3 Update the missing namespace fixture of 1.4. Both baselines now have a
  foreign key from `principals.namespace_id` to `namespaces.id`. Keep the foreign
  key enabled. Verify the stored ID, including after a rename or name reuse.
- [x] 5.4 Check the complete bootstrap identity against the current Done: `principal.IsBootstrapIdentity` is the one definition, and `firstadminsvc.IsBootstrap` calls it. The write transaction checks the bootstrap subject, no token, no job, no principal kind and no IdP subject again (`notifystore.CheckActor`, hostile table `TestCheckActorHostile`, conformance rows "bootstrap commit", "lookalike bootstrap", "bootstrap with token", "bootstrap with IdP subject", "unknown actor"). Grant reach and proof stay outside the transaction, as section 5 states.
  `firstadminsvc.IsBootstrap`. Check the actor, grant reach, namespace and proof
  at the write. Document any interval between the checks and the commit.
- [x] 5.5 Give each scope copy a distinct notification ID. Both adapters check
  notification IDs across all scopes. Keep the same dedupe key in both scopes.
  Prove rollback when the second append fails.

### Expiry regression checks

The test from a59685a1e runs in `testBreakGlassSweepNotice` with the
current scoped outbox fixture. The host case uses the same checks.
`testExpiryRetry` forces an insert failure through the authentication
decorator and the sweep. The next use retries the transaction. The
credential stays denied. The audit log and outbox each gain one entry.

```sh
go test -timeout 60m -count=1 ./internal/store/sqlite ./internal/store/postgres -run 'TestRevocationConformance/.*(sweep_disables|expiry)'
```
