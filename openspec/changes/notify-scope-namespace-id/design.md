## Context

Each notification row keys on the namespace name. A namespace that is deleted and made again under the same name inherits the sinks, subscriptions, notifications, cursors, and deliveries of the old namespace. A namespace ID is stable and a new namespace gets a new one, so a row keyed by the ID never reaches the new namespace.

The unit filter that matches a stack name is a separate bug and stays out. No namespace delete route exists, so no delete of the rows is defined here.

## Decisions

1. **One scope type keyed by the ID.** The NEW type `notify.Scope` holds a namespace ID and a display name, or the installation scope `@server`. Only the NEW constructors `notify.NewNamespaceScope(id, name)` and `notify.ServerScope()` make a valid value; the zero value is invalid and fails validation. `Notification.Scope`, `Sink.Scope`, `Subscription.Scope`, `Delivery.Scope`, `CursorMove.Scope`, and `ClaimRequest.Scope` take this type. The ID is the key; the name is a label for people only.
2. **Compare the ID everywhere, show the name everywhere.** `ScopeActions`, `Route`, `SendsFor`, and `BeforeAttempt` compare the scope ID. The webhook payload and the chat message use the display name. The sink and subscription answers keep the `namespace` field as the display name, so the wire shape does not change. The `scope` of the sink references (`notification_sink_refs`) and of the sink secrets (`notification_sink_secrets`) is the namespace ID, like every other notification row. Only the secret-store item scope, the scope of the sealed value in `secret.Service`, keeps the namespace name; the seal and the open take that name from `notify.Scope`, which holds both.
3. **Resolve the ID at the service boundary.** The subscriptions service resolves the namespace ID through `Namespaces.Get` or `WritableHere` and passes the ID to the port methods. The store reads, writes, and compares the ID in `inScopedTx` with the fence check in the same transaction. The notification queries read the display name from the namespace row. Backup rows carry the ID.

4. **The reader compares the scope ID with the live namespace.** The authorizer matches grants by the namespace name (`pkg/identity/identity.go:790`, `:1153`). A scope that holds the ID of an old namespace and the name of a new one would take the grants of the new one. `newNotifyReader` takes a namespace getter, `CanRead` reads the namespace by `n.Scope.Name()`, and a missing namespace or an ID that differs gives a denial entry and `false`. The denial writer is a required argument: a reader without it records nothing, so the constructor refuses nil. This keeps the model of ADR 220 until its grant change lands; a namespace-ID object in `pkg/identity` is a separate change.

## Structure

`notify.Scope` with unexported fields and the two constructors of decision 1 is the structure that makes a name-keyed row impossible: a caller cannot build a scope without an ID, and the store never sees a bare name. The zero value fails validation, so a forgotten constructor call is refused.

No custom analyzer and no new tool. The rewrite of the call sites starts from the search in the proposal and moves each group in one commit: domain, service, API answers, store adapters, and backups.

## Risks

- A reader that joins the scope text to a namespace name finds no row. The conformance case with a deleted and remade namespace catches a name comparison.
- Sink references and sink secrets keyed by the name stay readable only by a reader that joins by name. The conformance case with a namespace made again for both tables catches it.
- A backup from before the change holds names. The restore maps each name through the namespace row or refuses the row with a named error; it never writes a name into the ID column.

## Contract

The production `notify.Reader` (`pkg/dustpan/notify_reader.go`, NEW):

- `type notifyReader struct` (NEW, unexported fields: the principal service, the namespace getter, the authorizer and the denial writer).
- `func newNotifyReader(principals *principal.Service, namespaces namespaceGetter, authz identity.Authorizer, denials denialWriter) (*notifyReader, error)` (NEW): returns an error when any argument is nil. `namespaceGetter` and `denialWriter` are NEW unexported interfaces: `Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)` and `Deny(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string) error` (one denial audit entry through the shared denial limiter).
- `func (r *notifyReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error)` (NEW): reads the principal by its stable ID; an unknown or a disabled principal gives `false, nil`; for a namespace scope reads the live namespace by `n.Scope.Name()` and, when it is missing or its ID differs from `n.Scope.ID()`, writes one denial entry and gives `false, nil`; for each action of `notify.ScopeActions(n)` checks the object of the live namespace name, plus the unit read action for a unit notification; an authorizer answer that wraps `identity.ErrDenied` writes one denial entry and gives `false, nil`; any other error, including an error of the namespace getter or of the denial writer, gives `false, err`, so the caller sends nothing.

Stored schema: the `scope` column of each notification table (`notification_sinks`, `sinks`, `subscriptions`, `notifications`, `sequences`, `cursors`, `deliveries`) holds the namespace ID, or `@server` for the installation scope. The API answers, the webhook payload, and the chat message hold the namespace name. No new error code: unknown scope and missing row use the existing `not-found` shape.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | Resolve the namespace name to its ID before any read or write; refuse an empty ID. | List the sinks of a remade namespace; the new namespace lists none. |
| domain | Compare scope IDs in routing, matching, and claim checks; a name match with a different ID does not match. | Build two scopes with the same name and different IDs; the subscription of the other ID does not match. |
| store | Write, read, and compare the ID column under the fence in the same transaction. | Store a row by name; the conformance case finds the old rows. |
| handler | Pass the path namespace through ID resolution; answer with the display name. | Read a sink of a remade namespace; the answer holds the name and the list holds no old row. |
| reader | Compare the scope ID with the live namespace ID; fail closed on a getter, authorizer or denial writer error; deny on unknown or disabled principal; write a denial entry for each refusal. | Give a principal of the new namespace a notification with the old ID and the live name; the answer is deny and one entry exists. |
| reader constructor | Refuse a nil principal service, namespace getter, authorizer or denial writer. | Build the reader with a nil denial writer; the constructor returns an error. |
