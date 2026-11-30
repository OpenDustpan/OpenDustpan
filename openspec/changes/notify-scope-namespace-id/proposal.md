Issue: #2991.

## Problem

A namespace administrator deletes a namespace and creates another with the same
name. The new namespace lists the notification sinks and subscriptions of the
old one, because each notification row keys on the namespace name. The new
namespace also gets the old notifications, cursors and deliveries. A namespace
ID is stable and a new namespace gets a new one, so a row keyed by the ID never
reaches the new namespace. The unit filter that matches a stack name is a
separate bug; this change covers only the namespace-ID half.

## Evidence

- `pkg/notify/notify.go:254` — `Scope      namespace.Name` — a notification scope is a namespace name.
- `pkg/notify/route.go:89` — `Scope      namespace.Name` (sink); `pkg/notify/route.go:671` — `Scope     namespace.Name` (subscription); `pkg/notify/ports.go:71` — `Scope    namespace.Name` (cursor move); `pkg/notify/ports.go:253` — `Scope        namespace.Name` (delivery); `pkg/notify/ports.go:434` — `Scope namespace.Name` (claim request).
- `pkg/notify/route.go:532` — `type Filter struct {`; `pkg/notify/route.go:534` — `Objects     []string`; `pkg/notify/route.go:561` — `return matchList(f.Types, string(n.Type), ".*") && matchList(f.Objects, n.Object, "/*")` — the filter matches the object name text. This is the half that stays out.
- `internal/store/sqlite/migrations/0168_baseline.sql:1183-1192` — `CREATE TABLE notification_sinks (` with `scope      TEXT    NOT NULL,` and no foreign key. The same `scope` column is at lines 1195, 1204, 1210, 1230, 1235, 1243 and 1256.
- `pkg/namespace/namespace.go:97` — `// namespace gets a new ID, so rows that hold the old ID never reach the new` — the notification rows do not follow this rule.
- `pkg/notify/route.go:749` — `CanRead(ctx context.Context, id string, n Notification) (bool, error)` — the port's only input about the scope is `n.Scope`, a `namespace.Name`.
- `pkg/notify/notify_test.go:355` — `func (r reader) CanRead(_ context.Context, id string, _ notify.Notification) (bool, error) {` — the only implementation in the checkout is this test fake. No production adapter exists, so the claimed read leak after a recreated name cannot be verified here. The fix makes the namespace ID the only scope value, so the implementation can decide by ID.
- `pkg/notify/seal.go:325` — `scope, err := secret.NewScope(s.Scope, s.ID)` — the sink secret uses the sink scope as its secret item scope. A secret item is keyed by the namespace name, so the fix keeps the name for this one call and changes only the row key. The store resolves the name from the namespace row.
- `pkg/notify/webhook/encode.go:59` — `Scope:         n.Scope.String(),` and `pkg/notify/chat/sender.go:380` — `add("Namespace", n.Scope.String())` — the webhook payload and the chat message show the scope as text.
- `internal/api/notifications/handlers.go:106` — `ID: s.ID, Namespace: s.Scope.String(), Kind: string(s.Kind), Platform: s.Platform, Name: s.Name,` — the sink answer shows the scope as its `namespace` field.
- `pkg/identity/identity.go:790` — `func NamespaceObject(ns namespace.Name) Object {` — the only namespace object is built from the name. `pkg/identity/identity.go:1153` — `Authorize(ctx context.Context, p Principal, action Action, obj Object) error` — a grant matches the object by the namespace name. A reader that builds the object from a scope therefore gets the grants of the live namespace that holds that name. A caller that passes the ID of an old namespace and the name of a new namespace with the same name gets the grants of the new one.
- `internal/store/sqlite/sinks.go:100`, `:132`, `:193` and `internal/store/postgres/sinks.go:101`, `:133`, `:194` — `s.Scope.String()` is the `scope` value of the `notification_sink_secrets` and `notification_sink_refs` rows (queries `ListNotificationSinkSecrets`, `DeleteNotificationSinkSecret`, `ClaimNotificationSinkRef` in `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`). Both tables key on the namespace name today.
- No production delete of a namespace exists. The only delete is the test hook `internal/store/sqlite/inventory_changes_internal_test.go:44` (and the PostgreSQL counterpart). It deletes the namespace row and keeps the rows that name it; `pkg/store/storetest/lifecycle.go:1158` states that a purge does this. The notification rows therefore stay, and with the ID they reach no new namespace. A later delete of a namespace must remove them.

