---
version: 3
---

Issue: #623.

## Why

**Persona: site administrator.** A break-glass account is a recovery path. When one administrator disables it, each other administrator must learn this at once. Today a disable writes an audit entry only. No one is told.

The user path this change must make work:

1. **API.** An administrator disables one of two working break-glass accounts. The change keep-two-working-break-glass accepts it and names the live count.
2. **Notification.** Every administrator of the installation gets one notice of type break-glass.disabled. It names the account, the person who disabled it and the number of working break-glass accounts that stay.
3. **Audit.** The audit log holds one entry for the notice, so the person can ask why the notice exists and find the disable.
4. **Docs page.** The guide for break-glass accounts names the notice, its recipients and where to read it.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The notice cannot be stored. | The disable stays stored. The answer is 500 with the code `principal.break-glass-notice-failed`. The audit log records the failed notice. | `GET /api/server/principals/{id}` |
| The server has no notification outbox. | The disable is not stored. The answer is 500 with the code `principal.break-glass-notice-unavailable`. The audit log records the refused disable. | `GET /api/server/principals/{id}` |
| The stored kind of the account is not known, or the server cannot read the account. | The disable is not stored. The answer is 500. The audit log records the refused disable. | `GET /api/server/principals/{id}` |

Evidence for the claims above:

- Main has the same pattern for another alert: the removal alert appends a notification for the administrators to the outbox of the server scope. It also writes one audit entry. Proof: (read only) `internal/removalalertsvc/removalalertsvc.go:232 (func (s *Service) alert, the Notification literal with Admins: true)`.
- The catalog of notification types holds no type for a disable. Proof: `pkg/notify/notify.go:131 (const MembershipMassRemoval)` is the last alert type before SinkTest.
- The disable route and its audit entry exist. Proof: `internal/api/server/principals.go:1053 (func disablePrincipal)`.

## What Changes

- A new notification type `break-glass.disabled` in pkg/notify/notify.go (const BreakGlassDisabled), next to MembershipMassRemoval, with its line in the catalog list of Types().
- A new service type DisableNotice in NEW file internal/removalalertsvc/breakglass_disable.go. It reuses the Config ports Outbox, Audit, Logger and Now of internal/removalalertsvc.
- DisableNotice has one more port, the NEW interface `BreakGlassReader` of internal/removalalertsvc. It is a NEW constructor argument, not a field of the shared `removalalertsvc.Config`. `*principal.Service` meets it: `GetPrincipal` (pkg/principal/service.go:203) and `CountWorkingBreakGlass` (pkg/principal/service.go:341).
- The constructor `NewDisableNotice(cfg Config, reader BreakGlassReader)` returns ErrMissingDependency when Outbox, Audit, Logger, Now or reader is nil.
- `Notify` reads the account by its stable ID through the reader. It refuses with an error and an audit entry of outcome failure in three cases. The account is not break-glass, the read fails, or the account is still enabled.
- The channel is the notification outbox of the server scope (@server), appended with the zero fence, as the removal alert does.
- The recipients are the administrators of the installation (`Recipient{Admins: true}`). The administrator who disabled the account and the holder of the disabled account are administrators too, so they get the notice as well. No recipient list is a code rule.
- The severity is warning. The summary is a fixed template that holds IDs and a count only. It never holds a display name.
- The attributes are the NEW notification attribute keys `principal.id` (stable ID), `actor.kind`, `actor.id`, `working.remaining` and `disabled.at` (all five are NEW). `working.remaining` is the answer of `CountWorkingBreakGlass` after the disable: working accounts, not enabled accounts.
- The audit entry of the notice has the action `principal:break-glass-disable-notice`, kind change and outcome success. Its scope is @server, and its object is the principal reference of the account.
- The disable handler calls `Notify` after the disable commits. A failed notice returns an error and writes an audit entry of outcome failure. The disable stays stored: the account is already disabled and the audit entry of the disable exists.
- The disable handler reads the kind of the target before the store write. A failed read, or a kind that `principal.ParseKind` does not know, refuses the disable (fail closed).
- The disable handler reads the service from a NEW field of `server.Config`, so the notice is reachable from the server.
- Three NEW error codes in internal/errcode/catalog_principal.go: `principal.break-glass-notice-failed`, `principal.break-glass-notice-refused` and `principal.break-glass-notice-unavailable`.
- The guide for break-glass accounts names the notice.

