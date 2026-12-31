## Context

The ports are in `internal/source/source.go`. `source.Checkout` describes the checks of ADR 135 decision 4. The launcher may not import `internal/`, so it cannot implement that Go interface. The new packages `pkg/launcher/internal/gitpack` and `pkg/launcher/internal/checkout` implement its rules, and the interface goes away. The comment of `source.KindFetch` that names the snapshot key as the start key changes with it.

The code follows the format documents of git: `gitformat-pack` (header, object entries, delta instructions, trailer), `gitformat-index` is not used, and the tree and commit formats of `git-cat-file` and `git-fsck`. No code of git, libgit2 or go-git is copied or imported.

## Decisions

### The server

- One table, `source_snapshots`, holds the state of a snapshot. A second table, `source_snapshot_jobs`, names the jobs that use it. The sweep reads the end of a job from `jobs`, so no code must remember to move an expiry time.
- The key of a snapshot is the SHA-256 of its connection, repository, commit and source filter. The text of a filter has no small limit, so the text itself does not fit in an index. The store computes the key of a stored request again: a row with another commit than its key is not used.
- `Begin` returns the live snapshot of the key or makes one. A failed snapshot is not live: `Begin` makes a new one beside it. A partial unique index gives one live snapshot for each key.
- A snapshot in the state `fetching` is not live when its durable operation is at its end. An operation that does not exist does not count as ended: the job start makes the snapshot and the operation in one transaction. The durable runner can end an operation with no call of the handler: after too many failures, after too many holders that stopped, or after too many releases at the deadline. Then nothing would call `Fail`. So the store reads the state of the operation by its start key: an operation at its end with no result makes the snapshot failed, with a fixed reason, and `Begin` makes a new one. No query deletes a row of `durable_operations`, so the state stays readable. The fixed reason is for an end in which no `Fail` was stored: an end with no call of the handler, a canceled operation, or a last `Fail` that itself failed. Its text says only that the fetch ended without a result. On its last attempt, the handler calls `Fail` with the class of the error, so the developer reads the cause. The wiring gives the handler the same `MaxAttempts` as the runner, and the last attempt is the one with `Failures + 1 >= MaxAttempts`.
- `Complete` and `Fail` lock the row of the operation after the row of the snapshot, so the operation cannot end between their check and their commit. A reader never sees a lost fetch for a snapshot that then gets its pack. The order of the locks is always the snapshot and then the operation, also in the job start.
- Each worker has four runners of its own for `source.fetch`. A large pack can take many minutes, so a fetch stops no job schedule, and it waits for another fetch only when all four runners have one. There is no limit for each namespace: an operator adds worker processes for more fetches at the same time. The Git host cannot hold a runner for more than the time limits of the git client, and an operator of the server registers each Git host. A server that lacks a store that the fetch needs runs none, and logs a warning at its start.
- In maintenance mode a fetch ends before it opens a connection. It waits, and the wait counts no attempt.
- Four fetches at the same time can need 8 GiB of temporary disk with an S3 blob store, which stages each pack.
- One attempt of a fetch has at most 45 minutes, from the first call to the Git host to the last byte in the blob store. The git client bounds the network only, and this limit also ends a blob store that takes no more data.
- The handler reads the job of the input for the audit entry of a refused address: the entry names the job and its starter. An input whose job does not exist, or is in another namespace, fails for good before any connection opens.
- The input of `source.fetch` is `{"namespaceID":"...","snapshot":"src-...","job":"..."}`. The handler gets the name of the namespace from its ID, for the lookup and for the fence. It names the job whose start made the fetch in the audit entry of a refused address. The handler reads the rest from the row, so no value of the request is in two places.
- A job has no column for its snapshot. `Store.OfJob` reads it from `source_snapshot_jobs`, which the job start writes in its transaction.
- A job that names a commit and has no snapshot is not a job without code. A restore leaves the snapshot tables empty, so each job that waited has this state. The assignment names the commit in each state of the snapshot. The route answers `source-failed` with the reason "the source of this job is not on the server; start the job again". The launcher then ends the phase with this reason, and no step starts. The session exchange itself does not fail, also when the read of the snapshot fails: an exchange that fails uses the handoff token and tells the developer nothing. The log has the cause.
- One stream of the route has at most 10 minutes, the time that the launcher waits for its source. So a launcher that reads nothing does not hold a stream for ever. A session has at most two streams at the same time on one server. The second is for a launcher whose connection broke before the server saw it.
- The sweep has three steps, and each can run again. `Retire` checks in its transaction that no job uses the snapshot and sets the state `deleting`, so no job start and no launcher finds it. Then the sweep deletes the blobs under the prefix of the snapshot, behind the guard of the blob deletes (`pkg/backup/blobguard`), so it deletes nothing while a backup or a restore runs. Then `Delete` removes the row. After a crash, `Expired` gives the snapshot again. The sweep asks `Expired` for each next page with the last ID of the page before, so a snapshot that it cannot delete does not stop the others.
- A second walk goes over the prefixes `source/<snapshot ID>/` of the blob store and deletes a prefix that has no row and that is older than the retention. The order is: list the blobs, ask `SweepStore.Exists` for each snapshot ID, take the lease of the guard, delete. The age of a prefix is that of its newest blob. This covers a worker that writes a blob after the delete of its row, and a restore, which leaves the tables empty. The list of a namespace starts at a random key and wraps around, so several runs together reach all of it when one run has no time for the whole list. The walk goes over the namespaces of the database. A restore can remove a namespace that is newer than the backup. All blobs of that namespace stay then, not only the packs, and this sweep does not delete them.
- Each run of the sweep acts as the principal of a new housekeeping purpose, `source-sweep`. It asks the authorizer for the new action `server:sweep-source` on the installation. Each sweep has its own narrow action (ADR 394 decision 2), so the grant of one sweep never allows another. The sweep runs each hour, for at most one minute, because other schedules of the instance wait for it. The snapshots have at most half of the minute, and the snapshots, the namespaces and the directories of a namespace each start at a random ID, so deletes that always fail do not stop the others for ever. Three refused deletes in a row end a part of the run. The grant is stored, so an operator can list it and revoke it. A refused run deletes nothing and writes one denied audit entry. In maintenance mode, a run does nothing and writes no entry, because the runner tries again. The entry of a delete comes before the first delete, under the lease, so that no blob goes with no entry. A delete that then fails has a second entry. The run takes its time from the clock of the database (`blob.SweepNow`), and deletes nothing when the clocks do not agree.
- The handler writes each attempt to its own blob key, `.../pack-<attempt ID>`, and `Complete` names the key that counts. So a second worker after a takeover never changes a pack that a launcher reads. The handler deletes the blob of an attempt that failed before `Complete`. After a call of `Complete`, it deletes the blob only when the answer is `ErrConflict` or `ErrNotFound`: any other error can come after the commit, and then the snapshot names the blob. It keeps the blob then, and the sweep deletes it with its snapshot. Such an extra blob of a snapshot in use can stay for as long as the snapshot. A retry that finds the snapshot ready ends with success. The sweep also deletes what a crash left. `Complete` fails for a snapshot in the state `deleting`, for one with no row, and for one whose fetch ended with no result.
- The start asks the Git host for the commit before its transaction, after the authorization, the gates and the policy decision, with a limit of 10 seconds. So a caller who cannot start the job does not learn which refs exist, and no transaction waits for a Git host.
- A job keeps how the server got its commit: `branch`, `ref`, `request` or `server`. The service sets it, never a request or a planner. Only the head of a branch with exactly the name of the ref is `branch`. A ref that is not a branch does not pass the protection of a branch with that name, so the start stops.
- The start looks for a branch and then for a tag, each by its exact name (`Forge.BranchHead`, `Forge.TagCommit`), and checks that the answer names that ref. The general lookup of a Git host also finds the head of a pull request, a part of a commit ID and a revision expression, so the start does not use it for a ref.
- Each refusal of a start by the Git host writes one denied entry through the shared table of the three routes that start a job. The entry has a fixed reason and no text of the caller. A ref that does not exist, a Git host that does not answer and the limit below each have a key of their own in the denial limiter, so that one does not hide another.
- A start signs calls with the key of the Git host app, and all namespaces share the budget of that key. So the service limits the starts that asked the Git host and made no job: 10 for a principal and 30 for a namespace in one minute. A start counts before the call, after the authorization and the policy, and gives its count back when it stores a new job. A start that gets the job of its idempotency key from the store asked the Git host and made no job, so it counts. A start that `job.limit` refuses after the question counts too. The counts are in memory, have at most 10,000 keys each, and refuse a new key when they are full. The answer is 429 `job.source-limit` with `Retry-After`. A start with no person counts for the principal that it runs as.
- The server has one limiter for all its job services: the jobs API, the drift checks and the triggers. `job.NewService` refuses a configuration with no limiter, so no service can have counts of its own by mistake.
- What a limit blocks. A caller at its limit is blocked in every namespace. A namespace at its limit blocks its callers there only, also a caller who made no failed start, and three callers together can cause it. A block ends at most 60 seconds after the starts that caused it, and new failed starts can cause it again.
- The limit does not cover starts that make a job. For the budget of these starts, the job start relies on the change that keeps the opened connection of a Git host, so that a start does not sign new calls of the app each time.
- `refProtected` needs a connection. With none, no Git host says what the ref names, so the flag is false and the start does not ask the source filter.
- The start and the fetch decide with one rule which repository a location names (`gitfetch.RepositoryName`). A test gives both the same table and compares the answers.
- A commit that the request names is `request`. The server asks the Git host for it and refuses an unknown one, and it never counts as the commit of the ref. The Git host can also find a commit that no branch holds. The commit can be gone when the fetch runs, and then the fetch fails with the reason.
- A commit that only the planner set is `server`: for example, the base commit of a write-back. The start keeps it byte for byte and does not ask the Git host. The request decides between the two: when the request has a revision, the commit is never `server`.
- A retry finds its job by the idempotency key before the server asks the Git host. For two starts at the same time, the store compares the specs with no commit when the server resolved both.
- Only a job of the runner gets a snapshot. The launcher starts no step of a job that names a commit and has no snapshot. So the start refuses such a job with 422 `job.unsupported`: a location with a commit and no connection, and each connection on a server that has no snapshot store or no runner of `source.fetch`. A job of another executor starts with its commit and no snapshot, and the audit entry of the start says so.
- Limits of the start. The policy decides before the server knows the commit, so a policy never sees the commit of a ref. A commit that a request names can exist only in a fork: the Git host can find it through the repository, and the start accepts it as `request`. Such a commit is never protected. Ten starts of one principal at the same time reach the limit until their jobs are stored.
- The launcher runs a step in the directory of the code location. It checks that directory and the directory of the step each alone, so that the second cannot leave the first.
- The route reads the snapshot ID from the job of the claim of the session. No request names a snapshot, so a session cannot ask for another one.
- The session exchange can come before the pack is ready. `Assignment.Source` then has the commit, the object format and the directory, with an empty `packSha256`. The answer of the route has the hash and the size in its headers. The launcher compares them with the assignment when the assignment has them.

