## Structure

The reads of a revision are a field of `profile.Revision` (`Reads []ID`), set
by the service from the names of the document and stored by the store in the
same transaction as the revision. A read is an ID, so a rename never changes
it. The store refuses a list that `profile.CheckReads` refuses, and a read
that names no live profile of the namespace, so no caller can store a read
across namespaces. The database has a foreign key from each read to a profile
of the same namespace, and a check that a profile never reads itself.

The references of a document are an unexported type of `pkg/profile`, so no
caller outside the package can build a read from text that the document check
did not see.

## Contract

```go
// pkg/profile
type Revision struct {
	// ... existing fields ...
	Reads []ID
}

type Referrer struct {
	ID       ID
	Name     Name
	Revision int
}

// Store
Referrers(ctx context.Context, ns namespace.Name, id ID) ([]Referrer, error)

func CheckReads(self ID, reads []ID) error // ErrInvalid
```

- `Create` and `Save` return `ErrInvalid` for reads that `CheckReads`
  refuses or that name no live profile of the namespace
  (`pkg/profile/profiletest/referrers.go`, `testReadsRefused`).
- `Referrers` answers the live referrers by name, and an empty list for an
  unknown namespace or profile (`testReferrersUnknown`).
- `Service.Create` and `Service.Save` return `ErrImportCycle`, `ErrLimit`,
  `ErrInvalid` and an error that wraps `identity.ErrDenied`
  (`pkg/profile/profiletest/reads_service_test.go`).

Stored schema, both dialects:

| Column | SQLite | PostgreSQL |
| --- | --- | --- |
| `namespace_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `profile_id` | `TEXT NOT NULL` | `text NOT NULL` |
| `number` | `INTEGER NOT NULL` | `bigint NOT NULL` |
| `target_id` | `TEXT NOT NULL` | `text NOT NULL` |

Primary key `(namespace_id, profile_id, number, target_id)`. Foreign keys to
`profile_revisions (namespace_id, profile_id, number)` and to
`profiles (namespace_id, id)` for the target. Check `target_id <> profile_id`.
Index `profile_references_target (namespace_id, target_id)`.

API: no new route. The save routes answer the status codes and error codes in
`docs/reference/profiles-api.md`, "Imports and reads of other profiles".
