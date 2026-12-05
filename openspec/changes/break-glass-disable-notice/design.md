## Context

A break-glass account is a recovery path. The disable of one is a change that every administrator needs to know. Main stores an audit entry of the disable and sends no notice. The removal alert service already sends a notice of a different kind to the administrators, through the outbox of the server scope. This design adds a second service to that package and reuses its ports.

## Decisions

1. **Channel.** The notification outbox of the server scope. The sinks that the operator configured deliver the notice. No new channel kind exists.
2. **Recipients.** `notify.Recipient{Admins: true}`. The set is stored as the administrator grants. No code rule names a person.
3. **Place of the call.** The disable handler `disablePrincipal` calls `Notify` after the principal service stores the disable. The disable and the notice are two writes, so the notice cannot undo the disable.
4. **Failure.** A failed append returns an error that wraps the cause. The service writes an audit entry of outcome failure. The disable stays stored. A rollback would restore an account that an administrator chose to disable.
5. **Type.** One new type, `break-glass.disabled`, in the catalog `Types()`. The type has a test that the catalog and the constants agree.
6. **Reuse.** `NewDisableNotice` takes the same ports as `New` of the removal alert, without the removal log and the member list. The two services share no state.
7. **Wiring (lead decision, option 1).** The handler reads the service from the NEW field `BreakGlassDisableNotice` of `server.Config`. `newServerHandler` in `pkg/dustpan/area_installation.go` builds it and sets the field. An unwired service is not reachable, so it does not ship.
8. **The outbox is its own field.** `audit.Store` cannot also be a `notify.Outbox`, because both have a method `Append` with other signatures. The NEW field `outbox notify.Outbox` of `serverHandlerInputs` carries the outbox.
9. **No outbox.** When the server has no outbox, the field stays nil. A disable of a break-glass account then fails closed before the store write: 500, with an audit entry of outcome failure.

## Contract

All names in this section are NEW.

```go
// pkg/notify
const BreakGlassDisabled Type = "break-glass.disabled" // NEW, listed in Types()

// pkg/principal
const ActionBreakGlassDisableNotice = "principal:break-glass-disable-notice" // NEW

// internal/removalalertsvc (NEW file breakglass_disable.go)
type DisableNotice struct{ /* unexported ports: Outbox, Audit, Logger, Now */ }

// NewDisableNotice (NEW) returns ErrMissingDependency (main) when a port is nil.
func NewDisableNotice(cfg Config) (*DisableNotice, error)

// Notify (NEW) appends one notice to the outbox of @server and writes one audit
// entry. On an append failure it returns an error that wraps the cause and
// writes an audit entry of outcome failure.
func (n *DisableNotice) Notify(ctx context.Context, accountID, actorKind, actorID string, remaining int64) error
```

- Notification: type `break-glass.disabled`, severity warning, recipients `Recipient{Admins: true}`.
- NEW attribute keys: `principal.id`, `actor.kind`, `actor.id`, `enabled.remaining`, `disabled.at`.
- HTTP: a failed notice after the disable answers 500; the disable stays stored.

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

// in newServerHandler, when in.outbox is not nil:
notice, err := removalalertsvc.NewDisableNotice(removalalertsvc.Config{
	Log: nil, Members: nil, Outbox: in.outbox, Audit: in.extras.audit,
	Logger: in.logger, Now: in.now, Limits: nil,
})
```

## Structure

- `pkg/notify/notify.go`: NEW const `BreakGlassDisabled` and its line in `Types()`.
- `pkg/principal/`: NEW const `ActionBreakGlassDisableNotice`, `principal:break-glass-disable-notice`.
- `internal/removalalertsvc/breakglass_disable.go` (NEW): `DisableNotice`, `NewDisableNotice`, `Notify`.
- `internal/api/server/server.go`: NEW field `BreakGlassDisableNotice` of `Config`, NEW field `breakGlassNotice` of `Handler`, set in `newHandlerFields`.
- `pkg/dustpan/area_installation.go`: NEW field `outbox` of `serverHandlerInputs`, NEW function `outboxOf`, and the call of `NewDisableNotice` in `newServerHandler`.
- `pkg/dustpan/dustpan.go`: the `serverHandlerInputs` literal sets `outbox: outboxOf(cfg.sinks.store)`.
- The literals of `server.Config` in 30 files get the NEW field. A struct-field preflight adds it first (tasks.md, task 2.0).
- `internal/api/server/principals.go`: the disable handler calls the notice after the disable.
- `e2e/break_glass_test.go`: the step that shows the notice entry after a disable.
- `docs/guides/break-glass-accounts.md`: the notice.

## Risks

- A notice flood: one disable gives one notice, and the guard of keep-two-working-break-glass limits the count of disables.
- The notice text names the actor. The text holds the stable ID and no free text from the caller.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Port adapter (outbox) | Rejects an attribute key with an invalid character. | Hostile key in the attributes table. |
| Service | Refuses a principal that is not a break-glass account. Refuses an empty actor. Fails closed with an audit entry. | Table of hostile inputs for `Notify`. |
| HTTP handler | Calls the notice only after a stored disable of a break-glass account. Refuses the disable of a break-glass account when no notice service is wired. | Handler test: a failed disable sends no notice. Handler test: a nil `BreakGlassDisableNotice` gives 500 and no stored disable. |

## Diagrams

```mermaid
sequenceDiagram
  participant A as Administrator
  participant H as Disable handler
  participant S as Principal service
  participant N as DisableNotice
  participant O as Outbox @server
  A->>H: POST /api/server/principals/{id}/disable
  H->>S: DisablePrincipal
  S-->>H: stored
  H->>N: Notify(account, actor, remaining)
  N->>O: Append(break-glass.disabled)
  N->>N: Audit entry
  H-->>A: 200
```

## Quality attributes

- Observability: the notice and its audit entry name the account, the actor and the remaining count.
- Reliability: a failed notice never hides a stored disable. The error reaches the caller and the audit log.
- Security: no free text from the caller enters the notice.

## Threat model

| STRIDE | Threat | Control |
| --- | --- | --- |
| Spoofing | A caller names another actor. | The actor comes from the session of the request, not from the body. |
| Tampering | A crafted attribute breaks the notice. | The attribute keys are constants. The values are stable IDs and numbers. |
| Repudiation | An administrator denies the disable. | The notice and the audit entry name the actor. |
| Information disclosure | The notice leaks account data. | The notice holds the stable ID, the actor and a count. |
| Denial of service | Many disables flood the outbox. | The floor guard limits the disables. The outbox has its own limits. |
| Elevation of privilege | A non-administrator reads the notice. | The recipients are the administrators. |

## Failure modes

| Failure | Result |
| --- | --- |
| The outbox is down. | The disable stays stored. The caller gets an error. An audit entry of outcome failure exists. |
| The audit write fails. | The caller gets an error that wraps both causes. |
| The account is not a break-glass account. | No notice. |
| The server has no outbox. | The disable of a break-glass account is not stored. The caller gets 500. An audit entry of outcome failure exists. |