Wiring (decided by the lead, option 1: through `server.Config`; an unwired service is not reachable, so it does not ship):

- `internal/api/server/server.go`: NEW field `BreakGlassDisableNotice *removalalertsvc.DisableNotice` at the end of `Config` (line 59 to line 220 on main). NEW field `breakGlassNotice *removalalertsvc.DisableNotice` in `Handler` (line 248). `newHandlerFields` (line 343) sets `breakGlassNotice: cfg.BreakGlassDisableNotice`.
- A nil field does not stop `NewHandler`. Each disable of a break-glass account then fails closed before the store write. The answer is 500, and the audit log holds an entry of outcome failure.
- `pkg/dustpan/area_installation.go`: NEW field `outbox notify.Outbox` in `serverHandlerInputs` (line 37). The notify outbox is a separate dependency, because `audit.Store` cannot also be a `notify.Outbox`.
- `pkg/dustpan/area_installation.go`: `newServerHandler` (line 97) builds the service and sets `BreakGlassDisableNotice` in the `serverapi.Config` literal (line 110). The call is `removalalertsvc.NewDisableNotice(removalalertsvc.Config{Log: nil, Members: nil, Outbox: in.outbox, Audit: in.extras.audit, Logger: in.logger, Now: in.now, Limits: nil}, in.principals)`.
- When `in.outbox` or `in.principals` is nil, `newServerHandler` does not call the constructor and leaves the field nil. A nil `in.principals` is not put into the interface, so the reader is never a non-nil interface that holds a nil pointer.
- When `in.outbox` is nil, `newServerHandler` writes one Warn log line at startup. The line says that each disable of a break-glass account is refused. A constructor error stops `newServerHandler` with that error.
- `pkg/dustpan/area_installation.go`: NEW function `outboxOf(st notify.SinkStore) notify.Outbox`. It returns `st` as a `notify.Outbox` when `st` implements it, else nil.
- `pkg/dustpan/dustpan.go`: the `serverHandlerInputs` literal (line 3206) sets `outbox: outboxOf(cfg.sinks.store)`. The removal alert gets its outbox from the same store: (read only) `pkg/dustpan/localusers.go:142`.
- Both SQL adapters implement `notify.Outbox`: (read only) `internal/store/sqlite/notifications.go:36` and (read only) `internal/store/postgres/notifications.go:37`. The binary sets the sink store: (read only) `pkg/dustpan/builtin_stores.go:405`.
- Every literal of `server.Config` gets the NEW field (exhaustruct). 30 files hold 47 such literals (see tasks.md, task 2.0).

Out of scope:

- The guard of disable, delete and restore (change keep-two-working-break-glass, which this change depends on).
- The guard of the other writes (change break-glass-floor-other-writes).
- A notice for a delete, an enable or a use of a break-glass account. The type break-glass.used exists on main.
- A new sink, a new channel kind or a new recipient kind.

Depends on:

- keep-two-working-break-glass

## Usability

Where the path still costs the person time or surprises them:

