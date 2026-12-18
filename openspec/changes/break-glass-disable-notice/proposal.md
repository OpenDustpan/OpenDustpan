---
version: 8
---

Issue: #2011. It depends on the floor of #623.

## Why

**Persona: site administrator.** A break-glass account is a recovery path. When one administrator disables it, each other administrator must learn this at once. Today a disable writes an audit entry only. No one is told.

The user path this change must make work:

1. **API.** An administrator disables one of two working break-glass accounts. The change keep-two-working-break-glass accepts it and names the live count.
2. **Notification.** Every administrator of the installation gets one notice of type break-glass.disabled. For a namespace account, the administrators of that namespace get it too. It names the account, the actor and the number of working break-glass accounts that stay.
3. **One record.** The disable, its audit entry and the notice commit in one store transaction. A disable never exists without its notice, and a notice never exists without its disable.
4. **One path.** Manual disable, temporary administrator expiry and restore replay write a notice when they disable a break-glass account. The service and the store refuse a plain disable of one.
5. **Restore.** A restore replays a disable from maintenance mode. When the replay changes a break-glass row, it appends the notice in the replay transaction, with the same dedupe key.
6. **Docs page.** The guide for break-glass accounts names the notice, its recipients and where to read it. It says "namespace" where it means a namespace account.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The notice cannot be stored. | The disable is not stored. The answer is 500 with the code `principal.break-glass-notice-failed`. The audit log records the refused disable. | `GET /api/server/principals/{id}` |
| The principal store cannot write the disable and the notice in one transaction. | The disable is not stored. The answer is 500 with the code `principal.break-glass-notice-unavailable`. The audit log records the refused disable. | `GET /api/server/principals/{id}` |
| The stored kind of the account is not known, or the server cannot read the account. | The disable is not stored. The answer is 500. The audit log records the refused disable. | `GET /api/server/principals/{id}` |
| The caller has an empty kind and is not the bootstrap token, or the record of the caller is deleted. | The disable is not stored. The answer is 500 with the code `principal.break-glass-notice-refused`. The audit log records the refused disable. | `GET /api/server/principals/{id}` |

Evidence for the claims above:

- Main has the same pattern for another alert. A session and its alert commit in one transaction. Proof: (read only) `internal/store/postgres/sessions.go:42 (func CreateSessionWithAlert)`.
- The catalog of notification types holds no type for a disable. Proof: `pkg/notify/notify.go:131 (const MembershipMassRemoval)` is the last alert type before SinkTest.
- The disable route and its audit entry exist. Proof: `internal/api/server/principals.go:1053 (func disablePrincipal)`.

## What Changes

