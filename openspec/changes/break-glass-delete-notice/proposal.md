---
version: 2
---

No issue: follow-up of #4775, lead decision 2026-12-05.

## Why

**Persona: site administrator.** A break-glass account is a recovery path. The change break-glass-disable-notice tells every administrator when one administrator disables a break-glass account. A delete removes the same recovery path, and today it sends no notice. The lead decided on 2026-12-05 that a delete also sends a notice.

The user path this change must make work:

1. **API.** An administrator deletes one of two working break-glass accounts. The guard of keep-two-working-break-glass accepts it.
2. **Notification.** The administrators get one notice of type `break-glass.deleted`. For a namespace account, the administrators of that namespace and of the installation get it. It names the account, the actor and the number of working break-glass accounts that stay.
3. **One record.** The delete, its audit entry and the notice commit in one store transaction. For a namespace account, the store checks the fence in that transaction.
4. **One path.** Only the two delete-with-notice methods delete a break-glass account. The service and the store refuse a plain delete of one.
5. **Namespace route.** The route of namespace A refuses an account of namespace B with 404. It stores nothing and writes one failure audit entry.
6. **Maintenance mode.** The server refuses the delete of a break-glass account in maintenance mode, with a failure audit entry. The operator uses the disable, which works in maintenance mode.
7. **Docs page.** The guide for break-glass accounts names the delete notice and the maintenance-mode refusal.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The notice cannot be stored. | The delete is not stored. The answer is 500 with the code `principal.break-glass-notice-failed`. The audit log records the refused delete. | `GET /api/server/principals/{id}` |
| The store cannot write the delete and the notice in one transaction. | The delete is not stored. The answer is 500 with the code `principal.break-glass-notice-unavailable`. The audit log records the refused delete. | `GET /api/server/principals/{id}` |
| The caller has an empty kind and is not the bootstrap token, or the record of the caller is deleted. | The delete is not stored. The answer is 500 with the code `principal.break-glass-notice-refused`. The audit log records the refused delete. | `GET /api/server/principals/{id}` |
| The installation is in maintenance mode. | The delete is not stored. The answer is 503 with the code `maintenance.in-maintenance` (main). The audit log records the refused delete. | `POST /api/server/principals/{id}/disable` |
| A failover moved the namespace during the delete, so the fence is stale. | The delete is not stored. The answer is 409 with the code `namespace.fenced`. The audit log records the refused delete with the reason `namespace.fenced`. | `GET /api/server/namespaces/{namespace}/principals` |
| The account is in another namespace than the route. | The delete is not stored. The answer is 404. The audit log records the refused delete. | `GET /api/server/namespaces/{namespace}/principals` |

## What Changes

- A NEW notification type `break-glass.deleted` in pkg/notify/notify.go, next to `break-glass.disabled`, with its line in `Types()`.
- A NEW method `DeleteBreakGlassWithNotice` of the port `principal.BreakGlassNoticeStore` (from break-glass-disable-notice), for an account of the installation. It takes no fence.
- A NEW method `DeleteNamespaceBreakGlassWithNotice` of the same port, for an account of a namespace. It checks the fence in the transaction of the delete.
- A NEW method `DeleteBreakGlass` of `principal.Service`. It uses the same input checks, the same actor rules and the same recipients as `DisableBreakGlass`.
- A NEW method `DeleteNamespaceBreakGlass(ctx, e, caller, ns, id)` of `principal.Service`. It runs `checkInNamespace` and the steps of `removeStoredPrincipal`, then calls `DeleteNamespaceBreakGlassWithNotice`.
- `DeleteNamespaceBreakGlassWithNotice` runs in PostgreSQL in the NEW helper `inLockedFencedAuditedTxOf` (design decision 3). It is `inLockedFencedAuditedTx` (main) with an `*audit.Entry` that fn may change: the lock of @server first, then the namespace row.
- The four notice errors of break-glass-disable-notice get text that names no single operation (design decision 7). The doc comment of `ErrBreakGlassNeedsNotice` names the three methods that may disable or delete a break-glass account: `DisableBreakGlassWithNotice`, `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice`.
- Each refused delete of a break-glass account writes one Warn log line with the account ID and the cause, as each refused disable does in break-glass-disable-notice.
- `Service.DeletePrincipal`, `Service.removeStoredPrincipal`, `endNamespacePrincipal`, `Store.DeletePrincipal` and `Store.DeleteNamespacePrincipal` refuse a break-glass target with `ErrBreakGlassNeedsNotice`.
- The delete handlers call `DeleteBreakGlass` or `DeleteNamespaceBreakGlass` for a break-glass target, and the plain delete for any other target.
- In maintenance mode, both delete-with-notice methods refuse the delete with `maintenance.ErrInMaintenance` (main). The delete route stays off the list of reducing routes. The revocation journal gets no new kind.
- The recipients, the attributes, the summary template, the scopes and the dedupe rules are those of break-glass-disable-notice. The attribute `disabled.at` is `deleted.at`, and the dedupe key starts with `break-glass.deleted/`.
- The guide for break-glass accounts names the delete notice and the maintenance-mode refusal.