- One disable gives one notice for every administrator, so the count of notices does not grow with the number of administrators.
- The notice names the number of working break-glass accounts that stay, so the reader needs no extra call. A working account has a passkey and a grant. An enabled account without them does not count.
- The notice carries the stable ID of the account. The name is display only, and the notice does not show it.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The removal alert service appends one notification to the outbox of the server scope and one audit entry. This change adds a second service in the same package and reuses its ports. ((read only) `internal/removalalertsvc/removalalertsvc.go:88 (func New)`, (read only) `internal/removalalertsvc/removalalertsvc.go:232 (func (s *Service) alert)`)
- The caller of the removal alert logs a failed alert with the source ID and the cause, and audits it. ((read only) `internal/signinsvc/service.go:646 (func removalAlertFailed)`)
- The catalog of notification types has the alert type for the removal alert and three break-glass types. (`pkg/notify/notify.go:131 (const MembershipMassRemoval)`, `pkg/notify/notify.go:103 (const BreakGlassUsed)`)
- The route of the disable and its audit entry. (`internal/api/server/principals.go:1053 (func disablePrincipal)`, `internal/api/server/principals.go:644 (route POST principalPath+"/disable")`)
- The disable handler reads the target before the write, through `switchPrincipal`. ((read only) `internal/api/server/principals.go:1025 (svc.GetPrincipal in func switchPrincipal)`)
- A refused principal change writes one failure entry with the action of the route. ((read only) `internal/api/server/principals.go:518 (appendServerChangeReason in func servePrincipalChange)`)
- The principal service reads a principal by stable ID and counts the working break-glass accounts. ((read only) `pkg/principal/service.go:203 (func GetPrincipal)`, (read only) `pkg/principal/service.go:341 (func CountWorkingBreakGlass)`)
- The record holds the break-glass flag and the disable time. ((read only) `pkg/principal/principal.go:201 (type Principal, fields BreakGlass and DisabledAt)`)
- `principal.ParseKind` refuses a kind that it does not know. ((read only) `pkg/principal/principal.go:127 (func ParseKind)`)
- The port that disables a principal. ((read only) `pkg/principal/store.go:90 (func DisablePrincipal of Store)`)
- The wiring of the removal alert service. ((read only) `pkg/dustpan/localusers.go:148 (call of removalalertsvc.New)`)
- `server.Config` and `Handler` have no field for a notice service, and `newHandlerFields` sets none. (`internal/api/server/server.go:59 (type Config)`, `internal/api/server/server.go:248 (type Handler)`, `internal/api/server/server.go:343 (func newHandlerFields)`)
- `newServerHandler` passes no notice service to `serverapi.NewHandler`. (`pkg/dustpan/area_installation.go:97 (func newServerHandler)`)
- The audit store cannot be the outbox. Both ports have a method `Append` with other signatures. (read only) `pkg/audit/audit.go:780` returns `(Entry, error)`. (read only) `pkg/notify/ports.go:46` takes `[]Notification` and returns `error`.

## Owner decisions that apply

The project owner approved these decisions on 13 Nov 2026 ("these are all approved as written"). They bind this change. Each is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P19)**, Item 17: the break-glass floor: "the PM reading in build. Disable, delete and sweep stop at the last enabled account (ADR 306 d3); every other change keeps the two-working-paths floor (ADR 70 d24); first setup needs two. Reason: the stricter floor wherever the newer owner text is silent; owner ADRs 70 and 306 both kept."

## ADR check

Each quote is copied from the file in `docs/adr/`. Search: `rg -n -i 'break-glass|removal alert|mass-removal|audit' docs/adr`.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 4 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote, decision 4: "Each disable writes an audit entry. Each disable notifies the other admins."
- Quote, decision 3: "each disable is audited and notifies the other admins".
- Quote, decision 6: "Delete and sweep follow the same "not the last one" rule."
- Effect: This change makes decision 4 true for a disable through the API. The other administrators get the notice. The actor gets it too, because `Recipient{Admins: true}` is the only recipient kind for the administrators. The disable stays allowed while one enabled account stays. The notice adds a record and no restriction.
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

The search found no ADR for the removal alert service itself. Its pattern on main is the precedent for the channel, the recipients and the failure entry.

## Open questions

none

Questions considered and answered:

- Which channel? The notification outbox of the server scope, as the removal alert does. The sinks that the operator configured deliver it.
- Which recipients? The administrators of the installation (`Recipient{Admins: true}`), as the removal alert does. No new recipient kind exists.
- Does the disabled account get the notice? Its holder is an administrator, so yes. No exclusion mechanism exists on main, and none is added.
- What happens when the notice fails? The disable stays stored, the failure is audited and logged, and the caller gets the error. An undone disable would restore an account that an administrator chose to disable.
- How does the disable handler get the service? Through the NEW field `BreakGlassDisableNotice` of `server.Config`, which `newServerHandler` fills (lead decision, option 1).
- How does the service know that the account is break-glass? Through the NEW port `BreakGlassReader`, a constructor argument. The service reads the stored record by stable ID. It does not trust the handler.
- Can the audit store also be the outbox? No. The two `Append` methods have other signatures, so the outbox is its own field, `outbox` of `serverHandlerInputs`.
- What happens when the server has no outbox? The field stays nil and a Warn line goes to the log at startup. A disable of a break-glass account then fails closed before the store write. A disable without its notice is not allowed.
- Which count does the notice show? The working count of `CountWorkingBreakGlass`, under the name `working.remaining`. Main has no port for the enabled count.
- Does the notice change the floor? No. The floor guard of the change keep-two-working-break-glass runs before the disable commits.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs.
