## Context

ADR 424 decides that a notification filter stores stable IDs and a tools selector, and no name patterns. RFC 146 option B gives the shape.

## Decisions

1. **A type that cannot hold a name.** `notify.ObjectEntry` has unexported fields. Only `notify.NewObjectEntry` makes one. It refuses a unit ID that does not start with `stk-` or `ws-`, a collection ID that does not start with `col-`, an ID with a character outside the ID grammar, and an unknown kind. So no code path can store a name, a reference or a pattern as an entry. The zero entry is refused by `Filter.Validate`, by the store codec and by the match.
2. **The match reads no name.** `Filter.Match(n, u)` compares `u.ID`, `u.CollectionID` and `u.Tool` of the unit that the router read by `n.ObjectID`. `n.Object` is read only for the `settings` entry, against `NotificationsObject(n.Scope)`.
3. **One read for each notification.** `notify.Route` reads the unit once, when a filter of an active subscription needs it, and never for a server notice or an object ID that is not a unit ID. A nil port with such a filter is `ErrInvalid`: the route fails closed.
4. **The reference is a label of the store.** A create and a replace read each ID and store the reference of the store. A reference that a caller sets never stays. A read shows the current reference.
5. **Defense in depth.** The handler builds each entry with `NewObjectEntry`; the service reads each ID in the namespace of the subscription; the store reads by the ID and the namespace ID together and checks the row; the codec checks each stored entry; the router checks the ID of the unit that the store answers; the match checks `u.ID == n.ObjectID`. Each check has its own test.

No structure removes the need for the read of each ID in the service: the ID grammar cannot say which namespace holds a unit. So the service read and its removal test stay.

## Contract

### Port

```go
type FilterObjects interface {
	// ErrNotFound: no live unit with this ID in the namespace of scope.
	// ErrInvalid: the server scope.
	FilterUnit(ctx context.Context, scope Scope, id string) (FilterUnit, error)
	// ErrNotFound, ErrInvalid as FilterUnit; ErrInvalid for an unknown kind.
	FilterReference(ctx context.Context, scope Scope, e ObjectEntry) (string, error)
}

type FilterUnit struct{ ID, Tool, Reference, CollectionID string }

func NewObjectEntry(kind EntryKind, id string) (ObjectEntry, error) // ErrInvalid
func (f Filter) Match(n Notification, u FilterUnit) bool
func Route(ctx context.Context, n Notification, subs []Subscription, r Reader, deny DenialWriter,
	objects FilterObjects) ([]Subscription, error)
```

The conformance suite is `notifytest.RunFilterObjects` (`pkg/notify/notifytest/filterobjects.go`).

### API

`POST` and `PUT /api/dustpan/v1/namespaces/{namespace}/subscriptions[/{subscription_id}]`, action `namespace:manage-notifications`. Request filter:

```json
{"types": ["job.*"], "objects": [{"kind": "unit", "id": "ws-..."}, {"kind": "collection", "id": "col-..."}, {"kind": "settings"}], "tools": ["opentofu", "pulumi"], "minSeverity": "warning"}
```

Answer filter: each object entry has `kind`, `id` (absent for settings), `reference` (absent when empty) and `missing`. `tools` is a list, empty when none.

| Status | Code | Cause |
| --- | --- | --- |
| 400 | `sink.subscription-invalid` | a text entry, a pattern, a bad kind or ID, an unknown tool |
| 400 | `request.body-invalid` | an unknown field of an entry |
| 404 | `sink.subscription-object-not-found` | an ID that the namespace does not hold (`subscriptionsvc.ErrObjectNotInNamespace`) |

### Schema

Both dialects, table `notification_subscriptions`: `objects` holds a JSON list of `{"kind","id","reference"}`; new column `tools` (`TEXT NOT NULL` in SQLite, `text NOT NULL` in PostgreSQL), a JSON list of tool codes. New queries `GetNotificationFilterUnit` and `GetNotificationFilterCollection` read by the stable ID and the namespace ID.

## Risks

- A notification of a unit that a producer sends with an empty or wrong `ObjectID` matches no unit, collection or tool entry. No producer of a unit notification exists today; a producer must set the unit ID.
