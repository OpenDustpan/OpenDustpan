# Design

## The structure

`fileset.Producer` gets unexported fields. The constructor of a producer of uploads takes the ID of the configuration version and the upload token, and keeps the salt that they give. It returns an error for a version of less than 4 bytes and for a zero token. The form of the ID is not a rule of the format, because the format is not only for OpenTofu. So the only way to convert an upload goes through a token, and a caller cannot forget the salt or give one of its own.

The reader looks up the name of the producer in a list. A name that is not on the list is an error. So a new producer cannot be stored before the list says whether it needs a salt.

The list has `tfe.upload`, a producer of uploads. The first producer of the server comes with the feature that renders files. The unexported functions of the package take the list as a value. The tests call them through `internal/source/fileset/export_internal_test.go` with a list that also has the producer `test`, a producer of the server. No list of the binary has it.

## The salt

- The key of the HMAC-SHA256 is the text of the upload token.
- The message is `opendustpan file set salt v1`, a zero byte, and the ID of the configuration version.
- `body_mac` has the same key. Its message is always 32 bytes, the hash of the body. The constructor refuses a version of less than 4 bytes, so the message of the salt has more than 32 bytes: 28 for the label, 1 for the zero byte, and at least 4. No message of one is a message of the other, and one value does not give the other.
- The salt does not give the token.
- HMAC-SHA256 replaces a key of more than 64 bytes with its SHA-256. For the upload token, that is the hash in the database. A token has 43 characters today. A test fails when a token gets longer than 64 bytes, because the salt and `body_mac` would then protect nothing.

## The upload

This order replaces the one of `cli-driven-remote-execution`. It starts as the state upload on main does ((read only) `internal/api/tfe/state_write.go`):

1. The handler checks the token and its end against the stored version, before it reads a byte of the body. A wrong or ended token gets 403. So a caller with no token cannot make the server write to its disk.
2. It takes a slot of the body gate, and hashes the body while it writes the spool file.
3. If the version ended, `uploaded` or `errored`, it compares the body with `body_mac`. The same bytes get the first answer again. Other bytes get 403. The handler converts and stores nothing.
4. If the version is `pending`, it converts the archive. A refusal of the archive (`ErrArchive`, `ErrLimit`) ends the version as `errored`, with the reason.
5. It stores the file set and ends the version as `uploaded`. The end checks the token, its end and the body again in the transaction, as today.

**Only a refusal of the archive ends a version.** Each other error leaves the version `pending` and keeps its own status: 500 or 503 for a fault of the disk or of the blob store, 422 for a full storage of the workspace, and the status of today for a stale fence or a deleted workspace. OpenTofu can send the same bytes again. So a fault of the server never ends a good upload, and of two requests with the same good archive, neither can end the version as `errored`.

What stays after a fault:

| Case | What stays |
| --- | --- |
| The server stops after the record of the file set and before the end of the version, and the same bytes come again | One file set. The digest is equal, so the repeat finds the record (ADR 199 decision 5: "Two writes of one key give one record") |
| Two requests with the same bytes at the same time | One file set, for the same reason |
| Each of the two cases | Perhaps one stored tar file that no record names. The sweep of task 2.6c of `cli-driven-remote-execution` deletes it |
| Two requests with different bytes at the same time | One version, and one file set that no version names. The removal of unused uploads after 24 hours takes it |
| The token ends during the conversion | The version stays `pending`, and no version names the file set. The same removal takes it |

No request redacts a file set because of a repeat or a race. So a repeat never destroys the file set in use. The storage limit of the workspace still redacts old uploads whose runs all ended with no apply phase, as `cli-driven-remote-execution` says.

## Finding copies

CLI task 2.6a compares the tar hashes after opening the authorized unit’s sealed manifests. The record and database backup keep no separate tar hash. The digest of a file set identifies an upload, so it cannot identify copies across configuration versions.

## ADR check

ADR 474 extends ADR 199 decision 2 and changes decision 3 for uploads. The token and configuration version ID produce a stable value within one upload. The launcher can verify the manifest without the token. ADR 199 decision 5 still gives one record per key. ADR 286 and ADR 310 leave this rule intact.

## Who can read the digest

The unit and job checks precede any disclosure of the digest, including through a blob key, history or audit entry. The server checks the job assignment before it gives the launcher the digest. A caller outside that scope gets neither the digest nor a key that contains it. The server records denials without the digest. A failure at the vault or blob store must not include the digest in the error or in general logs.

The same rule applies to background work. The orphan sweep and the removal of unused uploads may use a digest or a blob key to find the stored object. They omit both from logs, errors and metric labels, including on a failed delete. Operators can use the operation name and a count of failures to diagnose cleanup.

## The bytes of the manifest are secret

`Set.Manifest` returns the manifest, with the salt and the hashes of the files. The vault needs it to seal the manifest, and the route of the launcher sends it. No other code calls it.

