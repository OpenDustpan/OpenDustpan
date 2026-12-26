# Design

## The structure

`fileset.Producer` gets unexported fields. The constructor of a producer of uploads takes the ID of the configuration version and the upload token, and keeps the salt that they give. It returns an error for an ID or a token that is not valid. So the only way to convert an upload goes through a token, and a caller cannot forget the salt or give one of its own.

The reader looks up the name of the producer in a list. A name that is not on the list is an error. So a new producer cannot be stored before the list says whether it needs a salt.

The list has `tfe.upload`, a producer of uploads. The first producer of the server comes with the feature that renders files. The unexported functions of the package take the list as a value. The tests call them through `internal/source/fileset/export_internal_test.go` with a list that also has the producer `test`, a producer of the server. No list of the binary has it.

## The salt

- The key of the HMAC-SHA256 is the text of the upload token.
- The message is `opendustpan file set salt v1`, a zero byte, and the ID of the configuration version.
- `body_mac` has the same key. Its message is always 32 bytes, the hash of the body. The constructor takes only a valid ID of a configuration version, so the message of the salt has more than 32 bytes. No message of one is a message of the other, and one value does not give the other.
- The salt does not give the token.
- HMAC-SHA256 replaces a key of more than 64 bytes with its SHA-256. For the upload token, that is the hash in the database. A token has 43 characters today. A test fails when a token gets longer than 64 bytes, because the salt and `body_mac` would then protect nothing.

## The upload

This order replaces the one of `cli-driven-remote-execution`. The handler hashes the body while it writes the spool file. Then:

1. It checks the token and its end against the stored version. A wrong or ended token gets 403. Nothing is converted or stored.
2. If the version ended, `uploaded` or `errored`, it compares the body with `body_mac`. The same bytes get the first answer again. Other bytes get 403. Nothing is converted or stored.
3. If the version is `pending`, it converts the archive. A refusal of the archive (`ErrArchive`, `ErrLimit`) ends the version as `errored`, with the reason.
4. It stores the file set and ends the version as `uploaded`. The end checks the token, its end and the body again in the transaction, as today.

**Only a refusal of the archive ends a version.** Each other error, for example of the disk or of the blob store, leaves the version `pending` and gets 500 or 503. OpenTofu can send the same bytes again. So a fault of the server never ends a good upload, and of two requests with the same good archive, neither can end the version as `errored`.

What stays after a fault:

| Case | What stays |
| --- | --- |
| The server stops after the record of the file set and before the end of the version, and the same bytes come again | One file set. The digest is equal, so the repeat finds the record (ADR 199 decision 5: "Two writes of one key give one record") |
| Two requests with the same bytes at the same time | One file set, for the same reason |
| Each of the two cases | Perhaps one stored tar file that no record names. The sweep of task 2.6c of `cli-driven-remote-execution` deletes it |
| Two requests with different bytes at the same time | One version, and one file set that no version names. The removal of unused uploads after 24 hours takes it |
| The token ends during the conversion | The version stays `pending`, and no version names the file set. The same removal takes it |

No request redacts a file set. So no request can destroy the file set that another one uses.

## The bytes of the manifest are secret

`Set.Manifest` returns the manifest, with the salt and the hashes of the files. The vault needs it to seal the manifest, and the route of the launcher sends it. No other code calls it. `fmt` prints unexported fields, so `Set` and `Producer` get `Format` and `LogValue` methods. They print the digest and the name of the producer only. The methods have value receivers, so they also apply to a `Set` that is not behind a pointer. `fmt` does not call a method on an unexported field of another type. So `Set` keeps its manifest, and `Producer` keeps its salt, behind a pointer to an unexported struct: `fmt` then prints an address there.

## Contract

```go
package fileset

// UploadProducer names an upload by its configuration version. It returns
// ErrProducer for an ID that is not one of a configuration version, and for a
// zero token.
func UploadProducer(version string, capability token.Token) (Producer, error)

// Format and LogValue print the digest and no byte of the manifest.
func (s Set) Format(f fmt.State, verb rune)
func (s Set) LogValue() slog.Value

// Format and LogValue print the name and the version, and not the salt.
func (p Producer) Format(f fmt.State, verb rune)
func (p Producer) LogValue() slog.Value
```

```go
package remoterun

// Check reports what an upload of the body with the hash body may do, before
// the server converts it. It returns ErrUploadDenied for a wrong or ended
// capability and for other bytes than those of a version that ended. The
// version waits for an upload when Check returns true.
//
// Defense in depth: Finish checks the same again in its transaction.
func (cv *ConfigVersion) Check(capability token.Token, body [sha256.Size]byte, at time.Time) (bool, error)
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
| Writer | An upload with no token | constructor | A zero token, an ID with another prefix or no name, and a zero `Producer` |
| Upload route | A wrong or ended token makes the server convert and store | check before the conversion, and again in the transaction | Each one with a good archive: no record and no blob. The transaction gets the same input directly |
| Upload route | A fault of the server, or a second request, ends a good upload | only a refusal of the archive ends a version | A blob store that fails one time, and one that fails for the slower of two requests |
| Launcher and server, on read | A manifest of an upload with no salt, or of the server with one | check at the reader | Give `Read` each manifest with its own correct digest |
| Reader | An unknown producer | allowlist | `tfe.upload2`, an empty name, and a name in capitals |
| Logs, audit, errors | The salt or a hash of a file leaves the seal | text forms with no manifest | Print `Set`, `*Set`, `Producer` and a struct that has each in an unexported field, with each verb, and search for the salt as text, as hexadecimal and as decimal bytes |

**The limit that stays:** a person with a copy of the database and with the upload token can test a guess. `body_mac` has the same limit. The token is a part of the upload URL, so the log of a proxy can hold it. The docs page says this and tells the operator not to log the path of an upload. The server keeps the URL in no stored answer: a route that makes one is a secret answer for the store of repeated requests.
