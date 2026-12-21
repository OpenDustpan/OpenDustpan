## Context

`source.Checkout` (read only) `internal/source/source.go` describes the checks of ADR 135 decision 4. The launcher may not import `internal/`, so it cannot implement that Go interface. The two new packages implement its rules for the pack of the repository.

The code follows the format documents of git: `gitformat-pack` (header, object entries, delta instructions, trailer), `gitformat-index` is not used, and the tree and commit formats of `git-cat-file` and `git-fsck`. No code of git, libgit2 or go-git is copied or imported.

## Decisions

- The reader makes one pass over the pack in order. For each entry it reads the type and the size, and inflates the content. For an object that is not a delta it computes the ID in the same pass. For a delta it records the base.
- Then it resolves the deltas from the bases outward. It loads one base, applies each delta that names it, computes the ID, and appends the result to the spool file. At most one base and one result are in memory. An object that a delta names or makes has at most 512 MiB, the size above which git itself makes no delta.
- A delta that has no base in the pack fails the check. The server asks for no thin pack.
- The checkout walks the trees of the commit and makes the full list of directories, files and links. It writes nothing before the list is complete and every check has passed.
- It writes directories, then files, then symbolic links. No link exists while a file is written, so no write can follow a link of the pack. Each file is made with `O_EXCL`, so two names that the file system does not tell apart fail and one never replaces the other.
- A symbolic link target can have `..` parts only at its start. The parent of a link in a tree is always a real directory, so the number of `..` parts is exact: at most the depth of the link. After them, the target only goes down, through directories or through links that obey the same rule. So no link leaves the directory, whatever other links the commit has. This holds on a file system that does not tell case apart too.
- The caller owns the spool file and removes it.

## Structure

- `gitpack.Pack` has unexported fields, and only `gitpack.Read` makes one. `Read` returns a pack only when every entry was read, every delta was resolved and every ID was computed from the content. There is no way to look up an object by offset, so a caller cannot get an object whose hash was not computed.
- `checkout.plan` is unexported. Only `newPlan` makes one, after all checks, and only a `plan` can write.
- The checks of untrusted lengths, names and modes cannot be removed by a structure. Each is a guard with a removal test.
- The depguard rule `launcher` already denies `internal/` for both packages. No lint setting changes.

## Layers

| Layer | Stops | Test |
| --- | --- | --- |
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

These errors are not denials of the server. The launcher reports the reason on the phase, and the server writes the audit entry of the end of the phase. So the guard tasks have no denial entry.

## Contract

### `pkg/source/gitpack` (new)

```go
var (
	ErrCorrupt  error // the pack breaks the format, or an object is missing or has another type
	ErrTooLarge error // the pack is above a limit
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

// Read checks the pack of size bytes in p. ErrCorrupt, ErrTooLarge, the
// error of the context, and an error of p or of spool.
func Read(ctx context.Context, p io.ReaderAt, size int64, f Format, spool Spool, l Limits) (*Pack, error)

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