Out of scope:

- The guard of the delete (change keep-two-working-break-glass).
- The disable notice (change break-glass-disable-notice, PR #4775).
- A notice for a sweep. No sweep of break-glass accounts exists on main. A later change that adds one uses this path.
- A notice for a namespace delete. No namespace delete exists on main (task 0.3). A change that adds a namespace delete must add the notices.
- The bug of the plain `DeleteNamespacePrincipal` on main. Issue #4804 covers it, and PR #4814 fixes it.

Depends on:

- break-glass-disable-notice
- PR #4775 (branch `pm/break-glass-disable-notice-wiring`). It adds to break-glass-disable-notice the names that this change uses: the port `BreakGlassNoticeStore`, `DisableBreakGlass`, `DisableBreakGlassWithNotice`, and the errors `ErrNotBreakGlass`, `ErrBreakGlassNeedsNotice`, `ErrBreakGlassNoticeFailed`, `ErrBreakGlassNoticeUnavailable` and `ErrBreakGlassActorRefused` with their codes. On 2026-12-06 (main d1b4b37f1), PR #4775 is open, and main has none of these names. Merge order: PR #4775, then PR #4789. The build of this change starts only after the code of break-glass-disable-notice is on main (task 0.1).
- PR #4814 (Fixes #4804). It moves the plain `DeleteNamespacePrincipal` of PostgreSQL to `inLockedFencedAuditedTx`, and its conformance row deletes a break-glass person with that plain delete. On 2026-12-06 (main d1b4b37f1), PR #4814 is open, and on main `DeleteNamespacePrincipal` (`internal/store/postgres/principals_namespace.go:63`) runs in `inFencedAuditedTx`. Merge order: PR #4814 before the build of this change. Task 0.5 confirms it. Task 1.7 then moves its row to `DeleteNamespaceBreakGlassWithNotice` and `DisableBreakGlassWithNotice`. Task 1.2a uses `principaltest.RunParallelWrites` of PR #4814 with the PostgreSQL `WriteHolder`, in this order:
  1. `HoldAuditWrites` holds `audit_entries` in EXCLUSIVE MODE.
  2. `WaitForLockWaiters(t, 2)` waits, with a limit of 1 minute and `t.Fatalf` on timeout.
  3. The release of the lock comes before `wg.Wait`.

  With the fix, the first writer waits on the lock of `audit_entries`. The second writer waits on the lock of @server (`pg_advisory_xact_lock(418581342580)`). Without the lock of @server on the namespace delete, both writers wait on `audit_entries`. Both commit, and the row fails with "0 refused". This failure holds only while `DisableBreakGlassWithNotice` does not lock the namespace row.

## Usability

- The delete notice has the same shape as the disable notice. A reader or a sink rule that handles one handles the other.
- The notice names the number of working break-glass accounts that stay. The reader needs no extra call.
- A failed notice refuses the delete. The account stays, so the administrator can try again.

## What main already does

- The store deletes a principal of the installation in `endRecord`. ((read only) `internal/store/postgres/principals.go:222 (func DeletePrincipal)`, (read only) `internal/store/sqlite/principals.go:245 (func DeletePrincipal)`)
- The service deletes a principal after its guard, and sends a namespace principal to `endNamespacePrincipal`. (`pkg/principal/service.go:399 (func DeletePrincipal)`, `pkg/principal/namespace.go:149 (func endNamespacePrincipal)`)
- The service ends a namespace principal through `removeStoredPrincipal`, from `DeleteNamespacePrincipal`. (`pkg/principal/service.go:1203 (func removeStoredPrincipal)`, `pkg/principal/namespace.go:122 (func DeleteNamespacePrincipal)`)
- The store ends a namespace principal with its fence. ((read only) `internal/store/postgres/principals_namespace.go:63 (func DeleteNamespacePrincipal)`, (read only) `internal/store/sqlite/principals_namespace.go:72 (func DeleteNamespacePrincipal)`)
- The delete routes. (`internal/api/server/principals.go:981 (func deletePrincipal)`, `internal/api/server/namespace_principals.go:277`)
- The list of reducing routes holds the disable of a principal and not its delete. (`pkg/maintenance/reducing.go:117`)
- In maintenance mode, a write transaction returns `maintenance.ErrInMaintenance`, and the server answers 503 with `maintenance.in-maintenance`. (`internal/store/postgres/postgres.go:1256 (func inTx)`, `internal/api/server/server.go:911`)
- The audit append has no installation state check, so a failure entry is stored in maintenance mode. (`internal/store/postgres/audit.go:29`)
- The catalog of notification types. (`pkg/notify/notify.go:103 (const BreakGlassUsed)`, `pkg/notify/notify.go:131 (const MembershipMassRemoval)`)

## Lead decisions that apply

- **Lead decision, 2026-12-05 (N1 of the rev2 review of #4775):** "A delete of a break-glass account also sends a notice." It is a separate change and a separate pull request.
- **B1 (lead, 2026-12-05, rev2 review of #4789, option b):** maintenance mode refuses the delete of a break-glass account. The refusal has a named error and a failure audit entry. The operator uses the disable, which the journal holds. The journal gets no new kind.
- **B2 (lead, 2026-12-05):** the namespace delete has its own port method with a fence. `Store.DeleteNamespacePrincipal` and `removeStoredPrincipal` refuse a break-glass target.
- **N3 (lead, 2026-12-05):** a namespace delete that ends break-glass accounts sends one notice for each account to the installation administrators, in the same transaction. If it cannot append the notices, it fails. No namespace delete is on main, so this change holds no requirement for it (rev2 of #4789, lead 2026-12-05). Design decision 6 binds a later change.
- **rev2 of #4789 (lead, 2026-12-05):** five blockers, each with the fix of rev2. The fixes: a namespace service method, no namespace delete requirement, and a locked transaction with a concurrency row. Also a test seam for `endNamespacePrincipal`, and wider text for the notice errors.

## ADR check

Search: `rg -n -i 'break-glass' docs/adr`.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 4 (current), 5 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Quote, decision 4: "Each disable writes an audit entry. Each disable notifies the other admins."
- Quote, decision 6: "Delete and sweep follow the same "not the last one" rule."
- Quote, decision 5: "Disable works in maintenance mode."
- Effect: Decision 4 names the disable. This change adds the same notice for a delete, which decision 6 puts under the same rule. It adds a notice and removes no rule. Decision 5 names the disable only. The delete stays refused in maintenance mode, as on main, and the disable stays available.
- Conflict: none.

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Decisions that apply: 7 (current).
- Quote, decision 7: "The store of each domain appends the notifications of a change in the transaction of the change, as it appends the audit entries."
- Effect: The store appends the notice in the transaction of the delete.
- Conflict: none.

**ADR 74: No phone-home** (not owner-tagged).

- Effect: The notice goes to the outbox and to the sinks that the operator configures.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which recipients? The same as the disable notice: the administrators of the installation, and for a namespace account also the administrators of that namespace.
- Which actor? The same rules as the disable notice, with the fixed bootstrap actor.
- Does the sweep get a notice? No sweep exists on main. A later sweep uses this path.
- Does a delete work in maintenance mode? No (lead, B1). It is refused with `maintenance.ErrInMaintenance` and a failure audit entry. The disable works.
- Does a restore replay a delete? No. A delete is not journaled, because maintenance mode refuses it. This change has no replay.