## Fix boundary

**IN**

- `pkg/notify/notify.go`, `pkg/notify/route.go` and `pkg/notify/ports.go`: add `notify.Scope` (NEW), a namespace ID and a display name, or the installation scope `@server`. Use it for the NEW field type of `Notification.Scope` (pkg/notify/notify.go:254), `Sink.Scope` (pkg/notify/route.go:89), `Subscription.Scope` (pkg/notify/route.go:671), `Delivery.Scope` (pkg/notify/ports.go:253), `CursorMove.Scope` (pkg/notify/ports.go:71) and `ClaimRequest.Scope` (pkg/notify/ports.go:434). The ID is the key; the name is a label.
- `pkg/notify/route.go`: `ScopeActions`, `Route`, `SendsFor` and `BeforeAttempt` compare the scope ID.
- `pkg/notify/webhook/encode.go` and `pkg/notify/chat/sender.go`: the payload and the chat message use the display name.
- `internal/api/notifications/handlers.go` and `internal/api/notifications/subscriptions.go`: the `namespace` field of the answers stays the display name.
- `pkg/notify/ports.go`: the `Outbox`, `Subscriptions` and `Deliveries` methods that name a scope take the ID.
- `internal/subscriptionsvc/subscriptionsvc.go`: `Create`, `List`, `Get`, `History`, `Redeliver` and `Caller` resolve the namespace ID through `Namespaces.Get` or `WritableHere` and pass it.
- `internal/store/sqlite/notifications.go` and `internal/store/postgres/notifications.go`: `inScopedTx`, `checkNotifyFence`, `commonScope`, `Append`, `After`, `Scopes`, `MoveCursor` read, write and compare the ID.
- `internal/store/sqlite/sinks.go` and `internal/store/postgres/sinks.go`: sink reads and writes. The `scope` of a `notification_sinks`, `notification_sink_refs` and `notification_sink_secrets` row is the namespace ID. Only the secret-store item scope (the sealed value in `secret.Service`) keeps the namespace name.
- `pkg/notify/seal.go`: `SinkSealer.sealValue` and `openValue` use the namespace name of the sink, not the row scope ID, for the secret item.
- `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`: the notification queries read the display name from the namespace row; regenerate the generated query code with `make generate`.
- `internal/store/sqlite/backup_notifications.go`, `internal/store/sqlite/backup_notification_sinks.go` and the PostgreSQL counterparts in `internal/store/postgres`: the backup rows carry the ID.
- `pkg/notify/notifytest/notifytest.go`: the conformance suite.
- `pkg/dustpan/notify_reader.go` (NEW): the production reader. It reads the live namespace by the name of the scope and refuses a scope whose ID differs. The denial writer is a required argument.

**OUT**

- The form of the unit filter: an exact unit or collection as an ID, and a pattern in its own field. It needs its own proposal.
- A foreign key from the notification tables to `namespaces`. The namespace delete and purge order is not defined.
- The delete of the rows of a deleted namespace. No namespace delete route exists.

## Check