`fmt` prints unexported fields. `Set` has the manifest, the paths and hashes of the files, and the hash of the tar file. A plain hash of a file confirms a guess with no token. So two layers keep them out of a text:

- `Set` and `Producer` get `Format` and `LogValue` methods with value receivers. They print a fixed label for a set, and the name and the version of a producer. Each other method of the two types gets a value receiver too, so that the linter accepts the mix.
- `fmt` does not call a method on an unexported field of another type. So `Set` keeps one unexported function that returns the digest, the manifest, the entries, the directories and the tar file. `Producer` keeps its salt in the same way. For a function field, Go's `fmt` calls `fmtPointer` (`src/fmt/print.go`). The address points to code. See `reflect.Value.UnsafePointer` and `reflect.Value.Pointer` for why equal code pointers can have different behavior. The tests check the output for the captured values. A pointer to a struct is not enough: with `%s`, `%q` and `%t`, `fmt` follows it.

## Contract

```go
package fileset

// UploadProducer names an upload by its configuration version. It returns
// ErrProducer for a version of less than 4 bytes or that is not valid text, and
// for a zero token.
func UploadProducer(version string, capability token.Token) (Producer, error)

// Format and LogValue print only a fixed label.
func (s Set) Format(f fmt.State, verb rune)
func (s Set) LogValue() slog.Value

// Format and LogValue print the name and the version, and not the salt.
func (p Producer) Format(f fmt.State, verb rune)
func (p Producer) LogValue() slog.Value
```

```go
package remoterun

// CheckCapability returns ErrUploadDenied for a wrong or ended capability. The
// route calls it before it reads the body.
//
// Defense in depth: Finish checks the same again in its transaction.
func (cv *ConfigVersion) CheckCapability(capability token.Token, at time.Time) error

// CheckBody returns ErrUploadDenied for other bytes than those of a version that
// ended. It returns true for a version that waits for its content. The route
// calls it before it converts the body.
//
// Defense in depth: Finish checks the same again in its transaction.
func (cv *ConfigVersion) CheckBody(capability token.Token, body [sha256.Size]byte) (bool, error)
```

`internal/source/fileset` imports `internal/token` for this. The sentence on its imports in `cli-driven-remote-execution` changes with task 3.1.

The manifest gets one field:

- `salt`: 64 lowercase hexadecimal characters. A producer of uploads has the field. A producer of the server does not have it.

`Convert` returns `ErrProducer` for a zero `Producer`, before it reads the archive. `Read` returns `ErrCorrupt` for a manifest with an unknown producer, for an upload with a missing, short, long or uppercase salt, and for a producer of the server with a salt. No error has the salt in its text.

`Read` cannot check that the salt comes from the token, because no reader has the token. It checks the form only.

## Threats

| Boundary | Threat | Layer | Hostile test |
| --- | --- | --- | --- |
| Copy of the database | A guess of a small secret against the digest | the salt | Convert one archive with two tokens. The digests differ, and a manifest from the content alone, or with a salt from a value of the row, matches neither |
| Copy of the database | `body_mac` gives the salt, or the salt gives `body_mac` | two messages that are never equal | A body whose hash is part of the message of the salt |
| Writer | An upload with no token | constructor | A zero token, a version of 3 bytes, and a zero `Producer` |
| Upload route | A wrong or ended token makes the server read, convert and store | check before the first byte of the body, and again in the transaction | Each one with a good archive: the server reads no byte, and there is no spool file, no record and no blob. The transaction gets the same input directly |
| Upload route | A fault of the server, or a second request, ends a good upload | only a refusal of the archive ends a version | A blob store that fails one time, and one that fails for the slower of two requests |
| Launcher and server, on read | A manifest of an upload with no salt, or of the server with one | check at the reader | Give `Read` each manifest with its own correct digest |
| Reader | An unknown producer | allowlist | `tfe.upload2`, an empty name, and a name in capitals |
| Caller outside the unit or job | The digest leaves its scope | Check access before returning a reference | Deny a different unit and a different job, then inspect the answer, error, denial entry and logs for the digest and blob key |
| Foreground storage and background cleanup | A store includes the key in an error | Hide the key and its hash, preserve the error class | Fail a put, get, stream read, close or delete and check the logs, errors, refusal entries and metric labels |
| Logs, audit, errors | The salt or a hash of a file leaves the seal | text forms with no manifest, and content behind a function | Print `Set`, `*Set`, `Producer` and a struct that has each in an unexported field, with each verb, and search for the salt, a path, the hash of a file and the hash of the tar file, as text, as hexadecimal and as decimal bytes |

**The limit that stays:** a person with a copy of the database and with the upload token can test a guess. `body_mac` has the same limit. The token is a part of the upload URL, so the log of a proxy can hold it. The docs page says this and tells the operator not to log the path of an upload. The server keeps the URL in no stored answer: a route that makes one is a secret answer for the store of repeated requests.
