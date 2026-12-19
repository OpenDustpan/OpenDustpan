## Structure

A retraction is a row of `profile_retractions`, keyed by the namespace ID, the
profile ID and the revision number. The revision row never changes. The store
answers each revision with its retraction (`Revision.Retracted`). The store
writes a retraction, and moves each tag of the revision, in one transaction,
only when the newest revision and the tags of the revision are the ones that
the service read. `Retract.Check` refuses the newest revision, so no layer
can retract it.

A rollback reuses the save: the service reads the earlier document, resolves
its reads and commits it with the routing check of a save.

## Contract

```go
// pkg/profile
type Retraction struct {
	Replacement int
	Reason      string
	By          string
	At          time.Time
}

type Retract struct {
	Namespace namespace.Name
	Profile   ID
	Number    int
	Latest    int
	Tags      []TagName
	Record    Retraction
}
func (r Retract) Check() error // ErrInvalid

type Revision struct {
	// ... existing fields ...
	Retracted *Retraction
}

// RevisionStore
Retract(ctx context.Context, r Retract, fence namespace.Fence, e []audit.Entry) error

// Service
func (s *Service) Rollback(ctx context.Context, a *Actor, t Target, base, to int) (Profile, Revision, error)
func (s *Service) Retract(ctx context.Context, a *Actor, t Target, number, replacement int) (Profile, Revision, error)
```

- `Store.Retract` returns `ErrInvalid` (Check, another namespace, a retracted
  replacement), `ErrNotFound` (profile, revision, replacement), `ErrConflict`
  (stale newest revision, a retracted revision, other tags),
  `namespace.ErrFenced`, `audit.ErrInvalidEntry`
  (`pkg/profile/profiletest/retract.go`).
- `Store.SetTag` returns `ErrInvalid` for a retracted revision
  (`testRetractTagRefused`).
- `Service.Retract` returns `ErrInvalid`, `ErrNotFound`, `ErrConflict`,
  `*RoutingError` and a denial; `Service.Rollback` returns `ErrInvalid`,
  `ErrConflict`, `*RoutingError` and a denial
  (`pkg/profile/profiletest/retract_service_test.go`).

Notification `profile.revision-retracted`: severity info, attributes
`namespace`, `profile`, `revision`, `replacement`, `tags`. No value.

API (prefix `/api/dustpan/v1/namespaces/{namespace}`):

| Method and path | Action | Request | Answer |
| --- | --- | --- | --- |
| `POST /profiles/{profile}/rollback` | `profile:write` | `If-Match` (required), `{"revision": N, "reason": "..."}` | 201 the profile with the new revision, `ETag`; 400; 403; 412; 428 |
| `POST /profiles/{profile}/revisions/{revision}/retract` | `profile:manage` | `If-Match` (optional), `{"replacement": N, "reason": "..."}` | 200 the revision with `retracted`; 400; 403; 404; 409; 412 |

`retracted` is `{"replacement", "reason", "retractedBy", "retractedAt"}`, the
time an RFC 3339 string. Both routes take `Idempotency-Key`.

Stored schema, both dialects:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `namespace_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `profile_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `number` | `INTEGER NOT NULL` | `bigint NOT NULL` |
| `replacement` | `INTEGER NOT NULL` | `bigint NOT NULL` |
| `reason` | `TEXT NOT NULL` | `text NOT NULL` |
| `retracted_by` | `TEXT NOT NULL` | `text NOT NULL` |
| `retracted_at_ms` | `INTEGER NOT NULL` (Unix ms) | `bigint NOT NULL` (Unix ms) |

Primary key `(namespace_id, profile_id, number)`. Foreign keys from `number`
and from `replacement` to `profile_revisions`. Check: `replacement <> number`,
`reason` and `retracted_by` not empty.