### The reader and the checkout

- The reader makes one pass over the pack in order. For each entry it reads the type and the size, and inflates the content. For an object that is not a delta it computes the ID in the same pass. For a delta it records the base.
- Then it resolves the deltas from the bases outward. It loads one base, applies each delta that names it, and writes the result to the spool file and to the hash of the ID in small parts. At most one base is in memory, and no result. An object that a delta names or makes has at most 512 MiB, the size above which git itself makes no delta.
- A delta that has no base in the pack fails the check. The server asks for no thin pack.
- The checkout walks the trees of the commit and makes the full list of directories, files and links. The list has the name, the ID and the index of the parent of each entry. It has no path and no link target, because a small pack can have gigabytes of them. The writer makes the path again and reads the target again from its blob. It writes nothing before the list is complete and every check has passed.
- It writes directories, then files, then symbolic links. No link exists while a file is written, so no write can follow a link of the pack. Each file is made with `O_EXCL`, so two names that the file system does not tell apart fail and one never replaces the other.
- A symbolic link target can have `..` parts only at its start. The parent of a link in a tree is always a real directory, so the number of `..` parts is exact: at most the number of the parent directories of the link below the checkout. A link at the top has 0, and `a/b/up` has 2. After them, the target only goes down, through directories or through links that obey the same rule. So no link leaves the directory, whatever other links the commit has. This holds on a file system that does not tell case apart too.
- The text of an error quotes each name of the commit and has at most 200 bytes of it. An error of the file system gives only its cause, because its own text has the raw path.
- A commit can have the files of a bare repository at its top, for example `HEAD`, `config`, `objects/` and `refs/`. The checkout writes them, because they are normal files. A git that runs in the checkout could then read that `config` and run a command from it. So the launcher itself runs no git in the checkout. A step runs with the rights of the job, which runs the code of the commit in any case.
- The caller owns the spool file and removes it.
- With a step user, the launcher runs the checkout in the step child, as that user and with no other right. So an error in the check cannot write a file of the launcher or of the host. The contract of the child is below.
- The tree reader accepts the modes that git writes (100644, 100755, 120000, 40000 and 160000) and two old forms that old repositories have: 100664 as 100644, and 040000 as 40000. It refuses each other mode.
- The checkout sets the mode of each file and directory with `Chmod` after it makes it: 0644 and 0755 for files, 0755 for directories. The step child has the umask 0077, and the modes of the commit must not depend on it.
- A directory is made with `Mkdir`, and an existing entry is an error. So two directories that the file system does not tell apart fail too, and their files are never mixed.
- The rule for `.git`: the reader removes the characters that a file system can ignore, which are the characters that Unicode calls default ignorable. It splits the rest at each `\`. For each part, it takes the text before the first `:`, removes dots and spaces at its end, and compares the result with `.git` and `git~1`, in any case. This refuses the names that git refuses with `core.protectHFS` and `core.protectNTFS`, except a name with bytes that are not UTF-8, and it refuses more characters than git. The rule is the same on each platform, because one commit must give one answer.
- During the download and the checkout, the launcher renews its claim as it does for a step. A lost claim or a cancel ends the context, and the context ends the download and the reader. For the child, see its contract below.

### The limits

| Limit | Value | Why |
| --- | --- | --- |
| Pack | 2 GiB | ADR 135 decision 8 |
| Checkout | 8 GiB, and 500,000 files, links and directories | ADR 135 decision 8 |
| Objects of the pack | 1,000,000 | the entries and the trees of a checkout at its limit |
| Sum of the objects after decompression, with the results of deltas | 8 GiB | the checkout limit. It bounds the spool file too |
| Object that takes part in a delta | 512 MiB | git makes no delta above this size by default |
| Tree object | 64 MiB | a tree is in memory while the reader reads it |
| Path | 4,096 bytes, and 255 bytes for each name | the limits of Linux. Most file systems refuse more |
| Depth | 128 directories above a file | each file costs one step for each directory above it, and a small pack can have 500,000 files at the largest depth |
| Link target | 4,095 bytes | the limit of Linux |
| Time of the download, the check and the checkout, together | 10 minutes (`runner.SourceWait`) | a stream of empty blocks makes no output, so only a time limit ends it. `run` sets it on the context, with and without a step user. The pack and the spool file fail each read after the end of the context, so also a read of one object ends |

ADR 135 names the first two, and its limit counts files only. This change counts the links and the directories too, because each of them uses the disk. The other limits are stricter than ADR 135 for some rare repositories: the error names the limit and its value.

At these limits one checkout needs at most 18 GiB of disk for the content: the pack, the spool file and the files. The blocks and the inodes of 500,000 small files can add about 2 GiB. The memory is one object of a delta or one tree, about 300 bytes for each object of the pack, and about 400 bytes for each entry of the commit with a name of 250 bytes. The peak with the growth of the list and with memory that is not free yet was about 700 bytes for each entry in a measurement with 480,000 entries. The page of the runner guide gives the numbers for the disk and for the peak.

## Structure

- `gitpack.Pack` has unexported fields, and only `gitpack.Read` makes one. `Read` returns a pack only when every entry was read, every delta was resolved and every ID was computed from the content. There is no way to look up an object by offset, so a caller cannot get an object whose hash was not computed.
- `checkout.plan` is unexported. Only `newPlan` makes one, after all checks, and only a `plan` can write.
- The checks of untrusted lengths, names and modes cannot be removed by a structure. Each is a guard with a removal test.
- `pkg/launcher/internal/gitpack` is below `pkg/launcher`, so only the launcher can import it. It is not part of the SDK, and ADR 272 decision 4 then wants it to be internal. The depguard rule `launcher` covers it, so the reader cannot import the `internal/` of the server.

## Layers

| Layer | Stops | Test |
| --- | --- | --- |
| Route: snapshot from the claim | a session that reads the code of another job | `TestSourceOfAnotherJob` |
| Start: authorization before the Git host | a caller that looks for refs or repositories | `TestStartAuthorizesBeforeTheGitHost` |
| Start: full commit ID, time limit | an answer of the Git host with another text, a Git host that does not answer | `TestStartRefusesHostileCommit`, `TestStartResolveTimeLimit` |
| Start: source of the commit | a commit of a request that counts as the commit of a branch or of the server | `TestStartNamedCommit`, `TestStartRefusesUnknownNamedCommit`, `TestStartPlannerCannotReplaceNamedCommit` |
| Start: exact name of a branch or a tag | the head of a pull request, a revision expression, an answer for another ref | `TestJobCommitsResolve`, `TestExactRefRefusesAnswer`, `caseTagCommit` |
| Start: limit of the starts with no job | a caller that spends the budget of all namespaces | `TestStartLimitOfOneCaller`, `TestStartLimitOfOneNamespace`, `TestStartLimitCountsRetriesAtTheSameTime`, `TestJobStartLimitOfTheServer`, `TestSourceLimitBoundsItsKeys` |
| Start: protected only with a connection | a ref of a caller that no Git host confirmed | `TestStartRefProtectedWithoutConnection` |
| Start: record of each refusal | a refusal with no entry, a flood that hides one | `refusaltest.RunStart`, `TestRecordStartKeepsOneEntryForEachCause`, `TestJobStartLimit` |
| Store: full commit ID with a source | a restored row with another text as its commit | `TestWithRevisionSource` |
| Start: repository of the connection | the credential of a connection on another host | `TestRepositoryName`, `TestJobCommitsResolve` |
| Store: fence and namespace | a write under the fence of another namespace | the conformance suite |
| Sealed stream, bound to the snapshot ID | a blob of another snapshot or a changed blob | `TestSourceBlobSwap` |
| Download: size limit and hash | more bytes than the header says, another pack | `TestHostileDownload` |
| Hash of the pack | another pack than the server recorded | `TestHostilePackHash` |
| Pack header and object count | a pack of another version, a count that uses all the memory | `TestHostilePack` |
| Entry reader | a wrong size, a size above the limit, a broken stream, data after the last object | `TestHostilePack` |
| Delta reader | a copy outside the base, a wrong result size, a missing base, an offset to a base after its delta, a loop | `TestHostileDelta` |
| Sum of the object sizes | a small pack that inflates without end | `TestInflatedLimit` |
| Object lookup by ID and type | an object with another content or another type | `TestMissingObject` |
| Tree reader | a bad name, a bad mode, a double name | `TestHostileTree` |
| Second read of the pack | other content in a pack or a spool that changed after the check | `TestChangeAfterRead`, `TestExactRead` |
| Walk limits | a tree that repeats itself, a deep tree, a long path, a plan that uses all the memory | `TestWalkLimits`, `TestLengthLimits`, `TestPlanMemory` |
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
| `snapshot_key` | `TEXT` | 64 characters of hex, unique with `namespace_id` where `state` is `fetching` or `ready` |
| `request` | `TEXT` | JSON: connection ID, repository, commit, object format, filter |
| `state` | `TEXT` | `fetching`, `ready`, `failed` or `deleting` |
| `pack_blob` | `TEXT` | the last part of the blob key, empty until `ready` |
| `pack_sha256` | `TEXT` | lowercase hex, empty until `ready` |
| `pack_size` | `INTEGER` | bytes |
| `reason` | `TEXT` | of a failed fetch, at most 1,024 bytes |
| `created_at_ms`, `ended_at_ms` | `INTEGER` | Unix milliseconds |

| `source_snapshot_jobs` | Type | |
| --- | --- | --- |
| `snapshot_id` | `TEXT` | primary key with `job_id`, references `source_snapshots (id)`. `Delete` removes the links first |
| `job_id` | `TEXT` | the ID of a job. No foreign key: the job start links the job before it inserts the row of the job, and `linked_at_ms` keeps the snapshot until the row exists |
| `linked_at_ms` | `INTEGER` | Unix milliseconds of the last `Begin` for the job, and at least 1 more than each earlier link of the job, so a clock that goes back does not change the order |

### `source.Store` and `source.SweepStore` (`internal/source`)

```go
type Store interface {
	// Begin returns the live snapshot of r, or makes one, and links it to
	// the job. created is true for a new one.
	// A job start calls the same rules in its own transaction.
	// source.ErrInvalid (pkg/source), namespace.ErrFenced, namespace.ErrNotFound,
	// ErrConflict when other calls end the live snapshot again and again.
	Begin(ctx context.Context, r Request, job string, fence namespace.Fence) (s Snapshot, created bool, err error)
	// Complete sets a snapshot ready. The same values again change nothing.
	// ErrNotFound, ErrConflict for other values, a failed snapshot or a fetch
	// that ended with no result, namespace.ErrFenced.
	Complete(ctx context.Context, id string, p Pack, fence namespace.Fence) error
	// Fail ends a snapshot with a reason. ErrNotFound, ErrConflict for a ready one, namespace.ErrFenced.
	Fail(ctx context.Context, id, reason string, fence namespace.Fence) error
	// Get returns the snapshot id of the namespace ns, or ErrNotFound. A snapshot
	// that Retire ended is not found.
	Get(ctx context.Context, ns namespace.Name, id string) (Snapshot, error)
	// OfJob returns the snapshot that the job linked to last, or ErrNotFound.
	OfJob(ctx context.Context, ns namespace.Name, job string) (Snapshot, error)
}