- A new notification type `break-glass.disabled` in pkg/notify/notify.go (const BreakGlassDisabled), next to MembershipMassRemoval, with its line in the catalog list of Types().
- A NEW port `principal.BreakGlassNoticeStore` with one method, `DisableBreakGlassWithNotice`. It is the disable of a break-glass account and the append of its notice, in one store transaction. Both SQL stores meet it.
- A NEW method `DisableBreakGlass` of `principal.Service`. It checks its input, reads the account by stable ID, refuses an account that is not break-glass, builds the notice and calls the NEW port.
- A NEW method `WritesBreakGlassNotice` of `principal.Service`. It reports whether the principal store meets the NEW port.
- The channel is the notification outbox of the server scope (@server). A namespace account adds the outbox of its namespace. The store appends the notice in the transaction of the disable, as ADR 145 decision 7 requires.
- The recipients are the administrators of the installation: one notice in the outbox of @server with `Recipient{Admins: true}`. The administrator who disabled the account and the holder of the disabled account are administrators too, so they get the notice as well. No recipient list is a code rule.
- A namespace account is supported. The store counts with `countWorkingBreakGlassInNamespace` (main) for a namespace account and with `countWorkingBreakGlass` (main) for an installation account. The store appends a second notice with the same dedupe key in the outbox of that namespace, with `Recipient{Admins: true}`. That recipient means the administrators of the namespace. The notice and the audit entry carry the NEW attribute and change `namespace.id`.
- The severity is warning. The summary is a fixed template that holds IDs and a kind only. It never holds a display name or a subject.
- The attributes are the NEW notification attribute keys `principal.id`, `actor.kind`, `actor.id`, `disabled.at` and `working.remaining`, and `namespace.id` for a namespace account only.
- `actor.id` is the stable principal ID of the actor. The service reads it with `GetPrincipalBySubject` (main).
- The bootstrap token has no record. The service names it only after an explicit check: `Admin` true, an empty `Kind`, an empty `TokenID` and no stored record. It then writes the fixed actor `actor.kind` `bootstrap-token` and `actor.id` `bootstrap-token`, from NEW named constants. Every other caller with an empty kind or no record is refused. No `unknown` value exists.
- The store writes `working.remaining`. It is the count of working break-glass accounts after the disable, read in the same transaction.
- The restore replay of a `RevokedPrincipal` or `RevokedTempAdmin` journal entry, in both dialects, appends one `break-glass.disabled` notice when it changes a break-glass row. It appends in the replay transaction, with the dedupe key of the original disable. The outbox skips a key that it already holds. The notice holds the working count after the replay, and the fixed actor `restore-replay`. The notice and the replay audit entry hold the restore operation ID (`restore.id`) and the journal entry ID (`journal.id`).
- The disable with notice works in maintenance mode. `appendNotifications` (main) commits in the `inRevokingTxOf` transaction there, and a conformance row shows it.
- The audit entry of the disable commits with the notice. A refused or failed disable stores nothing and writes the failure entry of the route.
- The audit entry of the disable names the notice. The store adds the changes `notice.type`, `notice.dedupe-key` and `working.remaining` in the transaction, with `inRevokingTxOf` (main).
- A NEW error `principal.ErrBreakGlassNeedsNotice`. `Service.DisablePrincipal` refuses a break-glass target with it, after `loadGuardedPrincipal`.
- `Store.DisablePrincipal` in both SQL stores reads the row in its transaction and refuses a break-glass row with the same error. Manual disable uses `DisableBreakGlassWithNotice`. Automatic expiry names the service principal of the catalog purpose `temp-admin-expiry` in the notice.
- The sign-in service calls `Store.DisablePrincipal` directly. The store refusal covers that path too.
- `DisableBreakGlass` uses `loadGuardedPrincipal` (main), so the namespace reach guard of `DisablePrincipal` applies to it too.
- The disable handler reads the kind of the target before the store write. A failed read, or a kind that `principal.ParseKind` does not know, refuses the disable (fail closed).
- The disable handler calls `DisableBreakGlass` for a break-glass target and `DisablePrincipal` for any other target. It uses the principal service that the handler already holds.
- `newServerHandler` writes one Warn log line at startup when the principal store does not meet the NEW port.
- Three NEW error codes in internal/errcode/catalog_principal.go: `principal.break-glass-notice-failed`, `principal.break-glass-notice-refused` and `principal.break-glass-notice-unavailable`.
- The guide for break-glass accounts names the notice.

Wiring:

- The handler already holds `principals *principal.Service` (`internal/api/server/server.go:261`). The change adds no field to `server.Config`, so no struct-field preflight is necessary.
- The principal store and the outbox are the same SQL store. `pkg/dustpan/builtin_stores.go:405` passes the notification store of the same `*Store` to `WithSinkStore`.
- `pkg/dustpan/area_installation.go`, `newServerHandler` (line 97): when `in.principals` is not nil and `in.principals.WritesBreakGlassNotice()` is false, it writes one Warn log line.

Out of scope:

- The guard of disable, delete and restore (change keep-two-working-break-glass, which this change depends on).
- The guard of the other writes (change break-glass-floor-other-writes).
- A notice for the delete of a break-glass account. It is the follow-up change break-glass-delete-notice, in https://github.com/OpenDustpan/OpenDustpan/pull/4789 (lead decision, 2026-12-05).
- A notice for an enable or a use of a break-glass account. ADR 306 decision 4 names the disable. The type break-glass.used exists on main.
- The delete keeps the guard of keep-two-working-break-glass. The restore keeps its guard too. This change adds only the notice of the replay of a disable.
- A new sink, a new channel kind or a new recipient kind.

Depends on:

- keep-two-working-break-glass

## Usability

Where the path still costs the person time or surprises them:

