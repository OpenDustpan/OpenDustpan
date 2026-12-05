## Context

A break-glass account is a recovery path. The disable of one is a change that every administrator needs to know. Main stores an audit entry of the disable and sends no notice.

ADR 145 decision 7 says that the store of each domain appends the notifications of a change in the transaction of the change. Main already does this for the session alert. The design applies the same pattern to the disable of a break-glass account.

## Decisions

1. **Channel.** The notification outbox of the server scope. The sinks that the operator configured deliver the notice. No new channel kind exists.
2. **Recipients.** `notify.Recipient{Admins: true}`. The set is stored as the administrator grants. No code rule names a person.
3. **One transaction.** The principal store writes the disable, its audit entry and the notice in one transaction. Both commit or neither does.
4. **Failure.** Any failure in the transaction rolls back the disable, its audit entry and the notice. The account stays enabled, and the caller gets an error.
5. **The port.** The NEW port `principal.BreakGlassNoticeStore` holds one method. It follows the session alert port (main): `pkg/session/service.go:125 (type AlertStore)`.
6. **The service fails closed.** `DisableBreakGlass` type-asserts the store to the NEW port. A store that does not meet it refuses the disable before any write, as `createWithAlert` does (main, `pkg/session/service.go:333`).
7. **The service reads the account.** `DisableBreakGlass` reads the account by stable ID and refuses an account that is not break-glass. The store reads the flag again in the transaction. The store read is the read that decides. The service read gives an early refusal only.
8. **The count is the working count.** The store counts the working break-glass accounts after the disable. It counts in the same transaction, under the server audit scope lock. A working account is enabled and has a passkey and a grant.
9. **The summary is a fixed template.** It holds the account ID, the actor kind and the stable principal ID of the actor. It never holds a display name, a subject or other free text.
10. **No new wiring.** The handler already holds the principal service. The principal store and the outbox are the same SQL store. No field of `server.Config` changes.
11. **No separate notice audit action.** The audit entry of the disable commits with the notice. It is the record of both.
12. **Dedupe key.** The key holds the account ID and the disable time in milliseconds. The store refuses the disable when the outbox already holds the key. A skipped append can then never leave a disable without its notice.
13. **One path.** Only `DisableBreakGlassWithNotice` disables a break-glass account. `Service.DisablePrincipal` and `Store.DisablePrincipal` refuse a break-glass target with `ErrBreakGlassNeedsNotice`. Each refusal is its own layer.
14. **The audit entry names the notice.** The store uses `inRevokingTxOf` (main). The function of the transaction adds the changes `notice.type`, `notice.dedupe-key` and `working.remaining` before the append of the entry.
15. **The actor is a stable ID.** `actor.id` is the principal ID of the actor, read with `GetPrincipalBySubject` (main, `pkg/principal/store.go:55`). The subject is a name, so it never enters the notice.

## Contract

All names in this section are NEW, except the names that say "(main)".

