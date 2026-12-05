## Context

A break-glass account is a recovery path. The disable of one is a change that every administrator needs to know. Main stores an audit entry of the disable and sends no notice. The removal alert service already sends a notice of a different kind to the administrators, through the outbox of the server scope. This design adds a second service to that package and reuses its ports.

## Decisions

1. **Channel.** The notification outbox of the server scope. The sinks that the operator configured deliver the notice. No new channel kind exists.
2. **Recipients.** `notify.Recipient{Admins: true}`. The set is stored as the administrator grants. No code rule names a person.
3. **Place of the call.** The disable handler `disablePrincipal` calls `Notify` after the principal service stores the disable. The disable and the notice are two writes, so the notice cannot undo the disable.
4. **Failure.** A failed notice returns an error that wraps the cause. The service writes an audit entry of outcome failure and one Warn log line with the account ID and the cause. The disable stays stored. A rollback would restore an account that an administrator chose to disable.
5. **Type.** One new type, `break-glass.disabled`, in the catalog `Types()`. The type has a test that the catalog and the constants agree.
6. **Reuse.** `NewDisableNotice` takes the same ports as `New` of the removal alert, without the removal log, the member list and the limits. The two services share no state.
7. **The service reads the account.** `NewDisableNotice` takes the NEW port `BreakGlassReader` as its second argument. It is not a field of the shared `Config`, so `New` of the removal alert does not change. `Notify` reads the account by stable ID. It does not trust the handler to say that the account is break-glass.
8. **Wiring (lead decision, option 1).** The handler reads the service from the NEW field `BreakGlassDisableNotice` of `server.Config`. `newServerHandler` in `pkg/dustpan/area_installation.go` builds it and sets the field. An unwired service is not reachable, so it does not ship.
9. **The outbox is its own field.** `audit.Store` cannot also be a `notify.Outbox`, because both have a method `Append` with other signatures. The NEW field `outbox notify.Outbox` of `serverHandlerInputs` carries the outbox.
10. **No outbox.** When the server has no outbox, the field stays nil and `newServerHandler` writes one Warn log line at startup. A disable of a break-glass account then fails closed before the store write.
11. **The count is the working count.** `working.remaining` is the answer of `CountWorkingBreakGlass` after the disable. A working account is enabled and has a passkey and a grant. Main has no port that counts enabled accounts, so the notice names the count that exists.
12. **The summary is a fixed template.** It holds the account ID, the actor kind, the actor ID and the count. It never holds a display name or other free text.

## Contract

All names in this section are NEW, except the names that say "(main)".

```go
// pkg/notify
const BreakGlassDisabled Type = "break-glass.disabled" // NEW, listed in Types()

// pkg/principal
const ActionBreakGlassDisableNotice = "principal:break-glass-disable-notice" // NEW

// internal/errcode (catalog_principal.go)
const (
	PrincipalBreakGlassNoticeFailed      = "principal.break-glass-notice-failed"      // NEW
	PrincipalBreakGlassNoticeRefused     = "principal.break-glass-notice-refused"     // NEW
	PrincipalBreakGlassNoticeUnavailable = "principal.break-glass-notice-unavailable" // NEW
)

// internal/removalalertsvc (NEW file breakglass_disable.go)

// BreakGlassReader reads one principal by its stable ID and counts the
// working break-glass accounts. *principal.Service (main) meets it:
// pkg/principal/service.go:203 and pkg/principal/service.go:341.
type BreakGlassReader interface {
	// GetPrincipal returns the principal id, or an error that wraps
	// principal.ErrNotFound (main).
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
	// CountWorkingBreakGlass returns the number of working break-glass
	// accounts at the time at, or principal.ErrBreakGlassUnavailable (main).
	CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error)
}

var (
	// ErrNoticeRefused reports an input or an account that the notice refuses.
	ErrNoticeRefused = errors.New("the break-glass disable notice was refused")
	// ErrNoticeFailed reports a read, a count or a write that failed.
	ErrNoticeFailed = errors.New("the break-glass disable notice could not be written")
)

type DisableNotice struct{ /* unexported: cfg Config (Outbox, Audit, Logger, Now), reader BreakGlassReader */ }

// NewDisableNotice returns ErrMissingDependency (main) when Outbox, Audit,
// Logger, Now or reader is nil. It ignores Log, Members and Limits.
func NewDisableNotice(cfg Config, reader BreakGlassReader) (*DisableNotice, error)

// Notify checks the input, reads the account by stable ID, counts the
// working break-glass accounts, appends one notice to the outbox of @server
// and writes one audit entry of outcome success. It refuses with an error
// that wraps ErrNoticeRefused when the input is not valid, the account is
// not break-glass, or the account is still enabled. It returns an error that
// wraps ErrNoticeFailed and the cause when the read, the count or the append
// fails. Each refusal and failure writes one audit entry of outcome failure
// and one Warn log line with the account ID and the cause.
func (n *DisableNotice) Notify(ctx context.Context, accountID, actorKind, actorID string) error
```

