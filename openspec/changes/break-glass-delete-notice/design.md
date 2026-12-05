## Context

The change break-glass-disable-notice gives the disable of a break-glass account a notice that commits with it. A delete removes the same recovery path. The lead decided on 2026-12-05 that a delete also sends a notice. This design reuses the port, the checks and the notice shape of the disable notice.

## Decisions

1. **Same port.** `principal.BreakGlassNoticeStore` gets the NEW method `DeleteBreakGlassWithNotice`. A store that meets the port meets both methods.
2. **Same notice shape.** The type is `break-glass.deleted`. The recipients, the scopes, the summary template, the actor rules and the dedupe rules are those of the disable notice.
3. **One transaction.** The store writes the delete, its audit entry and the notice in one transaction, in `endRecord` (main) for an installation account and in the namespace delete path for a namespace account.
4. **One path.** Only `DeleteBreakGlassWithNotice` and the restore replay delete a break-glass account. `Service.DeletePrincipal`, `endNamespacePrincipal` and `Store.DeletePrincipal` refuse a break-glass target with `ErrBreakGlassNeedsNotice`. Each refusal is its own layer.
5. **Restore replay.** When the replay of a delete changes a break-glass row, it appends one `break-glass.deleted` notice in the replay transaction, with the same dedupe key. The outbox skips a key that it holds.
6. **Maintenance mode.** The delete with notice works in maintenance mode, as the disable with notice does.

## Contract

```go
// pkg/notify
const BreakGlassDeleted Type = "break-glass.deleted" // NEW, listed in Types()

// pkg/principal
const NoticeAttrDeletedAt = "deleted.at" // NEW

// BreakGlassNoticeStore (from break-glass-disable-notice) gets:
//
// DeleteBreakGlassWithNotice deletes the break-glass account id, writes the
// audit entry e and appends the notification n, in one transaction. Its
// errors are those of DisableBreakGlassWithNotice.
DeleteBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error

// DeleteBreakGlass has the checks of DisableBreakGlass.
func (s *Service) DeleteBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error
```

The notice: type `break-glass.deleted`, severity warning, dedupe key `break-glass.deleted/<account ID>/<delete time in Unix milliseconds>`. Summary: `fmt.Sprintf("Break-glass account %s was deleted by %s %s.", id, actorKind, actorID)`.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Store adapter, step 1 | Refuses an invalid notice before the transaction. | Conformance row: an invalid notice stores no delete. |
| Store adapter, step 4 | Reads the row in the transaction and refuses an account that is not break-glass. | Conformance row: a person account is refused with ErrNotBreakGlass. |
| Store `DeletePrincipal`, step 4 | Refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain delete of one of two working accounts stores nothing. |
| Store adapter, step 5 | A failed append rolls back the delete. A held dedupe key refuses the delete. | Adapter tests with a trigger on both dialects. |
| Service, steps 1 to 5 | The checks of `DisableBreakGlass`. | The rows of the `DeleteBreakGlass` table. |
| Service `DeletePrincipal` and `endNamespacePrincipal`, step 4 | Refuse a break-glass target. | Rows with a fake store that returns a break-glass record. |
| HTTP handler | Sends a break-glass target to `DeleteBreakGlass`. | Rows: a person delete stores no notice; a break-glass delete stores one. |

## Risks

- A test on main that deletes a break-glass account with `DeletePrincipal` must move to the new method. Task 0.2 lists them.