```go
// pkg/notify
const BreakGlassDisabled Type = "break-glass.disabled" // NEW, listed in Types()

// pkg/principal (NEW attribute keys of the notice)
const (
	NoticeAttrPrincipalID      = "principal.id"
	NoticeAttrActorKind        = "actor.kind"
	NoticeAttrActorID          = "actor.id"
	NoticeAttrDisabledAt       = "disabled.at"
	NoticeAttrWorkingRemaining = "working.remaining"
)

// pkg/principal (NEW errors)
var (
	// ErrNotBreakGlass reports a principal that is not a break-glass account.
	ErrNotBreakGlass = errors.New("the principal is not a break-glass account")
	// ErrBreakGlassNoticeFailed reports a notice that the store could not append.
	ErrBreakGlassNoticeFailed = errors.New("the break-glass disable notice could not be stored")
	// ErrBreakGlassNoticeUnavailable reports a store that cannot write the
	// disable and the notice in one transaction.
	ErrBreakGlassNoticeUnavailable = errors.New("the store cannot write the break-glass disable notice")
	// ErrBreakGlassNeedsNotice reports a plain disable of a break-glass
	// account. Only DisableBreakGlassWithNotice disables one.
	ErrBreakGlassNeedsNotice = errors.New("a break-glass account is disabled only with its notice")
)

// NEW audit change keys of the disable entry
const (
	ChangeNoticeType      = "notice.type"
	ChangeNoticeDedupeKey = "notice.dedupe-key"
	ChangeWorkingRemaining = "working.remaining"
)

// BreakGlassNoticeStore is a Store that disables a break-glass account and
// appends its notice in one transaction. Both SQL stores meet it.
type BreakGlassNoticeStore interface {
	// DisableBreakGlassWithNotice disables the break-glass account id, writes
	// the audit entry e and appends the notification n to the outbox of
	// @server, in one transaction. It sets the attribute working.remaining on
	// a copy of n to the working count after the disable. It adds the audit
	// changes notice.type, notice.dedupe-key and working.remaining to e in the
	// transaction, before the append of e.
	//
	// It returns notify.ErrInvalid (main) and changes nothing when n fails
	// n.Validate or its scope is not notify.ServerScope().
	// It returns ErrNotFound (main), ErrNotBreakGlass, ErrDisabled (main) or
	// ErrNoWorkingBreakGlass (main) and changes nothing when the guard refuses.
	// It returns an error that wraps ErrBreakGlassNoticeFailed and the cause
	// when the append fails or the outbox already holds the dedupe key of n.
	// Each error rolls back the disable, the audit entry and the notice.
	DisableBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error
}

// DisableBreakGlass checks its input, reads the account id by stable ID,
// refuses an account that is not break-glass with ErrNotBreakGlass, builds
// the notice and calls DisableBreakGlassWithNotice. It returns
// ErrInvalid (main) for an input that fails the checks, and
// ErrBreakGlassNoticeUnavailable when the store does not meet the port.
func (s *Service) DisableBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error

// DisablePrincipal (main, changed) returns an error that wraps
// ErrBreakGlassNeedsNotice for a break-glass target, after
// loadGuardedPrincipal and before the store write.
// Store.DisablePrincipal (main, changed) returns ErrBreakGlassNeedsNotice
// for a break-glass row that it reads in its transaction.

// WritesBreakGlassNotice reports whether the store meets BreakGlassNoticeStore.
func (s *Service) WritesBreakGlassNotice() bool

// internal/errcode (catalog_principal.go)
const (
	PrincipalBreakGlassNoticeFailed      = "principal.break-glass-notice-failed"      // NEW
	PrincipalBreakGlassNoticeRefused     = "principal.break-glass-notice-refused"     // NEW
	PrincipalBreakGlassNoticeUnavailable = "principal.break-glass-notice-unavailable" // NEW
)
```

The input checks of `DisableBreakGlass` are allowlists. An input that fails is refused, never changed:

- `id`: starts with `principal.IDPrefix` (pkg/principal/principal.go:184), and `ident.Valid(id, 64)` is true (internal/ident/ident.go:64).
- `caller.Kind`: one of `person`, `service`, `workload`, `agent` or the empty value. The empty value is the bootstrap token, which has no record. The attribute then holds `unknown`.
- `caller.Subject` (pkg/identity/identity.go:46): 1 to 256 bytes of valid UTF-8 with no control character. The service reads the record of the actor with it.
- The actor ID: the `ID` of the record that `GetPrincipalBySubject` returns. It must pass `ident.Valid(id, 64)` with the prefix `prn-`. For an empty `caller.Kind` and ErrNotFound, the attribute holds `unknown`. Any other lookup error refuses the disable.

The notice:

- Type `break-glass.disabled`, severity warning, recipients `Recipient{Admins: true}`, scope @server, ObjectID the account ID.
- Dedupe key: `break-glass.disabled/<account ID>/<disable time in Unix milliseconds>`.
- Summary: `fmt.Sprintf("Break-glass account %s was disabled by %s %s.", id, actorKind, actorID)`. No other value enters it.
- Each value of the summary passes an allowlist of IDs and kinds. A sink that renders HTML must still encode the summary.
- Attributes: `principal.id`, `actor.kind`, `actor.id`, `disabled.at` (the time of the entry, RFC 3339) and `working.remaining` (written by the store).

The store adapters, in each dialect:

- They check `n.Validate` and the scope before the transaction.
- In the transaction (`inRevokingTxOf` with `guardSiteAdministrator`, main), they read the row of the account and refuse a row that is not break-glass.
- They run the same disable logic as `DisablePrincipal` (main), with its floor guard.
- They call `countWorkingBreakGlass` (main) after the disable write.
- They append the notice with `appendNotifications` (main) and refuse a dedupe key that the outbox already holds.
- They add the three audit changes to the entry. `inRevokingTxOf` then appends the entry in the same transaction.
- The revocation journal of maintenance mode records the disable, as for `DisablePrincipal`.

`Store.DisablePrincipal`, in each dialect, reads the row of the account at the start of its transaction. A break-glass row returns `ErrBreakGlassNeedsNotice`. A comment names it as a defense-in-depth layer that does not rely on the service or the handler.

HTTP:

- The disable handler reads the target before the store write. A failed read refuses the disable. A kind that `principal.ParseKind` refuses (pkg/principal/principal.go:127) refuses the disable with 500 and the reason `principal.invalid`.
- A break-glass target goes to `DisableBreakGlass`. Any other target goes to `DisablePrincipal` (main).
- Each refusal writes the one failure entry of `servePrincipalChange`. Its action is `server:manage-principals` (pkg/identity/identity.go:302).
- The reason of that entry: `principal.break-glass-notice-failed` for ErrBreakGlassNoticeFailed, `principal.break-glass-notice-refused` for ErrNotBreakGlass and ErrBreakGlassNeedsNotice, `principal.break-glass-notice-unavailable` for ErrBreakGlassNoticeUnavailable.
- Each refusal of a break-glass target writes one Warn log line with the account ID and the cause.

Startup:

```go
// pkg/dustpan/area_installation.go, in newServerHandler:
if in.principals != nil && !in.principals.WritesBreakGlassNotice() {
	in.logger.Warn("break-glass disable notice: the principal store cannot write the notice " +
		"in the transaction of the disable, so each disable of a break-glass account is refused")
}
```

## Structure

- `pkg/notify/notify.go`: NEW const `BreakGlassDisabled` and its line in `Types()`.
- `pkg/principal/`: NEW port `BreakGlassNoticeStore`, NEW errors, NEW attribute keys, NEW methods `DisableBreakGlass` and `WritesBreakGlassNotice`. The package imports `pkg/notify`; `pkg/notify` does not import `pkg/principal`.
- NEW `pkg/principal/principaltest/breakglass_notice.go`: the conformance suite `RunBreakGlassNoticeStore`.
- `internal/store/postgres/principals.go` and `internal/store/sqlite/principals.go`: NEW method `DisableBreakGlassWithNotice`. `DisablePrincipal` refuses a break-glass row. Each runs the conformance suite.
- `pkg/principal/service.go`: `DisablePrincipal` (line 457) refuses a break-glass target.
- The conformance tests on main that disable a break-glass account with `DisablePrincipal` call `DisableBreakGlassWithNotice` instead. Candidates: `pkg/principal/principaltest/breakglass.go`, `breakglass_count.go` and `pkg/store/storetest/maintenance_break_glass.go`.
- NEW `internal/signinsvc/breakglass_disable_test.go`: the store refusal on the sign-in path.
- `internal/errcode/catalog_principal.go`: the three NEW codes and their specs.
- `internal/api/server/principals.go`: `disablePrincipal` gets its own body, and the enable keeps `switchPrincipal`. `classifyBreakGlass` (line 1382) maps the NEW errors.
- `internal/api/server/audit.go`: `refusalReason` (line 57) maps the NEW errors to their codes, and the unknown kind to `principal.invalid`.
- `pkg/dustpan/area_installation.go`: the Warn line in `newServerHandler`.
- The generated files of the error catalog come from their generators (`make generate`): `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`.
- `e2e/break_glass_test.go`: the step that reads the notice from the outbox after a disable.
- `docs/guides/break-glass-accounts.md`: the notice.

## Risks

- A notice flood: one disable gives one notice, and the guard of keep-two-working-break-glass limits the count of disables.
- The notice text names the actor. The text holds the stable ID of the account and the subject of the actor. A display name never enters it.
- A down outbox table blocks each disable of a break-glass account. This is the intended fail-closed result. The administrator can try again.
- A duplicate dedupe key could skip the append. The store refuses the disable in that case, so the skip can never commit a disable alone.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Store adapter, step 1 (boundary) | Refuses a notification that fails `Validate` or is not in the server scope, before the transaction. | Conformance rows: an invalid notice and an other-scope notice store no disable. |
| Store adapter, step 4 (object check) | Reads the flag of the row in the transaction and refuses an account that is not break-glass. | Conformance row: a person account is refused with ErrNotBreakGlass, and nothing is stored. |
| Store adapter `DisablePrincipal`, step 4 (object check) | Reads the row in the transaction and refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain disable of one of two working accounts is refused, and nothing is stored. |
| Store adapter, step 3 (limit) | The audit entry of the disable names the notice type, the dedupe key and the working count. | Conformance row: read the stored entry and check the three changes. |
| Store adapter, step 5 (fail closed) | A failed append, audit write or disable write rolls back the whole transaction. A held dedupe key refuses the disable. | Adapter tests on both dialects: a trigger breaks each insert. Conformance row: a dedupe-key collision. |
| Service, step 1 (boundary) | Refuses an ID that is not a principal ID, an unknown caller kind, and an empty or control-character subject. | Rows of the `DisableBreakGlass` table, one for each field. |
| Service, step 2 (encode) | The summary is a fixed template of IDs. A display name with CR, LF or markup never reaches it. | Row: the store returns a display name with CR, LF and `<b>`. The summary equals the template. |
| Service, step 3 (limit) | One notice for each call. The attribute values are IDs, a kind and a time. | Row: the store fake gets one notification with the four service keys only. |
| Service, step 4 (object check) | Reads the account by stable ID and refuses an account that is not break-glass. | Row: the store returns a record with `BreakGlass` false. The store write is not called. |
| Service, step 5 (fail closed) | A store that does not meet the port refuses with ErrBreakGlassNoticeUnavailable before any write. | Row: a store without the method. No write is called. |
| Service `DisablePrincipal`, step 4 (object check) | Refuses a break-glass target with `ErrBreakGlassNeedsNotice` after `loadGuardedPrincipal`. | Row: the fake store returns a break-glass record. The store write is not called. |
| Sign-in service (store caller) | Gets the store refusal for a break-glass account and stores nothing. | Row: the lookup returns a break-glass record. The store refuses, and the account stays enabled. |
| HTTP handler, step 1 (boundary) | A failed read of the target, or a kind that `ParseKind` refuses, refuses the disable before the store write. | Rows: the store read fails; the stored kind is `robot`. Each row asserts no stored disable and one failure entry. |
| HTTP handler, step 4 (object check) | Sends a break-glass target to `DisableBreakGlass` and any other target to `DisablePrincipal`. | Rows: a person disable stores no notice; a break-glass disable stores one. |
| HTTP handler, step 5 (fail closed) | Each NEW error answers 500 with its code and writes one failure entry. | Rows: the store fake returns each NEW error. Each row asserts the code, the reason and no stored disable. |