- **Guard: the scope is the ID.** Test `TestNotificationConformance`, case "a namespace made again gets no notification rows", in `internal/store/sqlite` and `internal/store/postgres`. The case creates a namespace, a sink and a subscription, deletes the namespace row with the test hook, and creates a namespace with the same name. It lists the sinks and subscriptions of the new namespace. Mutation: store the namespace name in `scope`; the case finds the old rows.
- **Guard: the route compares the ID.** Test `TestRouteComparesTheScopeID` in `pkg/notify`. It builds two scopes with the same namespace name and different IDs. Mutation: compare names; the subscription of the other ID matches.
- **Guard: the reader refuses an ID that is not the live ID.** Test `TestCanReadUsesTheScopeID` with the first production `notify.Reader` implementation. It gives a principal of the new namespace a notification with the old ID and the live name. Mutation: remove the ID comparison in `CanRead`; the answer is true. No implementation exists today, so this test lands with it.
- **Guard: the refusal writes a denial entry.** Test `TestCanReadDenialEntry`. Each refusal of the hostile table writes one audit entry. Mutation: remove the write of the entry; the test finds no entry.
- **Guard: no reader without a denial writer.** Test `TestNewNotifyReaderRefusesNil`. A nil principal service, namespace getter, authorizer or denial writer gives an error. Mutation: remove the nil check of the denial writer; the constructor returns a reader that records nothing.
- **Guard: sink refs and sink secrets key on the ID.** Test `TestNotificationConformance`, case "a namespace made again gets no sink refs and no sink secrets". Mutation: write the name in `scope`; the new namespace finds the old refs and secrets.
- **Guard: the API resolves the ID.** Test `TestRecreatedNamespaceListsNoSinks` in `internal/api/notifications`. Mutation: pass the path namespace name to the service; the new namespace lists the old sinks.
- **Guard: the answers keep the name.** Test `TestSinkDocumentKeepsTheNamespaceName` in `internal/api/notifications` and `TestWebhookUsesTheNamespaceName` in `pkg/notify/webhook`. Mutation: use the ID in the answer or the payload; the tests fail.

## Contract

The production notify.Reader (pkg/dustpan/notify_reader.go, NEW):

- `type notifyReader struct` (NEW, unexported fields: the principal service, the namespace getter, the authorizer and the denial writer).
- `func newNotifyReader(principals *principal.Service, namespaces namespaceGetter, authz identity.Authorizer, denials denialWriter) (*notifyReader, error)` (NEW): returns an error when any of the four arguments is nil. `namespaceGetter` (NEW, unexported interface) has the one method `Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)`, which `namespace.Service` (pkg/namespace/namespace.go:371) satisfies. `denialWriter` (NEW, unexported interface) has the one method `Deny(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string) error`: it writes one denial audit entry through the shared denial limiter and returns an error when the entry cannot be written. No type on main fits: `denialFlush` (pkg/dustpan/dustpan.go:2413) only has `Flush(ctx)`, and the refusal recorder of the API adapters needs an HTTP request, which a reader does not have. The wiring change that later builds the reader adapts the recorder to this interface.
- `func (r *notifyReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error)` (NEW), the method of `notify.Reader`:
  - reads the principal by its stable ID through `principal.Service.GetPrincipal` (pkg/principal/service.go:174) and builds the `identity.Principal` as pkg/dustpan/triggers.go:280 does;
  - an unknown or a disabled principal: `false, nil`;
  - for a namespace scope: reads the live namespace through the method `Get` of `namespaceGetter` (NEW) with `n.Scope.Name()`. When the namespace does not exist, or its ID differs from `n.Scope.ID()`, it writes one denial entry and returns `false, nil`. The authorizer matches grants by the namespace name (pkg/identity/identity.go:790 and :1153), so this comparison is what stops a scope with an old ID and a live name from taking the grants of the new namespace. It is a defense-in-depth layer that does not rely on the store or on the service that built the scope;
  - for each action of `notify.ScopeActions(n)` (pkg/notify/route.go:722): the object is `identity.ServerObject()` when n.Scope is the server scope (`audit.ServerScope`), else `identity.NamespaceObject(live name)`; for a unit notification, also the read action of the unit through `identity.UnitObject`;
  - an authorizer answer that wraps `identity.ErrDenied`: one denial entry, then `false, nil`; any other error, and any error of the namespace getter other than not found, and any error of the denial writer: `false, err`, so the caller sends nothing (fail closed).