The input checks of `Notify` are allowlists. An input that fails is refused, never changed:

- `accountID`: starts with `principal.IDPrefix` (pkg/principal/principal.go:184), and `ident.Valid(accountID, 64)` is true (internal/ident/ident.go:64).
- `actorKind`: one of `person`, `service`, `workload`, `agent` or the empty value. The empty value is the bootstrap token, which has no record. The attribute then holds `unknown`.
- `actorID`: the subject of the caller (`identity.Principal.Subject`, pkg/identity/identity.go:46). `identity.Principal` holds no record ID. It is 1 to 256 bytes of valid UTF-8 with no control character.

The notice:

- Type `break-glass.disabled`, severity warning, recipients `Recipient{Admins: true}`, scope @server, the zero fence.
- Summary: `fmt.Sprintf("Break-glass account %s was disabled by %s %s. Working break-glass accounts that stay: %d.", accountID, actorKind, actorID, remaining)`. No other value enters it.
- NEW attribute keys: `principal.id`, `actor.kind`, `actor.id`, `working.remaining`, `disabled.at`. `disabled.at` is the stored `DisabledAt` of the account, in RFC 3339.

The audit entries of `Notify` all have the action `principal:break-glass-disable-notice`, scope @server, the actor ID as subject and `principal.Ref(accountID)` as object (pkg/principal/principal.go:766):

| Case | Outcome | Reason |
| --- | --- | --- |
| Notice stored | success | empty |
| Invalid input, not break-glass, still enabled | failure | `principal.break-glass-notice-refused` |
| Read, count or append failed | failure | `principal.break-glass-notice-failed` |

HTTP:

- The disable handler reads the target before the store write. A failed read refuses the disable. A kind that `principal.ParseKind` refuses (pkg/principal/principal.go:127) refuses the disable with 500 and the reason `principal.invalid`.
- A break-glass target with a nil `breakGlassNotice` refuses the disable before the store write. The answer is 500 with the code `principal.break-glass-notice-unavailable`.
- The failure entry of that refusal is the route entry of `servePrincipalChange`. Its action is `server:manage-principals` (pkg/identity/identity.go:302). Its reason is `principal.break-glass-notice-unavailable`.
- An error from `Notify` after the disable answers 500. The code is `principal.break-glass-notice-failed`, or `principal.break-glass-notice-refused` for ErrNoticeRefused. The disable stays stored. The route writes no second failure entry, because `Notify` wrote one.