## Diagrams

```mermaid
sequenceDiagram
  participant A as Administrator
  participant H as Disable handler
  participant S as Principal service
  participant D as Principal store
  A->>H: POST /api/server/principals/{id}/disable
  H->>S: GetPrincipal (kind, break-glass flag)
  H->>S: DisableBreakGlass(entry, caller, id)
  S->>D: GetPrincipal(id)
  S->>D: DisableBreakGlassWithNotice(id, entry, notice)
  Note over D: One transaction under the server audit scope lock: read flag, floor guard, disable, count, append notice, add audit changes, append audit entry
  D-->>S: committed, or rolled back with an error
  S-->>H: result
  H-->>A: 200, or 500 with the code
```

## Quality attributes

- Observability: the notice and the audit entry of the disable name the account and the actor. The notice names the working count. A refusal writes a failure entry and a Warn log line.
- Reliability: the disable and its notice commit together. A disable never exists without its notice.
- Security: no free text from the caller or from the record enters the summary.

## Threat model

| STRIDE | Threat | Control |
| --- | --- | --- |
| Spoofing | A caller names another actor. | The actor comes from the session of the request, not from the body. |
| Spoofing | A caller marks an account as break-glass that is not one. | The service and the store read the stored record by stable ID. |
| Tampering | A crafted attribute or name breaks the notice. | The attribute keys are constants. The inputs pass allowlists. The summary is a fixed template. |
| Repudiation | An administrator denies the disable. | The notice and the audit entry name the actor, and they commit together. |
| Repudiation | A disable is stored without its notice. | The store writes both in one transaction. The service and the store refuse every other disable of a break-glass account. |
| Tampering | A caller puts markup in the subject. | The notice holds the stable ID of the actor, never the subject. |
| Information disclosure | The notice leaks account data. | The notice holds the stable ID, the actor and a count. |
| Denial of service | Many disables flood the outbox. | The floor guard limits the disables. The outbox has its own limits. |
| Elevation of privilege | A non-administrator reads the notice. | The recipients are the administrators. |

## Failure modes

All failures roll back. Nothing is stored, and the caller gets an error.

| Failure | Result |
| --- | --- |
| The append to the outbox fails. | The disable and its audit entry are not stored. The caller gets 500 with `principal.break-glass-notice-failed`. A failure entry and a Warn log line exist. |
| The outbox already holds the dedupe key. | The same result as a failed append. |
| The disable write or the audit write fails. | No notice is stored. The caller gets 500. A failure entry exists when the audit store can write it. When it cannot, the Warn log line is the record. |
| A plain disable reaches a break-glass account. | The service or the store refuses it with `ErrBreakGlassNeedsNotice`. Nothing is stored. |
| The floor guard refuses the disable. | No notice is stored. The caller gets the code of the guard. |
| The account is not a break-glass account. | The handler calls `DisablePrincipal`. A direct call of `DisableBreakGlass` is refused with ErrNotBreakGlass. |
| The stored kind of the target is not known, or the read fails. | The disable is not stored. The caller gets 500 or the code of the read error. A failure entry exists. |
| The store does not meet the port. | A Warn log line at startup. The disable of a break-glass account is not stored. The caller gets 500 with `principal.break-glass-notice-unavailable`. |
