## Context

The change break-glass-disable-notice gives the disable of a break-glass account a notice that commits with it. A delete removes the same recovery path. The lead decided on 2026-12-05 that a delete also sends a notice. This design reuses the port, the checks and the notice shape of the disable notice.

## Decisions

1. **Same port.** `principal.BreakGlassNoticeStore` gets two NEW methods: `DeleteBreakGlassWithNotice` for an account of the installation, and `DeleteNamespaceBreakGlassWithNotice` for an account of a namespace. A store that meets the port meets all its methods.
2. **Same notice shape.** The type is `break-glass.deleted`. The recipients, the scopes, the summary template, the actor rules and the dedupe rules are those of the disable notice.
3. **One transaction.** The store writes the delete, its audit entry and the notice in one transaction. For an installation account, the store runs the body `endRecordTx` (main) through `inAuditedTxOf` (main), with no fence. For a namespace account, PostgreSQL uses a NEW helper `inLockedFencedAuditedTxOf`: `inLockedFencedAuditedTx` (main) with an `*audit.Entry` that fn may change, and that it checks again after fn, as `inAuditedTxOf` (main) does. It takes the advisory lock of @server first, then the namespace row of the fence, and checks the fence. The disable with notice of break-glass-disable-notice runs under the same lock of @server, so a parallel disable and delete cannot both pass the floor. SQLite uses `inFencedAuditedTx` (main): its IMMEDIATE transaction holds the write lock of the database. Each writer checks the floor before it appends its notice. The append takes the row of `notification_sequences` FOR UPDATE, so the other order serializes the writers by that row lock, and the concurrency row passes without the fix. A PostgreSQL conformance row runs a disable and a delete in parallel with `principaltest.RunParallelWrites` and the PostgreSQL `WriteHolder` (task 1.2a). Only the PostgreSQL run proves the fix: SQLite write transactions are serial. Exactly one is refused with ErrNoWorkingBreakGlass, and one working account stays. The audit entry of the delete carries the changes `notice.type`, `notice.dedupe-key`, `working.remaining` and, for a namespace account, `namespace.id`, as the disable entry of break-glass-disable-notice does. For an installation account, the store uses `inAuditedTxOf` (main) so that fn can add them.
4. **One path.** Only `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice` delete a break-glass account. These refuse a break-glass target with `ErrBreakGlassNeedsNotice`, and each refusal is its own layer:
   - `Service.DeletePrincipal` (pkg/principal/service.go).
   - `Service.removeStoredPrincipal` (pkg/principal/service.go), which `Service.DeleteNamespacePrincipal` calls.
   - `endNamespacePrincipal` (pkg/principal/namespace.go).
   - `Store.DeletePrincipal`, in each dialect. It reads the row in its transaction.
   - `Store.DeleteNamespacePrincipal`, in each dialect. It reads the row in its fenced transaction.