```go
// internal/api/server
type Config struct {
	// ...
	// BreakGlassDisableNotice sends the notice of a disabled break-glass
	// account. Nil makes each disable of a break-glass account fail closed
	// before the store write.
	BreakGlassDisableNotice *removalalertsvc.DisableNotice // NEW
}

type Handler struct {
	// ...
	breakGlassNotice *removalalertsvc.DisableNotice // NEW, from cfg.BreakGlassDisableNotice
}

// pkg/dustpan
type serverHandlerInputs struct {
	// ...
	outbox notify.Outbox // NEW: the notification outbox, or nil
}

func outboxOf(st notify.SinkStore) notify.Outbox // NEW

// in newServerHandler, when in.outbox and in.principals are not nil:
notice, err := removalalertsvc.NewDisableNotice(removalalertsvc.Config{
	Log: nil, Members: nil, Outbox: in.outbox, Audit: in.extras.audit,
	Logger: in.logger, Now: in.now, Limits: nil,
}, in.principals)

// in newServerHandler, when in.outbox is nil: one Warn line at startup.
in.logger.Warn("break-glass disable notice: the server has no notification outbox, " +
	"so each disable of a break-glass account is refused")
```

## Structure

- `pkg/notify/notify.go`: NEW const `BreakGlassDisabled` and its line in `Types()`.
- `pkg/principal/`: NEW const `ActionBreakGlassDisableNotice`, `principal:break-glass-disable-notice`.
- `internal/errcode/catalog_principal.go`: the three NEW codes and their specs.
- `internal/removalalertsvc/breakglass_disable.go` (NEW): `BreakGlassReader`, `ErrNoticeRefused`, `ErrNoticeFailed`, `DisableNotice`, `NewDisableNotice`, `Notify`.
- `internal/api/server/server.go`: NEW field `BreakGlassDisableNotice` of `Config`, NEW field `breakGlassNotice` of `Handler`, set in `newHandlerFields`.
- `internal/api/server/principals.go`: `disablePrincipal` gets its own body, and the enable keeps `switchPrincipal`. `classifyBreakGlass` (line 1382) maps the NEW errors. `servePrincipalChange` (line 493) writes no route failure entry for an error that wraps ErrNoticeRefused or ErrNoticeFailed.
- `internal/api/server/audit.go`: `refusalReason` (line 57) maps the NEW unavailable error to its code, and the unknown kind to `principal.invalid`.
- `pkg/dustpan/area_installation.go`: NEW field `outbox` of `serverHandlerInputs`, NEW function `outboxOf`, the call of `NewDisableNotice` and the Warn line in `newServerHandler`.
- `pkg/dustpan/dustpan.go`: the `serverHandlerInputs` literal sets `outbox: outboxOf(cfg.sinks.store)`.
- The literals of `server.Config` in 30 files get the NEW field. A struct-field preflight adds it first (tasks.md, task 2.0).
- The generated files of the error catalog come from their generators (`make generate`): `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`.
- `e2e/break_glass_test.go`: the step that shows the notice entry after a disable.
- `docs/guides/break-glass-accounts.md`: the notice.

## Risks