// The sweep of old snapshots uses it. The adapters of Store implement it too.
type SweepStore interface {
	// Expired names at most limit snapshots that nothing used since the time before: no
	// job is open, and the creation, each link and the end of each job are before it.
	// It also names each snapshot in the state deleting. The IDs come after the ID after.
	// It does not read the request, so a damaged row does not stop the sweep.
	Expired(ctx context.Context, before time.Time, after string, limit int) ([]Expired, error)
	// Exists reports whether a row has the ID, in any namespace and any state.
	Exists(ctx context.Context, id string) (bool, error)
	// Retire sets the state deleting. It checks the condition of Expired again,
	// because a job can start after the read. A second call changes nothing.
	// ErrNotFound, ErrConflict when a job uses it, namespace.ErrFenced.
	Retire(ctx context.Context, id string, before time.Time, fence namespace.Fence) error
	// Delete removes the row and its links. ErrNotFound, ErrConflict for a snapshot
	// that Retire did not end, namespace.ErrFenced.
	Delete(ctx context.Context, id string, fence namespace.Fence) error
}

type Snapshot struct {
	ID          string // src-...
	NamespaceID namespace.ID
	Request     Request
	Pack        Pack   // empty until Ready
	Ready       bool
	Failed      string // the reason of a failed fetch, or empty
	CreatedAt   time.Time
	EndedAt     time.Time // zero while the fetch runs
}