- The actions are those of main (pkg/notify/route.go:698-735), not new ones: `namespace:read`; `namespace:read-cost` for a cost or budget notification; `namespace:manage-notifications` for a settings notification; `server:observe` for the server scope; and `server:manage-notifications` for a settings notification of the server scope.

## ADR check

**ADR 145 decisions 1, 9, 12, 14 and 15 (not owner-tagged).** Decision 1: "a scope (a namespace or `@server`)". Decision 9: "each scope has its own sequence." Decision 12: "Each write carries a fence of the scope of its row." Decision 14: "A subscription routes the notifications of its scope that match its filter." Decision 15: the creator check through `notify.Reader`. Changed by ADR 248 (decision 9), ADR 146 (decision 5), ADR 149 (decisions 15 and 24), ADR 197 (decision 5), ADR 203 (decision 5), ADR 204 (decision 5), ADR 210, ADR 234, ADR 241, ADR 262, ADR 315 and ADR 334. The current rule is this ADR with those. The fix keeps the model and changes the stored key from the name to the ID. No conflict.

**ADR 362 decision 1 (owner).** "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only." Changed by ADR 363 (decision 2 only). The fix follows this decision for the notification rows. No conflict.

**ADR 220 decision 1 (owner, title).** "Each row that belongs to a namespace holds its namespace ID." Changed by ADR 273 (decision 12), ADR 286 (words), ADR 363, which extends decisions 1, 2 and 3, and ADR 393 (decision 12 only, not decision 1). The current rule is this ADR with ADR 273, 286, 363 and 393. ADR 220 decision 1 also lists the grants among the rows that hold the namespace ID. This change does not change the grants: they still match the namespace name until that work lands. The reader compares the scope ID with the live namespace ID, so the name match of a grant cannot cross to a namespace that was made again. The fix implements this decision for the notification tables. It conflicts with the order of ADR 363 decision 1: "RFC 103 step 8 comes before the work of ADR 220 decisions 1, 2 and 3. The design of that work can start before the move ends. Its implementation starts after the move." This fix is part of that work and starts before the move today. The conflict is in "Open questions".

**ADR 149 decision 10 (not owner-tagged).** "for a sink of a namespace, `secret.Service` with the secret scope of the namespace and the sink ID". The secret scope is the namespace name, as before. This change keeps it. Only the row key of the sink references and sink secrets becomes the ID. No conflict.

**ADR 250 decisions 3 and 5 (not owner-tagged), ADR 382, ADR 396.** Fail closed and record: every denial goes to the audit log. ADR 382 (decision from the owner, 15 November 2026) extends decision 3: a repeated refusal goes through the shared denial limiter, which writes the first entry of a key in a 1-minute window and counts the later ones. The denial writer of the reader writes through that limiter. ADR 396 extends decision 5: a refusal before a request is sent is a usage error without an entry; the reader refuses on the server, so it writes one. Each guard has its own test and its removal test. No conflict.

**ADR 42 decision 1 (not owner-tagged).** "The SQL part of a backup is in the `portable` format of this ADR. The server writes no other format, and it has no setting to select one." Changed by ADR 248 and ADR 253 (decision 4). The backup reads the notification rows. The value of `scope` changes; the format and the column list stay. No conflict.

## Open questions

none

Decided by the PM on 2026-11-09 from ADR 363 decision 1 (owner): the work of
ADR 220 decisions 1, 2 and 3 starts after RFC 103 step 8. This change is part
of that work, so it waits for the store move (the change `store-move` of PR B, not yet on main). It is not implemented before PR B merges.