- A notice flood: one disable gives one notice, and the guard of keep-two-working-break-glass limits the count of disables.
- The notice text names the actor. The text holds the stable ID of the account, the subject of the actor and a count. A display name never enters it.
- Residual risk: a disable can be stored without its notice. This occurs when the read, the count, the append or the audit write fails after the commit. The disable is not undone.
- In that case the caller gets 500, and the failure entry and a Warn log line name the account ID and the cause. When the audit write fails too, only the Warn log line and the 500 answer remain.
- An administrator can still find the disable through its own audit entry, which commits with the disable.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Port adapter (outbox) | Rejects an attribute key with an invalid character. | Hostile key in the attributes table. |
| Port adapter (principal reader) | Returns ErrNotFound for an unknown ID, never a zero record. | The conformance suite of the principal store (main). |
| Service, step 1 (boundary) | Refuses an account ID that is not a principal ID, an unknown actor kind, and an empty or control-character actor ID. | Rows of the `Notify` table, one for each field. |
| Service, step 2 (encode) | The summary is a fixed template of IDs and a count. A display name with CR, LF or markup never reaches it. | Row: the mock returns a display name with CR, LF and `<b>`. The summary equals the template. |
| Service, step 3 (limit) | One notice for each call. The attribute values are IDs, a kind, a count and a time. | Row: the outbox mock gets one notification with the five keys only. |
| Service, step 4 (object check) | Reads the account by stable ID. Refuses an account that is not break-glass and an account that is still enabled. | Rows: the mock returns a record with `BreakGlass` false, and one with a zero `DisabledAt`. |
| Service, step 5 (fail closed) | A failed read, count, append or audit write returns an error. Each refusal and failure writes an audit entry of outcome failure and a Warn log line. | Rows: the mock read fails, the count fails, the outbox fails, the audit fails. Each row checks the entry and the log line. |
| HTTP handler, step 1 (boundary) | A failed read of the target, or a kind that `ParseKind` refuses, refuses the disable before the store write. | Rows: the store read fails; the stored kind is `robot`. Each row asserts no stored disable and one failure entry. |
| HTTP handler, step 4 (object check) | Calls `Notify` only for a break-glass target and only after a stored disable. | Rows: a refused disable sends no notice. A disable of a person that is not break-glass sends none. |
| HTTP handler, step 5 (fail closed) | Refuses the disable of a break-glass account when no notice service is wired. | Row: a nil `BreakGlassDisableNotice` gives 500, no stored disable and one failure entry with the reason `principal.break-glass-notice-unavailable`. |

## Diagrams

```mermaid
sequenceDiagram
  participant A as Administrator
  participant H as Disable handler
  participant S as Principal service
  participant N as DisableNotice
  participant R as BreakGlassReader
  participant O as Outbox @server
  A->>H: POST /api/server/principals/{id}/disable
  H->>S: GetPrincipal (kind, break-glass flag)
  H->>S: DisablePrincipal
  S-->>H: stored
  H->>N: Notify(account ID, actor kind, actor ID)
  N->>R: GetPrincipal(account ID)
  N->>R: CountWorkingBreakGlass
  N->>O: Append(break-glass.disabled)
  N->>N: Audit entry
  H-->>A: 200
```

## Quality attributes

- Observability: the notice and its audit entry name the account, the actor and the working count. A failure writes an audit entry and a Warn log line.
- Reliability: a failed notice never hides a stored disable. The error reaches the caller, the audit log and the log.
- Security: no free text from the caller or from the record enters the summary.

## Threat model

| STRIDE | Threat | Control |
| --- | --- | --- |
| Spoofing | A caller names another actor. | The actor comes from the session of the request, not from the body. |
| Spoofing | A caller marks an account as break-glass that is not one. | The service reads the stored record by stable ID. |
| Tampering | A crafted attribute or name breaks the notice. | The attribute keys are constants. The inputs pass allowlists. The summary is a fixed template. |
| Repudiation | An administrator denies the disable. | The notice and the audit entry name the actor. |
| Information disclosure | The notice leaks account data. | The notice holds the stable ID, the actor and a count. |
| Denial of service | Many disables flood the outbox. | The floor guard limits the disables. The outbox has its own limits. |
| Elevation of privilege | A non-administrator reads the notice. | The recipients are the administrators. |

## Failure modes

| Failure | Result |
| --- | --- |
| The outbox is down. | The disable stays stored. The caller gets 500. An audit entry of outcome failure and a Warn log line exist. |
| The read or the count of the reader fails after the disable. | The same result as an outbox failure. |
| The audit write fails. | The caller gets an error that wraps both causes. The Warn log line exists. |
| The account is not a break-glass account. | The handler does not call `Notify`. A direct call is refused with an audit entry of outcome failure. |
| The stored kind of the target is not known, or the read fails. | The disable is not stored. The caller gets 500 or the code of the read error. A failure entry exists. |
| The server has no outbox. | A Warn log line at startup. The disable of a break-glass account is not stored. The caller gets 500. An audit entry of outcome failure exists. |