5. **Maintenance mode.** The delete of a break-glass account is refused in maintenance mode with `maintenance.ErrInMaintenance` (main). The server answers 503 with the code `maintenance.in-maintenance` and writes one failure audit entry with the reason `maintenance.in-maintenance`. As on main, that write is best effort: a failed write is logged and does not change the answer. No delete, no notice and no journal entry is stored. The delete route stays off `maintenance.ReducingRoutes()`, so the revocation journal gets no new kind. The operator uses the disable, which works in maintenance mode.
6. **Namespace delete.** A change that adds a namespace delete must add the `break-glass.deleted` notices for the break-glass accounts that it ends.
7. **Error text.** The four notice errors come from break-glass-disable-notice (#4775). This change sets text that fits a disable and a delete:
   - `ErrBreakGlassNeedsNotice`: from "a break-glass account is disabled only with its notice" to "a break-glass account is disabled or deleted only with its notice". Its doc comment names the three methods that may disable or delete a break-glass account: `DisableBreakGlassWithNotice`, `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice`.
   - `ErrBreakGlassNoticeFailed`: from "the break-glass disable notice could not be stored" to "the break-glass notice could not be stored".
   - `ErrBreakGlassNoticeUnavailable`: from "the store cannot write the break-glass disable notice" to "the store cannot write the break-glass notice".
   - `ErrBreakGlassActorRefused`: from "the actor of the break-glass disable is not known" to "the actor of the break-glass change is not known".

   - The doc comment of `ErrBreakGlassNoticeUnavailable`: from "reports a store that cannot write the disable and the notice in one transaction" to "reports a store that cannot write the disable or the delete and its notice in one transaction".
   - The startup Warn line in `newServerHandler` (`pkg/dustpan/area_installation.go`): from "break-glass disable notice: the principal store cannot write the notice in the transaction of the disable, so each disable of a break-glass account is refused" to "break-glass notice: the principal store cannot write the notice in the transaction of the change, so each disable and each delete of a break-glass account is refused".

   - The doc comment of `ErrBreakGlassNeedsNotice`: from "reports a plain disable of a break-glass account. Only DisableBreakGlassWithNotice disables one." to "reports a plain disable or delete of a break-glass account. Only DisableBreakGlassWithNotice, DeleteBreakGlassWithNotice and DeleteNamespaceBreakGlassWithNotice disable or delete one."

   #4775 keeps its texts until #4789 lands. The error codes do not change. Task 2.2 updates each test that asserts an old text.
8. **Namespace route.** `DeleteNamespaceBreakGlass(ctx, e, caller, ns, id)` follows `DeleteNamespacePrincipal` (main). It runs `checkInNamespace(ns, id)`, so an account of namespace B through the route of namespace A returns ErrNotFound. Then it runs the steps of `removeStoredPrincipal`: `checkPrincipal`, `GetPrincipal` and `refuseNamespaceServiceSubject`. It checks that the record names ns, gets the fence of ns, and calls `DeleteNamespaceBreakGlassWithNotice`.
9. **How the handler finds a break-glass target.** The namespace handler reads the target with `GetNamespacePrincipal(ctx, ns, id)` (main). That read returns ErrNotFound for an account of another namespace. If `BreakGlass` is true, the handler calls `DeleteNamespaceBreakGlass`. Otherwise it calls `DeleteNamespacePrincipal`. The installation handler reads the target with `GetPrincipal` (main), as it does now, and uses `DeleteBreakGlass` the same way. The read only selects the method. If the flag changes after the read, the store refuses: a plain delete of a break-glass row returns `ErrBreakGlassNeedsNotice`, and a delete with notice of another row returns `ErrNotBreakGlass`.
10. **Refusal record.** Each refused delete of a break-glass account writes one failure audit entry and one Warn log line. The Warn line holds the account ID and the cause, as for a refused disable in break-glass-disable-notice. The reason of the failure entry comes from `refusalReason`, which #4775 extends for the notice errors. `classifyBreakGlass` (#4775) gives only the code of the answer. Task 2.5 adds two mappings to `refusalReason`, with no condition: `maintenance.ErrInMaintenance` to `maintenance.in-maintenance`, and `namespace.ErrFenced` to `namespace.fenced`. The other callers of `refusalReason` then write these reasons too.

## Contract

```go
// pkg/notify
const BreakGlassDeleted Type = "break-glass.deleted" // NEW, listed in Types()

// pkg/principal
const NoticeAttrDeletedAt = "deleted.at" // NEW

// BreakGlassNoticeStore (from break-glass-disable-notice) gets:
//
// DeleteBreakGlassWithNotice deletes the break-glass account id of the
// installation, writes the audit entry e and appends the notification n, in
// one transaction. Its errors are those of DisableBreakGlassWithNotice. It
// returns maintenance.ErrInMaintenance (main) and changes nothing in
// maintenance mode. It returns ErrInvalid (main) for an account of a namespace.
DeleteBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error

// DeleteNamespaceBreakGlassWithNotice deletes the break-glass account id of
// the namespace of fence, writes the audit entry e and appends the
// notification n, in one transaction. It checks fence in that transaction.
// It returns the errors of DeleteBreakGlassWithNotice, ErrInvalid (main) when
// fence does not name the namespace of the account, and namespace.ErrFenced
// (main) on a stale fence. Each error changes nothing.
DeleteNamespaceBreakGlassWithNotice(ctx context.Context, id string, fence namespace.Fence, e audit.Entry, n notify.Notification) error

// DeleteBreakGlass has the checks of DisableBreakGlass. It calls
// DeleteBreakGlassWithNotice for an account of the installation, and
// DeleteNamespaceBreakGlassWithNotice with the fence of the namespace for an
// account of a namespace.
func (s *Service) DeleteBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error

// DeleteNamespaceBreakGlass deletes the break-glass account id of the
// namespace ns. It returns ErrNotFound (main) for an account of another
// namespace, and stores nothing. It has the input checks, the actor rules
// and the break-glass object check of DeleteBreakGlass. It does not call
// loadGuardedPrincipal and has no reach check: the namespace route authorizes
// the caller on ns, as for removeStoredPrincipal. It calls
// DeleteNamespaceBreakGlassWithNotice with the fence of ns.
func (s *Service) DeleteNamespaceBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, ns namespace.Name, id string) error

// pkg/principal/export_test.go (NEW, package principal)
//
// EndNamespacePrincipalForTest calls endNamespacePrincipal directly, so a
// test reaches its check without the check of removeStoredPrincipal.
func (s *Service) EndNamespacePrincipalForTest(ctx context.Context, e audit.Entry, p Principal) error
```

The notice: type `break-glass.deleted`, severity warning, dedupe key `break-glass.deleted/<account ID>/<delete time in Unix milliseconds>`. Summary: `fmt.Sprintf("Break-glass account %s was deleted by %s %s.", id, actorKind, actorID)`. The attribute `working.remaining` is the count of working accounts after the delete. The delete of a disabled account does not change it.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Store adapter, step 1 | Refuses an invalid notice before the transaction. | Conformance row: an invalid notice stores no delete. |
| Store adapter, step 4 | Reads the row in the transaction and refuses an account that is not break-glass. | Conformance row: a person account is refused with ErrNotBreakGlass. |
| Store `DeleteNamespaceBreakGlassWithNotice`, step 4 (fence) | Checks the fence in the transaction of the delete. | Conformance rows: a fence of another namespace (ErrInvalid) and a stale fence (`namespace.ErrFenced`) each store nothing. |
| Store `DeleteNamespaceBreakGlassWithNotice`, step 3 (lock order, PostgreSQL) | Takes the lock of @server before the namespace row. | Concurrency row of task 1.2a (`testBreakGlassParallelNoticeDisableAndDelete`, `pkg/principal/principaltest/breakglass.go`). Only its PostgreSQL run proves the fix: SQLite write transactions are serial, so the SQLite run passes with or without it. Each writer checks the floor before it appends its notice. If the notice comes first, the FOR UPDATE lock on the row of `notification_sequences` serializes the writers, and the row passes without the fix. `principaltest.RunParallelWrites` with the PostgreSQL `WriteHolder` runs a disable and a delete of two working namespace accounts. The order: (1) `HoldAuditWrites` holds `audit_entries` in EXCLUSIVE MODE. (2) `WaitForLockWaiters(t, 2)` waits, with a limit of 1 minute and `t.Fatalf` on timeout. (3) The release of the lock comes before `wg.Wait`. With the fix, the first writer waits on the lock of `audit_entries`. The second writer waits on the lock of @server (`pg_advisory_xact_lock(418581342580)`). Exactly one write is refused with ErrNoWorkingBreakGlass, and one working account stays. Without the lock of @server on the namespace delete, both writers wait on a lock. Both commit, and the row fails with "0 refused". This failure holds only while `DisableBreakGlassWithNotice` does not lock the namespace row. |
| Store `DeletePrincipal`, step 4 | Refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain delete of one of two working installation accounts stores nothing. |
| Store `DeleteNamespacePrincipal`, step 4 | Refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain delete of one of two working namespace accounts stores nothing. |
| Store adapter, step 5 | A failed append rolls back the delete. A held dedupe key refuses the delete. | Adapter tests with a trigger on both dialects. |
| Store adapter, step 5 (maintenance) | Both delete-with-notice methods return `maintenance.ErrInMaintenance` in maintenance mode. | Conformance rows: no delete, no notice, no audit entry of the delete and no journal entry. |
| Service, steps 1 to 5 (the isolated layer) | The checks of `DisableBreakGlass`. | The rows of the `DeleteBreakGlass` table of task 1.4, with a fake store and no handler. |
| Service `DeleteBreakGlass`, step 5 (maintenance) | Returns `maintenance.ErrInMaintenance` from the store unchanged, and calls no other delete. | Row with a fake store that returns `maintenance.ErrInMaintenance`. |
| Service `DeletePrincipal`, step 4 | Refuses a break-glass target. | Row with a fake store that returns a break-glass record. |
| Service `removeStoredPrincipal`, step 4 | Refuses a break-glass target. | Row through `DeleteNamespacePrincipal`, with a fake store that returns a break-glass record. |
| Service `endNamespacePrincipal`, step 4 | Refuses a break-glass target. | Row through `EndNamespacePrincipalForTest` with a break-glass record: it returns `ErrBreakGlassNeedsNotice`, and the fake store records no delete. |
| Service `DeleteNamespaceBreakGlass`, step 4 (namespace) | `checkInNamespace` refuses an account of another namespace. | Row: an account of namespace B through namespace A returns ErrNotFound, and the fake store records no delete and no notice. |
| HTTP handler and service together | Sends a break-glass target to `DeleteBreakGlass` or `DeleteNamespaceBreakGlass`. | Rows of task 1.6: a person delete stores no notice; a break-glass delete stores one. These rows run the handler and the service together. |
| HTTP handler, step 5 (refusal record) | `ErrNotBreakGlass` and a stale fence each write one failure entry with its reason, on both routes. | Rows of task 1.6: `principal.break-glass-notice-refused` for ErrNotBreakGlass, and `namespace.fenced` for `namespace.ErrFenced`. |
| HTTP namespace handler, step 4 | Reads the target in the namespace of the route. | Row: an account of namespace B through the route of namespace A answers 404. Nothing is stored, and one failure entry exists. |
| HTTP handler, step 5 (maintenance) | Answers 503 with `maintenance.in-maintenance` and one failure audit entry with the reason `maintenance.in-maintenance`. | Pinning maintenance row of task 1.6 (it passes on main), for the scenario "Delete in maintenance mode": no delete and no notice is stored. The refusal passes on main and pins it. The reason assertion fails on main. |
| Reducing routes | The delete routes of a principal are not on the list. | Route test row that reads `maintenance.ReducingRoutes()`. |

## Risks

- A test on main that deletes a break-glass account with `DeletePrincipal` or `DeleteNamespacePrincipal` must move to a new method. Task 0.2 lists them.
- An operator in maintenance mode cannot delete a break-glass account. The disable removes the same access. The 503 answer on main says "the installation is in maintenance mode: try again later" and does not name the disable. The error table of the proposal and the guide (task 3.1) name the command that helps, `POST /api/server/principals/{id}/disable`. The error text does not name it.
