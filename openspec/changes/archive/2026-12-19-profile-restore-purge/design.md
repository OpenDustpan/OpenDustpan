## Structure

The soft delete keeps the profile row with a delete time and the end of its
recovery window (`purge_after_ms`). A check of both baselines makes the two
columns move together: a live row has both 0, a deleted row has
`purge_after_ms > deleted_at_ms`. So no row can be deleted with no window.

The checks of the delete (the deletion protection and the referrers) run in
the transaction of the delete, in each store. The service runs them first to
name each referrer and to write the audit entry; the store keeps them so that
a save that adds a read at the same time cannot pass. No structure removes the
need for the store check: the referrer index is a table, not a type. The
removal tests are `testDeleteInUse` and `testDeletionProtection` (store) and
the rows "the service check removed" of `TestDeleteRefusals` (service).

The restore and the purge take an `Anchor`, which holds the stable ID of the
profile. No method of the port restores or purges by a name.

The purge deletes, in one transaction and in foreign-key order: each read
that names the profile, its own reads, its open sessions, its revisions, the
row of `secret_keys` of its scope (the namespace name and the profile ID) and
the profile row. The audit entries stay.

## Contract

```go
// pkg/profile
var ErrInUse = errors.New("profile is in use")
var ErrDeletionProtected = errors.New("profile has deletion protection")

type InUseError struct { Profile Name; Referrers []Referrer } // wraps ErrInUse

const DeletedRetention = 30 * 24 * time.Hour
const MaxPurgePage = 100

type Profile struct { /* ... */ DeletionProtection bool }
type Deletion struct { Anchor; PurgeAfter time.Time }
type Deleted struct { Profile; DeletedAt, PurgeAfter time.Time }
type DeletedFilter struct { Namespace namespace.Name; After DeletedCursor; Limit int }
type DeletedCursor struct { Name Name; ID ID }
type DeletedPage struct { Next *DeletedCursor; Profiles []Deleted }
type Settings struct { DeletionProtection bool }

// Store
Delete(ctx context.Context, d Deletion, fence namespace.Fence, e []audit.Entry) error
Restore(ctx context.Context, at Anchor, fence namespace.Fence, e []audit.Entry) (Profile, error)
ListDeleted(ctx context.Context, q DeletedFilter) (DeletedPage, error)
Expired(ctx context.Context, now time.Time, limit int) ([]Deleted, error)
Purge(ctx context.Context, at Anchor, dueBy time.Time, fence namespace.Fence, e []audit.Entry) error
SetSettings(ctx context.Context, at Anchor, s Settings, fence namespace.Fence, e []audit.Entry) (Profile, error)

// Service
Delete(ctx context.Context, a *Actor, t Target, in Removal) error
Restore(ctx context.Context, a *Actor, ns namespace.Name, id ID, reason string) (Profile, error)
ListDeleted(ctx context.Context, a *Actor, q DeletedFilter) (DeletedPage, error)
SetSettings(ctx context.Context, a *Actor, at Anchor, set Settings, reason string) (Profile, error)
Purge(ctx context.Context, by *Actor) (PurgeResult, error)
```

Errors, with the case of `pkg/profile/profiletest/lifecycle.go` that requires
each:

- `Delete`: `*InUseError` (`testDeleteInUse`), `ErrDeletionProtected`
  (`testDeletionProtection`), `ErrInvalid` for a `PurgeAfter` that is not
  after the delete (`testDeletePurgeAfter`), `ErrConflict`, `ErrNotFound`.
- `Restore`: `ErrNotFound` after the window or a purge
  (`testRestoreAfterWindow`), for a live, unknown or foreign profile
  (`testRestoreNotDeleted`); `ErrConflict` that names the live profile
  (`testRestoreNameTaken`) or the deleted read (`testRestoreReadsDeleted`);
  `ErrLimit`; `ErrInvalid` for a non-zero `at.Latest`.
- `ListDeleted`, `Expired`: `ErrInvalid` for a limit out of range
  (`testListDeleted`, `testExpired`).
- `Purge`: `ErrNotFound` in the window (`testPurgeEarly`) and after a purge
  (`testPurgeLeavesNothing`).
- `SetSettings`: `ErrConflict`, `ErrNotFound` (`testSettingsRefused`).
- Each write: `namespace.ErrFenced` (`testLifecycleFenced`).

Stored schema, table `profiles`, both dialects:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `purge_after_ms` | `INTEGER NOT NULL` | `bigint NOT NULL` |
| `deletion_protection` | `INTEGER NOT NULL`, check `IN (0, 1)` | `boolean NOT NULL` |

Check: `(deleted_at_ms = 0 AND purge_after_ms = 0) OR (deleted_at_ms <> 0 AND
purge_after_ms > deleted_at_ms)`. Index `profiles_purge_after (purge_after_ms)
WHERE deleted_at_ms <> 0`. The backup and the portable spec carry both
columns (`purge_after_ms` as a time, `deletion_protection` as a bool).

API, under `/api/dustpan/v1/namespaces/{namespace}`; errors use the error
shape of the tool-neutral APIs:

| Method and path | Action | Answer |
| --- | --- | --- |
| `DELETE /profiles/{profile}` | `profile:manage` | 204; 409 `profile.in-use`, 409 `profile.deletion-protected`, 412 on a stale `If-Match` |
| `GET /deleted-profiles` | `profile:read` | 200 `{"profiles": [DeletedProfile], "nextPageToken"}`; `pageSize` 1 to 500, `pageToken` |
| `POST /profiles/{profile}/restore` | `profile:manage` | 200 Profile with `ETag`; 400 `profile.invalid` for a name, 404 `profile.not-found`, 409 `profile.conflict`, 422 `profile.limit` |
| `GET /profiles/{profile}/settings` | `profile:read` | 200 `{"deletionProtection": bool}` with the `ETag` of the profile |
| `PATCH /profiles/{profile}/settings` | `profile:manage` | JSON Merge Patch `{"deletionProtection": bool}`, optional `If-Match`; 200 settings; 400 `profile.invalid` for another field |

`DeletedProfile`: `id`, `namespace`, `name`, `folder`, `revision`,
`deletedAt` and `purgeAfter` (RFC 3339 in UTC). The writes take the
`Idempotency-Key` header. `restore` and `PATCH` take the query `reason`.

Notification types: `profile.deleted` and `profile.restored`, scope the
namespace, object `namespace:<namespace>`, object ID the profile ID, to the
administrators of the namespace.

Schedule: `profile.retention-expiry`, every hour. Each tick reads at most
`MaxPurgePage` expired profiles and purges each one as the principal
`housekeeping:profile-purge`. Each purge needs `profile:purge` on the
namespace of the profile; a denial writes an entry with the outcome denied
and skips the profile. Each purge writes an audit entry with the action
`profile:purge` in its transaction.
