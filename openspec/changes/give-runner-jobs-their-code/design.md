## Context

The ports are in `internal/source/source.go`. `source.Checkout` describes the checks of ADR 135 decision 4. The launcher may not import `internal/`, so it cannot implement that Go interface. The new packages `pkg/source/gitpack` and `pkg/launcher/checkout` implement its rules, and the interface goes away.

The code follows the format documents of git: `gitformat-pack` (header, object entries, delta instructions, trailer), `gitformat-index` is not used, and the tree and commit formats of `git-cat-file` and `git-fsck`. No code of git, libgit2 or go-git is copied or imported.

## Decisions

### The server

- One table, `source_snapshots`, holds the state of a snapshot. A second table, `source_snapshot_jobs`, names the jobs that use it. The sweep reads the end of a job from `jobs`, so no code must remember to move an expiry time.
- The key of a snapshot is the SHA-256 of its connection, repository, commit and source filter. The text of a filter has no small limit, so the text itself does not fit in an index. The store computes the key of a stored request again: a row with another commit than its key is not used.
- `Begin` returns the live snapshot of the key or makes one. A failed snapshot is not live: `Begin` makes a new one beside it. A partial unique index gives one live snapshot for each key.
- The input of `source.fetch` is `{"snapshot":"src-..."}` and nothing else. The handler reads the rest from the row, so no value is in two places.
- The handler writes each attempt to its own blob key, `.../pack-<attempt ID>`, and `Complete` names the key that counts. So a second worker after a takeover never changes a pack that a launcher reads. The handler deletes the blob of an attempt that failed, and the sweep deletes what a crash left.
- The route reads the snapshot ID from the job of the claim of the session. No request names a snapshot, so a session cannot ask for another one.
- The session exchange can come before the pack is ready. `Assignment.Source` then has the commit, the object format and the directory, with an empty `packSha256`. The answer of the route has the hash and the size in its headers. The launcher compares them with the assignment when the assignment has them.

### The reader and the checkout

- The reader makes one pass over the pack in order. For each entry it reads the type and the size, and inflates the content. For an object that is not a delta it computes the ID in the same pass. For a delta it records the base.
- Then it resolves the deltas from the bases outward. It loads one base, applies each delta that names it, computes the ID, and appends the result to the spool file. At most one base and one result are in memory. An object that a delta names or makes has at most 512 MiB, the size above which git itself makes no delta.
- A delta that has no base in the pack fails the check. The server asks for no thin pack.
- The checkout walks the trees of the commit and makes the full list of directories, files and links. It writes nothing before the list is complete and every check has passed.
- It writes directories, then files, then symbolic links. No link exists while a file is written, so no write can follow a link of the pack. Each file is made with `O_EXCL`, so two names that the file system does not tell apart fail and one never replaces the other.
- A symbolic link target can have `..` parts only at its start. The parent of a link in a tree is always a real directory, so the number of `..` parts is exact: at most the depth of the link. After them, the target only goes down, through directories or through links that obey the same rule. So no link leaves the directory, whatever other links the commit has. This holds on a file system that does not tell case apart too.
- The caller owns the spool file and removes it.
- With a step user, the launcher runs the checkout in the step child, as that user and with no other right. So an error in the check cannot write a file of the launcher or of the host.

## Structure

- `gitpack.Pack` has unexported fields, and only `gitpack.Read` makes one. `Read` returns a pack only when every entry was read, every delta was resolved and every ID was computed from the content. There is no way to look up an object by offset, so a caller cannot get an object whose hash was not computed.
- `checkout.plan` is unexported. Only `newPlan` makes one, after all checks, and only a `plan` can write.
- The checks of untrusted lengths, names and modes cannot be removed by a structure. Each is a guard with a removal test.
- The depguard rule `launcher` already denies `internal/` for both packages. No lint setting changes.

## Layers

| Layer | Stops | Test |
| --- | --- | --- |
| Route: snapshot from the claim | a session that reads the code of another job | `TestSourceOfAnotherJob` |
| Store: fence and namespace | a write under the fence of another namespace | the conformance suite |
| Sealed stream, bound to the snapshot ID | a blob of another snapshot or a changed blob | `TestSourceBlobSwap` |
| Download: size limit and hash | more bytes than the header says, another pack | `TestHostileDownload` |
| Hash of the pack | another pack than the server recorded | `TestHostilePackHash` |
| Pack header and object count | a pack of another version, a count that uses all the memory | `TestHostilePack` |
| Entry reader | a wrong size, a size above the limit, a broken stream, data after the last object | `TestHostilePack` |
| Delta reader | a copy outside the base, a wrong result size, a missing base, a base after its delta, a loop | `TestHostileDelta` |
| Sum of the object sizes | a small pack that inflates without end | `TestInflatedLimit` |
| Object lookup by ID and type | an object with another content or another type | `TestMissingObject` |
| Tree reader | a bad name, a bad mode, a double name | `TestHostileTree` |
| Walk limits | a tree that repeats itself, a deep tree, a long path | `TestWalkLimits` |
| Link rule | a link that leaves the directory | `TestHostileLink` |
| `os.Root` and `O_EXCL` | a write outside the directory or over a file | `TestWriteLayer` |

The errors of the launcher are not denials of the server. The launcher reports the reason on the phase, and the server writes the audit entry of the end of the phase. So the guard tasks of the launcher have no denial entry.

## Contract

### Stored schema

The types are for SQLite. PostgreSQL uses `BIGINT` for `INTEGER`.

