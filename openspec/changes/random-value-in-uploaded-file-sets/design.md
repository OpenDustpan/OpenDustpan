# Design

## The structure

`fileset.Producer` gets unexported fields. Only two kinds of constructor make one: a producer of uploads, and a producer of the server. `Convert` asks the producer whether it needs the random value, and makes the value itself. So no caller can forget the value, give a fixed one, or read it: `Set` has no method that returns it.

The reader decodes the name of the producer and looks it up in the same list. A name that is not on the list is an error. So a new producer of uploads cannot be stored with a digest that confirms a guess because somebody forgot a check: its name does not work before it is on the list with its kind.

The list has `tfe.upload`, a producer of uploads. The first producer of the server comes with the feature that renders files.

## Contract

```go
package fileset

// UploadProducer names an upload by its configuration version.
func UploadProducer(version string) Producer
```

The manifest gets one field:

- `salt`: 64 lowercase hexadecimal characters, the 32 random bytes. A producer of uploads has the field. A producer of the server does not have it.

`Convert` returns the error of the random source when it gives no bytes, and writes no file set. `Convert` returns `ErrArchive` for a producer that is not on the list. `Read` returns `ErrCorrupt` for a manifest with an unknown producer, with a missing, short, long or uppercase salt for an upload, or with a salt for a producer of the server. No error has the value in its text.

## The upload

The handler hashes the body while it writes the spool file. In this order:

1. Read the version and check the token and its expiry.
2. If the version is `uploaded`, compare the body with `body_mac`. The same bytes get 200 with no conversion. Other bytes get 403.
3. If the version is `pending`, convert the body, store the file set, and set the version to `uploaded`.

Today equal bytes give an equal digest, so a repeated conversion finds its first record. With the random value it makes another file set. Step 2 stops this for a repeat that comes after the first result. Two requests at the same time can both pass it. The fenced update lets one win. The file set of the other is named by no version. The server redacts it at once, and the removal of unused uploads after 24 hours is the second layer.

A plan and an apply of one run read the digest from the job. Neither converts the upload again.

## Threats

| Boundary | Threat | Layer | Hostile test |
| --- | --- | --- | --- |
| Copy of the database | A guess of a small secret against the digest | random value | Convert the same archive two times. The digests differ, and a manifest that is built from the content alone matches neither |
| Writer | An upload with no value | encode at the writer | Remove the value in the writer. The reader refuses the set, and the test of the writer fails |
| Launcher and server, on read | A manifest of an upload with no value, or of the server with one | check at the reader | Give `Read` each manifest with its own correct digest |
| Reader | An unknown producer | allowlist | `tfe.upload2`, an empty name, and a name in capitals |
| Answers, logs, audit, errors | The value leaves the seal | no accessor | Read each API answer, log line, audit entry and error of one upload, and search for the value |
| Random source | It fails or gives fewer bytes | fail closed | A source that fails, and one that ends early. No file set is stored |