type Pack struct {
	Blob   string // the last part of the blob key
	SHA256 string // lowercase hex
	Size   int64  // bytes
}

type Expired struct {
	ID          string
	NamespaceID namespace.ID
	Namespace   namespace.Name
}

// PackKey is the blob key "source/<id>/<name>" in the scope of the namespace, which
// adds the prefix "namespaces/<namespace ID>/".
func PackKey(id, name string) (blob.Key, error)

// FetchKey is the start key "source.fetch/<id>".
func FetchKey(id string) string
```

### `GET /runner/v1/session/source`

Authorization: the action `runner:claim`, with the proof of the session key.

| Answer | When |
| --- | --- |
| 200, `application/octet-stream`, `Content-Length`, `Dustpan-Commit`, `Dustpan-Pack-SHA256` | the snapshot is ready |
| 409 `source-not-ready`, `Retry-After: 5` | the fetch runs |
| 409 `source-failed`, with the reason in `message` | the fetch failed, or the job names a commit and has no snapshot |
| 404 `not-found` | the job names no commit |
| 409 `claim-lost`, 401 `bad-proof` | as on the other session paths |

### `pkg/launcher/internal/gitpack` (new)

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

### `pkg/launcher/internal/checkout` (new)

```go
var (
	ErrCorrupt  error // the snapshot does not match its commit, or holds a path, a mode or a link that is not allowed
	ErrTooLarge error // the snapshot is above a limit
	ErrNotEmpty error // the directory has an entry
)

