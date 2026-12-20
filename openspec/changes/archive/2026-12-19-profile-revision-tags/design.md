## Structure

A tag is a row of `profile_tags`, keyed by the namespace ID, the profile ID and
the tag name, with a foreign key to the revision. `latest` is never a row: it
is `Profile.Latest`, so no write can move it. The database refuses the name
`latest` with a check, the store refuses it through `TagMove.Check`, and the
service refuses it before any read.

A move names the revision that the tag names before it (`From`). The store
writes only when the tag still names `From`, so the routing check of the
service always compares the two documents that the move changes.

## Contract

```go
// pkg/profile
type TagName string
const TagLatest TagName = "latest"
const MaxTags = 32
func ParseTagName(s string) (TagName, error) // ErrInvalid

type Tag struct {
	Name      TagName
	Revision  int
	UpdatedBy string
	UpdatedAt time.Time
}

type TagMove struct {
	Namespace namespace.Name
	Profile   ID
	Name      TagName
	From      int // 0: the tag does not exist
	To        int // 0: delete the tag
	By        string
	At        time.Time
}
func (m TagMove) Check() error // ErrInvalid

type At struct {
	Number int
	Tag    TagName
}
func (a At) Check() error // ErrInvalid
func (a At) Newest() bool

type Written struct {
	Revision *Revision
	Profile  Profile
	Tag      *Tag
}

// Store
Tags(ctx context.Context, ns namespace.Name, id ID) ([]Tag, error)
SetTag(ctx context.Context, m TagMove, fence namespace.Fence, e []audit.Entry) error

// Service
func (s *Service) Tags(ctx context.Context, a *Actor, t Target) (Profile, []Tag, error)
func (s *Service) Tag(ctx context.Context, a *Actor, t Target, name TagName) (Profile, Tag, error)
func (s *Service) SetTag(ctx context.Context, a *Actor, t Target, name TagName, revision int) (Profile, Tag, error)

// Config
Notifier notify.Outbox
```

- `Store.SetTag` returns `ErrInvalid` for a move that `TagMove.Check` refuses
  or that names another namespace than the fence, `ErrConflict` when the tag
  does not name `From`, `ErrNotFound` for an unknown profile or revision,
  `ErrLimit` above 32 tags, `namespace.ErrFenced`, `audit.ErrInvalidEntry`
  (`pkg/profile/profiletest/tags.go`, `testTagStale`, `testTagNotFound`,
  `testTagInvalid`, `testTagLimit`, `testTagFenced`).
- `Store.Revision` with a `Tag` returns `ErrNotFound` for an unknown tag and
  `ErrInvalid` for a tag name that is not valid or an `At` with a number and a
  tag (`testTagLifecycle`, `testTagInvalid`).
- `Service.SetTag` returns `ErrInvalid`, `ErrNotFound`, `*RoutingError`
  (wraps `identity.ErrDenied`) and the errors of the store
  (`pkg/profile/profiletest/tags_service_test.go`).

Notification `profile.tag-changed`: severity info, attributes `namespace`,
`profile`, `tag`, `from`, `to` (revision numbers, `0` for none), object the
namespace, object ID the profile ID. No value.

API (prefix `/api/dustpan/v1/namespaces/{namespace}`):

| Method and path | Action | Request | Answer |
| --- | --- | --- | --- |
| `GET /profiles/{profile}/tags` | `profile:read` | - | 200 `{"tags":[{"name","revision","updatedBy","updatedAt"}]}`, `latest` first; `ETag` of the profile |
| `GET /profiles/{profile}/tags/{tag}` | `profile:read` | - | 200 one tag; 404 `profile.not-found` |
| `PUT /profiles/{profile}/tags/{tag}` | `profile:write` | `{"revision": N, "reason": "..."}` | 200 the tag; 400 `profile.invalid`; 403 `profile.routing-change-needs-open`; 404; 409 `profile.conflict`; 422 `profile.limit` |
| `DELETE /profiles/{profile}/tags/{tag}` | `profile:write` | query `reason` | 204; 400; 404 |
| `GET /profiles/{profile}/revisions/{revision}` | `profile:read` | `revision` is a number, `latest` or a tag | as before |

`updatedAt` is an RFC 3339 string. `PUT` and `DELETE` take `Idempotency-Key`.

Stored schema, both dialects:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `namespace_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `profile_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `name` | `TEXT NOT NULL` | `text NOT NULL` |
| `number` | `INTEGER NOT NULL` | `bigint NOT NULL` |
| `updated_by` | `TEXT NOT NULL` | `text NOT NULL` |
| `updated_at_ms` | `INTEGER NOT NULL` (Unix ms) | `bigint NOT NULL` (Unix ms) |

Primary key `(namespace_id, profile_id, name)`. Foreign key
`(namespace_id, profile_id, number)` to `profile_revisions`. Checks: `name`
is not `latest` and has 1 to 63 characters; `updated_by` is not empty.
