## Structure

A label is a row of `profile_labels`, keyed by the namespace ID, the profile
ID and the key. A change replaces the whole set in one transaction, and names
the set that the caller read (`Before`), so a concurrent change answers
`ErrConflict` and no update is lost. `CheckLabels` holds the one rule for a set:
the store and the service call it.

## Contract

```go
// pkg/profile
const MaxLabels = 32

type Label struct {
	Key   string
	Value string
}

type LabelKey struct {
	Key    string
	Values []string
}

type LabelChange struct {
	Namespace namespace.Name
	Profile   ID
	Before    []Label
	After     []Label
}
func (c LabelChange) Check() error     // ErrInvalid, ErrLimit
func CheckLabels(labels []Label) error // ErrInvalid, ErrLimit

type LabelStore interface {
	Labels(ctx context.Context, ns namespace.Name, id ID) ([]Label, error)
	SetLabels(ctx context.Context, c LabelChange, fence namespace.Fence, e []audit.Entry) error
	LabelKeys(ctx context.Context, ns namespace.Name) ([]LabelKey, error)
}

type Written struct {
	// ... existing fields ...
	Labels []Label
}

// Service
func (s *Service) Labels(ctx context.Context, a *Actor, t Target) (Profile, []Label, error)
func (s *Service) UpdateLabels(ctx context.Context, a *Actor, t Target, patch map[string]*string) (Profile, []Label, error)
func (s *Service) LabelKeys(ctx context.Context, a *Actor, ns namespace.Name) ([]LabelKey, error)
```

- `Store.SetLabels` returns `ErrInvalid` (bad key, value, order, a key twice,
  another namespace than the fence), `ErrLimit` (above 32), `ErrConflict`
  (`Before` is not the stored set), `ErrNotFound`, `namespace.ErrFenced`,
  `audit.ErrInvalidEntry` (`pkg/profile/profiletest/labels.go`).
- `Service.UpdateLabels` returns `ErrInvalid`, `ErrLimit`, an error that wraps
  `identity.ErrDenied`, `ErrNotFound`
  (`pkg/profile/profiletest/labels_service_test.go`).

Notification `profile.label-changed`: severity info, attributes `namespace`,
`profile` and `keys` (the changed keys, comma-separated). No value.

API (prefix `/api/dustpan/v1/namespaces/{namespace}`):

| Method and path | Action | Request | Answer |
| --- | --- | --- | --- |
| `GET /profiles/{profile}/labels` | `profile:read` | - | 200 `{"labels":{"<key>":"<value>"}}` |
| `PATCH /profiles/{profile}/labels` | `profile:write` | `{"labels":{"<key>":"<value>" or null}}`, query `reason` | 200 the labels; 400 `profile.invalid`; 403; 404; 409 `profile.conflict`; 422 `profile.limit` |
| `GET /profile-labels` | `profile:read` | - | 200 `{"labels":[{"key","values":[...]}]}` |

`PATCH` takes `Idempotency-Key`.

Stored schema, both dialects:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `namespace_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `profile_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `label_key` | `TEXT NOT NULL` | `text NOT NULL` |
| `label_value` | `TEXT NOT NULL` | `text NOT NULL` |

Primary key `(namespace_id, profile_id, label_key)`. Foreign key
`(namespace_id, profile_id)` to `profiles`. Check: the key has 1 to 128
characters and the value at most 256. Index `profile_labels_key
(namespace_id, label_key, label_value)`.
