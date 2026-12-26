# Design

## The structure

`fileset.Producer` gets unexported fields. The constructor of a producer of uploads takes the ID of the configuration version and the upload token, and keeps the salt that they give. It returns an error for an empty token. So the only way to convert an upload goes through a token, and a caller cannot forget the salt or give one of its own.

The reader looks up the name of the producer in a list. A name that is not on the list is an error. So a new producer cannot be stored before the list says whether it needs a salt.

The list has `tfe.upload`, a producer of uploads. The first producer of the server comes with the feature that renders files. The unexported functions of the package take the list as a value. The tests call them through `internal/source/fileset/export_internal_test.go` with a list that also has the producer `test`, a producer of the server. No list of the binary has it.

## The salt

- The key of the HMAC-SHA256 is the text of the upload token.
- The message is `opendustpan file set salt v1`, a zero byte, and the ID of the configuration version.
- `body_mac` has the same key. Its message is always 32 bytes, the hash of the body. The message of the salt is always longer. So no message of one is a message of the other, and one value does not give the other.
- The salt does not give the token.

The same token and the same bytes give the same manifest. A repeat after a crash between the record of the file set and the end of the upload finds its first record (ADR 199 decision 5: "Two writes of one key give one record"). Two uploads at the same time do the same. Nothing has to be redacted, so the order of the upload in `cli-driven-remote-execution` stays, with its rule that each step is idempotent.

A capability can end during the conversion. The version then stays `pending`, and no version names the file set. The removal of unused uploads after 24 hours takes it.

## The bytes of the manifest are secret

`Set.Manifest` returns the manifest, with the salt and the hashes of the files. The vault needs it to seal the manifest, and the route of the launcher sends it. No other code calls it. `fmt` prints unexported fields, so `Set` and `Producer` get `Format` and `LogValue` methods. They print the digest and the name of the producer only.

## Contract

```go
package fileset

// UploadProducer names an upload by its configuration version. It returns
// ErrProducer for an empty version or an empty token.
func UploadProducer(version string, capability token.Token) (Producer, error)

// Format and LogValue print the digest and no byte of the manifest.
func (s *Set) Format(f fmt.State, verb rune)
func (s *Set) LogValue() slog.Value

// Format and LogValue print the name and the version, and not the salt.
func (p Producer) Format(f fmt.State, verb rune)
func (p Producer) LogValue() slog.Value
```

The manifest gets one field:

- `salt`: 64 lowercase hexadecimal characters. A producer of uploads has the field. A producer of the server does not have it.

`Convert` returns `ErrProducer` for a zero `Producer`, before it reads the archive. `Read` returns `ErrCorrupt` for a manifest with an unknown producer, for an upload with a missing, short, long or uppercase salt, and for a producer of the server with a salt. No error has the salt in its text.

`Read` cannot check that the salt comes from the token, because no reader has the token. It checks the form only.

## Threats

| Boundary | Threat | Layer | Hostile test |
| --- | --- | --- | --- |
| Copy of the database | A guess of a small secret against the digest | the salt | Convert one archive with two tokens. The digests differ, and a manifest from the content alone, or with a salt from a value of the row, matches neither |
| Copy of the database | `body_mac` gives the salt, or the salt gives `body_mac` | two messages that are never equal | A body whose hash is part of the message of the salt |
| Writer | An upload with no token | constructor | An empty token, and a zero `Producer` |
| Launcher and server, on read | A manifest of an upload with no salt, or of the server with one | check at the reader | Give `Read` each manifest with its own correct digest |
| Reader | An unknown producer | allowlist | `tfe.upload2`, an empty name, and a name in capitals |
| Logs, audit, errors | The salt or a hash of a file leaves the seal | text forms with no manifest | Print `Set` and `Producer` with each verb, and search for the salt as text, as hexadecimal and as decimal bytes |

**The limit that stays:** a person with a copy of the database and with the upload token can test a guess. `body_mac` has the same limit.