- One disable gives one notice for every administrator, so the count of notices does not grow with the number of administrators. A namespace account gives one notice in the outbox of @server and one in the outbox of its namespace.
- The notice names the number of working break-glass accounts that stay, so the reader needs no extra call. A working account has a passkey and a grant. An enabled account without them does not count.
- The notice carries the stable ID of the account. The name is display only, and the notice does not show it.
- A failed notice refuses the disable. The administrator sees 500 and the account stays enabled, so the administrator can try again.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- A session and its alert commit in one transaction, behind a port that the store meets. ((read only) `pkg/session/service.go:125 (type AlertStore)`, (read only) `internal/store/postgres/sessions.go:42 (func CreateSessionWithAlert)`, (read only) `internal/store/sqlite/sessions.go:43`)
- The service fails closed when the store does not meet that port. ((read only) `pkg/session/service.go:333 (createWithAlert)`)
- Each SQL dialect has a helper that appends notifications in a transaction. ((read only) `internal/store/postgres/notifications.go:333 (func appendNotifications)`, (read only) `internal/store/sqlite/notifications.go:281 (func appendNotifications)`)
- The disable runs in a store transaction of the same `*Store`. ((read only) `internal/store/postgres/principals.go:288 (func DisablePrincipal)`, (read only) `internal/store/sqlite/principals.go:307 (func DisablePrincipal)`)
- Each SQL dialect counts working break-glass accounts in a transaction. ((read only) `internal/store/postgres/breakglass_floor.go:123 (func countWorkingBreakGlass)`, (read only) `internal/store/sqlite/breakglass_floor.go:228 (func countWorkingBreakGlass)`)
- The session conformance suite tests the commit of a session and its alert together. ((read only) `pkg/session/sessiontest/alert.go:26 (func RunAlertStore)`)
- Store tests force a failure in a transaction with a trigger. ((read only) `internal/store/sqlite/breakglass_audit_fail_internal_test.go:21 (func failAuditInserts)`, (read only) `internal/store/postgres/firstadmin_test.go:54`)
- The e2e suite reads the outbox of @server from the database. ((read only) `e2e/passkey_signin.go:247 (func readServerRecords)`)
- The catalog of notification types has the alert type for the removal alert and three break-glass types. (`pkg/notify/notify.go:131 (const MembershipMassRemoval)`, `pkg/notify/notify.go:103 (const BreakGlassUsed)`)
- The route of the disable and its audit entry. (`internal/api/server/principals.go:1053 (func disablePrincipal)`, `internal/api/server/principals.go:644 (route POST principalPath+"/disable")`)
- `inRevokingTxOf` lets the function of the transaction add audit changes before the append. ((read only) `internal/store/postgres/maintenance_revocations.go:56`, (read only) `internal/store/sqlite/maintenance_revocations.go:48`)
- The sign-in service disables a principal through the store, not the service. ((read only) `internal/signinsvc/refuse.go:292 (func disable)`)
- The store reads a principal by subject. ((read only) `pkg/principal/store.go:55 (GetPrincipalBySubject)`)
- The disable handler reads the target before the write, through `switchPrincipal`. ((read only) `internal/api/server/principals.go:1025 (svc.GetPrincipal in func switchPrincipal)`)
- A refused principal change writes one failure entry with the action of the route. ((read only) `internal/api/server/principals.go:518 (appendServerChangeReason in func servePrincipalChange)`)
- The restore replays the revocation journal in the transaction of the swap. The replay of `RevokedPrincipal` keeps the last enabled break-glass account and writes a kept entry. ((read only) `internal/store/postgres/maintenance_revocations.go:364`, `internal/store/postgres/maintenance_revocations.go:483 (func replayRevocations)`, `internal/store/sqlite/maintenance_revocations.go:208`, `internal/store/sqlite/maintenance_revocations.go:337 (func replayRevocations)`)
- Each SQL dialect counts the working break-glass accounts of one namespace. ((read only) `internal/store/postgres/breakglass_floor.go:131 (func countWorkingBreakGlassInNamespace)`, (read only) `internal/store/sqlite/breakglass_floor.go:302`)
- A notification scope of a namespace holds its ID and its name. ((read only) `pkg/notify/scope.go:28 (func NewNamespaceScope)`, (read only) `pkg/notify/scope.go:34 (func ServerScope)`)
- A recipient with `Admins` set goes to the administrators of the scope of the notification only. ((read only) `pkg/notify/ports.go:565 (Admins)`)
- The store reads the ID of a namespace by its name. ((read only) `GetNamespaceID` in `internal/store/postgres/internal/db/queries.sql.go:9383` and `internal/store/sqlite/internal/db/queries.sql.go:8587`)
- The first-administrator service has an explicit check of the bootstrap token. ((read only) `internal/firstadminsvc/service.go:164 (func IsBootstrap)`)
- The principal service disables a principal after its guard. (`pkg/principal/service.go:457 (func DisablePrincipal)`, (read only) `pkg/principal/service.go:1236 (func loadGuardedPrincipal)`)
- The record holds the kind, the break-glass flag and the disable time. ((read only) `pkg/principal/principal.go:201 (type Principal)`)
- `principal.ParseKind` refuses a kind that it does not know. ((read only) `pkg/principal/principal.go:127 (func ParseKind)`)

## Owner decisions that apply

The project owner approved these decisions on 13 Nov 2026 ("these are all approved as written"). They bind this change. Each is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P19)**, Item 17: the break-glass floor: "the PM reading in build. Disable, delete and sweep stop at the last enabled account (ADR 306 d3); every other change keeps the two-working-paths floor (ADR 70 d24); first setup needs two. Reason: the stricter floor wherever the newer owner text is silent; owner ADRs 70 and 306 both kept."

## Lead decisions that apply

The lead decided the findings of the rev2 security review on 2026-12-05. They bind this change.