| `source_snapshots` | Type | |
| --- | --- | --- |
| `id` | `TEXT` | primary key, `src-...` |
| `namespace_id` | `TEXT` | references `namespaces (id)` |
| `snapshot_key` | `TEXT` | 64 characters of hex, unique with `namespace_id` where `state` is not `failed` |
| `request` | `TEXT` | JSON: connection ID, repository, commit, object format, filter |
| `state` | `TEXT` | `fetching`, `ready` or `failed` |
| `pack_blob` | `TEXT` | the last part of the blob key, empty until `ready` |
| `pack_sha256` | `TEXT` | lowercase hex, empty until `ready` |
| `pack_size` | `INTEGER` | bytes |
| `reason` | `TEXT` | of a failed fetch, at most 1,024 bytes |
| `created_at_ms`, `ended_at_ms` | `INTEGER` | Unix milliseconds |

| `source_snapshot_jobs` | Type | |
| --- | --- | --- |
| `snapshot_id` | `TEXT` | primary key with `job_id`, references `source_snapshots (id)`. `Delete` removes the links first |
| `job_id` | `TEXT` | the ID of a job. No foreign key: the job start links the job before it inserts the row of the job, and `linked_at_ms` keeps the snapshot until the row exists |
| `linked_at_ms` | `INTEGER` | Unix milliseconds of the last `Begin` for the job |

### `source.Store` (`internal/source`)

```go
type Store interface {
	// Begin returns the live snapshot of r, or makes one, and links it to
	// the job. created is true for a new one.
	// A job start calls the same rules in its own transaction.
	// source.ErrInvalid (pkg/source), namespace.ErrFenced, namespace.ErrNotFound,
	// ErrConflict when other calls end the live snapshot again and again.
	Begin(ctx context.Context, r Request, job string, fence namespace.Fence) (s Snapshot, created bool, err error)
	// Complete sets a snapshot ready. The same values again change nothing.
	// ErrNotFound, ErrConflict for other values or a failed snapshot, namespace.ErrFenced.
	Complete(ctx context.Context, id string, p Pack, fence namespace.Fence) error
	// Fail ends a snapshot with a reason. ErrNotFound, ErrConflict for a ready one, namespace.ErrFenced.
	Fail(ctx context.Context, id, reason string, fence namespace.Fence) error
	// Get returns the snapshot id of the namespace ns, or ErrNotFound.
	Get(ctx context.Context, ns namespace.Name, id string) (Snapshot, error)
	// Expired names at most limit snapshots that nothing used since the time before: no
	// job is open, and the creation, each link and the end of each job are before it.
	// It does not read the request, so a damaged row does not stop the sweep.
	Expired(ctx context.Context, before time.Time, limit int) ([]Expired, error)
	// Delete checks the condition of Expired again, because a job can start after the
	// read. ErrNotFound, ErrConflict when a job uses it, namespace.ErrFenced.
	Delete(ctx context.Context, id string, before time.Time, fence namespace.Fence) error
}
```

### `GET /runner/v1/session/source`

Authorization: the action `runner:claim`, with the proof of the session key.

| Answer | When |
| --- | --- |
| 200, `application/octet-stream`, `Content-Length`, `Dustpan-Commit`, `Dustpan-Pack-SHA256` | the snapshot is ready |
| 409 `source-not-ready`, `Retry-After: 5` | the fetch runs |
| 409 `source-failed`, with the reason in `message` | the fetch failed |
| 404 `not-found` | the job has no code |
| 409 `claim-lost`, 401 `bad-proof` | as on the other session paths |

### `pkg/source/gitpack` (new)

```go
var (
	ErrCorrupt  error // the pack breaks the format, or an object is missing or has another type
	ErrTooLarge error // the pack is above a limit
	ErrFormat   error // the object format is not known
)

type Format string // SHA1 = "sha1", SHA256 = "sha256"

type Type uint8 // Commit, Tree, Blob, Tag

type Limits struct {
	Objects  int   // number of objects
	Inflated int64 // bytes, the sum of the sizes of all objects
	Delta    int64 // bytes, the largest object that takes part in a delta
}

type Spool interface { // *os.File implements it
	io.Writer
	io.ReaderAt
}

type Input struct {
	Data   io.ReaderAt
	Size   int64 // bytes
	Format Format
}

// Read checks the pack in. ErrFormat, ErrCorrupt, ErrTooLarge, the error of
// the context, and an error of in.Data or of spool.
func Read(ctx context.Context, in Input, spool Spool, l Limits) (*Pack, error)

// Size returns the size of the object id in bytes. ErrCorrupt when the pack
// has no such object of the type t.
func (p *Pack) Size(id string, t Type) (int64, error)

// Open returns the content of the object id. ErrCorrupt as Size.
func (p *Pack) Open(id string, t Type) (io.ReadCloser, error)
```

### `pkg/launcher/checkout` (new)

```go
var (
	ErrCorrupt  error // the snapshot does not match its commit, or holds a path, a mode or a link that is not allowed
	ErrTooLarge error // the snapshot is above a limit
)

type Source struct {
	Commit     string // lowercase hex
	Format     gitpack.Format
	PackSHA256 string // lowercase hex
	PackSize   int64  // bytes
}

type Limits struct {
	Pack    int64 // bytes; default 2 GiB
	Bytes   int64 // bytes, the sum of the file sizes; default 8 GiB
	Entries int   // files, links and directories; default 500,000
}

func DefaultLimits() Limits

// Write checks the pack in p against s and writes the files of the commit to
// dir, which must be empty. spool gets the results of deltas. ErrCorrupt,
// ErrTooLarge, the error of the context, and an error of p, spool or dir.
func Write(ctx context.Context, s Source, p io.ReaderAt, spool gitpack.Spool, dir *os.Root, l Limits) error
```
