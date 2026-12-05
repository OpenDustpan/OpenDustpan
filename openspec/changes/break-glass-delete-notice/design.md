## Context

The change break-glass-disable-notice gives the disable of a break-glass account a notice that commits with it. A delete removes the same recovery path. The lead decided on 2026-12-05 that a delete also sends a notice. This design reuses the port, the checks and the notice shape of the disable notice.

## Decisions

1. **Same port.** `principal.BreakGlassNoticeStore` gets two NEW methods: `DeleteBreakGlassWithNotice` for an account of the installation, and `DeleteNamespaceBreakGlassWithNotice` for an account of a namespace. A store that meets the port meets all its methods.
2. **Same notice shape.** The type is `break-glass.deleted`. The recipients, the scopes, the summary template, the actor rules and the dedupe rules are those of the disable notice.
3. **One transaction.** The store writes the delete, its audit entry and the notice in one transaction. For an installation account, this is the transaction of `endRecord` (main), with no fence. For a namespace account, it is the fenced transaction of `DeleteNamespacePrincipal` (main), and the store checks the fence in it.
4. **One path.** Only `DeleteBreakGlassWithNotice` and `DeleteNamespaceBreakGlassWithNotice` delete a break-glass account. These refuse a break-glass target with `ErrBreakGlassNeedsNotice`, and each refusal is its own layer:
   - `Service.DeletePrincipal` (pkg/principal/service.go).
   - `Service.removeStoredPrincipal` (pkg/principal/service.go), which `Service.DeleteNamespacePrincipal` calls.
   - `endNamespacePrincipal` (pkg/principal/namespace.go).
   - `Store.DeletePrincipal`, in each dialect. It reads the row in its transaction.
   - `Store.DeleteNamespacePrincipal`, in each dialect. It reads the row in its fenced transaction.
5. **Maintenance mode.** The delete of a break-glass account is refused in maintenance mode with `maintenance.ErrInMaintenance` (main). The server answers 503 with the code `maintenance.in-maintenance` and writes one failure audit entry. No delete, no notice and no journal entry is stored. The delete route stays off `maintenance.ReducingRoutes()`, so the revocation journal gets no new kind. The operator uses the disable, which works in maintenance mode.
6. **Namespace delete.** A namespace delete that ends break-glass accounts appends one `break-glass.deleted` notice for each account. The notices go to the outbox of @server, for the installation administrators, in its transaction. If it cannot append a notice, the namespace delete fails and changes nothing. No such path is on main on 2026-12-05 (task 0.3), so this change adds no code for it. The requirement binds a later change that adds one.
7. **Error text.** `ErrBreakGlassNeedsNotice` comes from break-glass-disable-notice. This change sets its text to "a break-glass account is disabled or deleted only with its notice", and names both methods in its doc comment.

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
```

The notice: type `break-glass.deleted`, severity warning, dedupe key `break-glass.deleted/<account ID>/<delete time in Unix milliseconds>`. Summary: `fmt.Sprintf("Break-glass account %s was deleted by %s %s.", id, actorKind, actorID)`. The attribute `working.remaining` is the count of working accounts after the delete. The delete of a disabled account does not change it.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Store adapter, step 1 | Refuses an invalid notice before the transaction. | Conformance row: an invalid notice stores no delete. |
| Store adapter, step 4 | Reads the row in the transaction and refuses an account that is not break-glass. | Conformance row: a person account is refused with ErrNotBreakGlass. |
| Store `DeleteNamespaceBreakGlassWithNotice`, step 4 (fence) | Checks the fence in the transaction of the delete. | Conformance rows: a fence of another namespace (ErrInvalid) and a stale fence (`namespace.ErrFenced`) each store nothing. |
| Store `DeletePrincipal`, step 4 | Refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain delete of one of two working installation accounts stores nothing. |
| Store `DeleteNamespacePrincipal`, step 4 | Refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain delete of one of two working namespace accounts stores nothing. |
| Store adapter, step 5 | A failed append rolls back the delete. A held dedupe key refuses the delete. | Adapter tests with a trigger on both dialects. |
| Store adapter, step 5 (maintenance) | Both delete-with-notice methods return `maintenance.ErrInMaintenance` in maintenance mode. | Conformance rows: no delete, no notice, no audit entry of the delete and no journal entry. |
| Service, steps 1 to 5 | The checks of `DisableBreakGlass`. | The rows of the `DeleteBreakGlass` table. |
| Service `DeleteBreakGlass`, step 5 (maintenance) | Returns `maintenance.ErrInMaintenance` from the store unchanged, and calls no other delete. | Row with a fake store that returns `maintenance.ErrInMaintenance`. |
| Service `DeletePrincipal`, step 4 | Refuses a break-glass target. | Row with a fake store that returns a break-glass record. |
| Service `removeStoredPrincipal`, step 4 | Refuses a break-glass target. | Row through `DeleteNamespacePrincipal`, with a fake store that returns a break-glass record. |
| Service `endNamespacePrincipal`, step 4 | Refuses a break-glass target. | Row with a fake store that returns a break-glass record. |
| HTTP handler | Sends a break-glass target to `DeleteBreakGlass`. | Rows: a person delete stores no notice; a break-glass delete stores one. |
| HTTP handler, step 5 (maintenance) | Answers 503 with `maintenance.in-maintenance` and one failure audit entry. | Row in maintenance mode: no delete and no notice is stored. |
| Reducing routes | The delete routes of a principal are not on the list. | Route test row that reads `maintenance.ReducingRoutes()`. |

## Risks

- A test on main that deletes a break-glass account with `DeletePrincipal` or `DeleteNamespacePrincipal` must move to a new method. Task 0.2 lists them.
- An operator in maintenance mode cannot delete a break-glass account. The disable removes the same access, and the error names the command that helps.