type Source struct {
	Commit     string // lowercase hex
	Format     gitpack.Format
	PackSHA256 string // lowercase hex
	PackSize   int64  // bytes
}

type Input struct {
	Source Source
	Pack   io.ReaderAt
	Spool  gitpack.Spool // empty; it gets the results of deltas
}

// The limits of a name, a path, the depth and a link target are constants of the package.
type Limits struct {
	Pack    int64 // bytes; default 2 GiB
	Bytes   int64 // bytes, the sum of the file sizes and the sum of the objects; default 8 GiB
	Entries int   // files, links and directories; default 500,000
	Objects int   // objects of the pack; default 1,000,000
	Delta   int64 // bytes, the largest object that takes part in a delta; default 512 MiB
	Tree    int64 // bytes, the largest tree object; default 64 MiB
}

func DefaultLimits() Limits

// Write checks the pack in against its source and writes the files of the commit
// to dir, which must be empty. ErrCorrupt, ErrTooLarge, ErrNotEmpty, the error of
// the context, and an error of the pack, the spool or dir.
func Write(ctx context.Context, in Input, dir *os.Root, l Limits) error
```

### The operation `checkout` of the step child

The step child has six operations today: `mkdir`, `write`, `remove`, `read`, `group` and `bind`. Each runs for at most 5 seconds with no descriptor. The checkout needs more:

| Part | Contract |
| --- | --- |
| Arguments | `checkout`, a new name in the allowlist of the operations, and nothing else |
| Input | one JSON document on the standard input: the commit, the object format, the SHA-256 and the size of the pack, the limits, the time that is left in milliseconds, and the path of the empty directory. The child refuses a time that is missing, not above 0 or above 10 minutes |
| Descriptors | 3: the pack, opened for reading. 4: the spool file, empty, for reading and writing. The child opens no file of the launcher by a path. Both files are in the work directory of the launcher and not on the memory volume, with the mode 0600. The launcher removes the name of each one when it makes it, so nothing stays after the end of the launcher |
| Directory | the child opens it as the step user with `os.OpenRoot` and refuses a directory that is not empty |
| Result | one JSON document of at most 64 KiB on the standard output: `{"result":"ok"}`, or `corrupt`, `too-large`, `not-empty` or `failed` with the reason. The launcher refuses another document. The reason can hold names from the repository: the launcher replaces its control characters and cuts it to 1,024 bytes, also when the child did it |
| Exit code | 0 only with the result `ok`. The launcher needs both |
| Time | the child ends itself after the time that its input gives. The timer `stepchild.MaxRun` of 5 seconds does not apply to it |
| Stop | the launcher has no right to signal the child (no `CAP_KILL`). The child runs in its own session. When the context of the claim ends, the launcher starts a second child with the operation `group` and the signal `KILL`, and waits for the end of the first one. If the launcher cannot prove the end, it fails the phase, starts no step and does not use the directory again |
| Rights | the user and the hardening of the child of a step. No environment of the launcher |

A child that ends with no result, or with too much output, fails the phase as `failed`. The other operations keep their limit of 5 seconds.