- **B1 (lead, 2026-12-05):** the restore replay of a disable appends one `break-glass.disabled` notice in the replay transaction, with the same dedupe key and the working count after the replay, in both dialects.
- **B2 (lead, 2026-12-05):** namespace break-glass accounts are supported, not refused. The count, the recipients and the attributes name the namespace.
- **B3 (lead, 2026-12-05):** the bootstrap actor needs an explicit check and a fixed, named actor. The value `unknown` is removed.
- **N1 (lead, 2026-12-05):** the delete notice is a separate change (https://github.com/OpenDustpan/OpenDustpan/pull/4789).
- **N2 and N3 (lead, 2026-12-05):** task 1.8 names each test that moves; task 1.11 shows the notice in maintenance mode.
- **D1 (lead, 2026-12-05):** the replay actor is the fixed value `restore-replay`, and no subject goes into the notice. The notice attributes and the audit entry hold the restore operation ID and the journal entry ID, so that an operator can find the original disable.
- **D2 (lead, 2026-12-05):** a notice that comes two times is better than a notice that never comes. The notifications reference page says that sinks dedupe on the dedupe key, and that a restore can deliver a notice again (task 3.3).

## ADR check

Each quote is copied from the file in `docs/adr/`. Search: `rg -n -i 'break-glass|removal alert|mass-removal|audit|commits with its change' docs/adr`.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 4 (current), 5 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote, decision 4: "Each disable writes an audit entry. Each disable notifies the other admins."
- Quote, decision 3: "each disable is audited and notifies the other admins".
- Quote, decision 5: "Disable works in maintenance mode."
- Quote, decision 6: "Delete and sweep follow the same "not the last one" rule."
- Effect: This change makes decision 4 true for each stored disable of a break-glass account. This includes namespace accounts and the restore replay of a disable. Every other disable path refuses a break-glass account. The notice commits with the disable, so no stored disable lacks its notice. "The other admins" are the administrators of the installation, and for a namespace account also the administrators of that namespace. The actor gets the notice too, because `Recipient{Admins: true}` is the only recipient kind for the administrators. Decision 5: the disable with notice works in maintenance mode.
- Conflict: none.

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Decisions that apply: 7 (current).
- Changed by: ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315 and 334. None of them changes decision 7.
- Current rule: this ADR, decision 7.
- Quote, decision 7: "The store of each domain appends the notifications of a change in the transaction of the change, as it appends the audit entries."
- Quote, decision 7: "A notification never exists for a change that rolled back, and a committed change never loses its notification."
- Effect: The principal store appends the notice in the transaction of the disable. The change does not use `notify.Outbox.Append`.
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 23 (changed), 24 (changed).
- Changed by: ADR 216 changes decisions 11, 23, 24 and 28; ADR 306 changes decisions 24, 25 and 26. Chain to the end: see the change keep-two-working-break-glass.
- Current rule: this ADR, with ADR 216 and ADR 306.
- Effect: No rule of these decisions changes. The notice reports a change that they allow.
- Conflict: none.

**ADR 74: No phone-home** (not owner-tagged).

- Effect: The notice goes to the outbox of the server and to the sinks that the operator configures. No destination that the operator did not name is added.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which channel? The notification outbox of the server scope, and for a namespace account also the outbox of its namespace. The sinks that the operator configured deliver it.
- Which recipients? The administrators of the installation (`Recipient{Admins: true}` in @server). For a namespace account, also the administrators of that namespace (`Recipient{Admins: true}` in the namespace scope). No new recipient kind exists.
- Which actor does the bootstrap token get? The fixed actor `bootstrap-token`, after an explicit check. Every other caller with an empty kind or no record is refused.
- Does a restore lose the notice of a disable in maintenance mode? No. The replay appends it with the same dedupe key, and the outbox skips a key that it holds.
- Does the disabled account get the notice? Its holder is an administrator, so yes. No exclusion mechanism exists on main, and none is added.
- Can one store transaction hold the disable and the notice? Yes. The principal store and the outbox are the same SQL store, and each dialect has the helpers for the transaction.
- What happens when the notice fails? The transaction rolls back. The disable is not stored, the route writes its failure entry, and the caller gets 500.
- What happens when the principal store cannot write both in one transaction? The disable of a break-glass account is refused before any write. A Warn line at startup names this.
- How does the service know that the account is break-glass? It reads the stored record by stable ID. The store reads the flag again in the transaction.
- Which count does the notice show? The working count, under the name `working.remaining`. The store reads it in the transaction of the disable.
- Can another path disable a break-glass account without the notice? No. The service and both stores refuse it with `ErrBreakGlassNeedsNotice`.
- Which read decides? The read of the row in the store transaction. The service read gives an early refusal only.
- Does the notice change the floor? No. The floor guard of the change keep-two-working-break-glass runs in the same transaction, before the append.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs.
