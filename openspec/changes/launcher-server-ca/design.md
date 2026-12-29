## Design

`cmd/dustpan-launcher` opens the file one time and checks the opened descriptor. It follows a link:
Kubernetes mounts a ConfigMap as `ca.crt -> ..data/ca.crt`, and `..data` is a link too. The path of the
target comes from the opened file, so the check of the directory and the read see the same file.

| Check | Refusal |
| --- | --- |
| The type | not a regular file |
| The size, before the read and again at the read | above 64 KiB |
| The place of the given path and of the target, against the given and the resolved work directory and secrets directory | in one of them |
| The mode | the group or other users can write |
| The owner, when the mount of the opened file is not read only (`fstatfs`, `ST_RDONLY`) | the user of the steps: the step user, or the user of the launcher when there is no step user |
| The blocks | none, more than 64, another type than `CERTIFICATE`, headers, or other text before, between or after the blocks. A line that is empty (also with only a CR) or starts with `#` is not other text. A `#` line that has `-----BEGIN` or `-----END` is refused |
| Each certificate | does not parse, or is not a CA (basic constraints) |
| Each subject | above 1024 bytes, not UTF-8, or with a control character |

`encoding/pem` jumps over a damaged block with no error. So the parser wants `-----BEGIN` at the start of
the rest before each block, after lines that are empty or start with `#`, and it refuses a rest that did not get shorter by
exactly one block. The limits of the number and of the subject are the ones of the server. So a file that
passes the start does not fail the session exchange for its form.

The open does not wait on a pipe (`O_NONBLOCK`). A refusal ends the launcher with the exit code 64.

The roots are the roots of the image plus the CAs of the file. If the launcher cannot read the roots of
the image, it uses only the CAs of the file, and it logs a warning that says so. The transport uses this pool only when the address of the TLS
dial is the host and the port of `--server`. With an HTTPS proxy, `net/http` dials the
proxy with the same function, so the address decides and not the transport. The TLS connection to the
server through a proxy uses the pool, because its name is the name of the server.

The transport clones its TLS configuration for each dial. For another address than the server, the clone
gets the roots of the image, so the added CAs never stay in it. The launcher refuses each redirect today, and this
does not change.

A certificate that ended or is not valid yet is no refusal at the start. The log of the launcher says it, and the
handshake fails with the usual error.

### Layers

| Hostile input | Layers |
| --- | --- |
| A file that a step wrote | the read before the first step; the check of the place, the mode and the owner |
| A link that moves to another file between two calls | one open; each check on the descriptor |
| A large file or a pipe | the check of the type and the size; the limit of the read |
| A private key, also a damaged one | the check of the block type; the check of the text outside the blocks; the error text has no content |
| A certificate that is no CA | the check at the start; the check of the chain in `crypto/x509` |
| A proxy with a certificate of the added CA | the choice of the pool by the address; the check of the name |
| A subject with control characters in the log or the API | the check at the start; the encoding of the logger; the check of the text by the server |
| A report from a changed launcher | the check of the server before it uses the handoff token; the check of the store at the write and at the read |

## Contract

`dustpan-launcher run ... [--server-ca-file <file>]`. `pkg/launcher.Args` gets `ServerCAFile string`.

`POST /runner/v1/session` gets one optional field, and the job document gets the same list in the field
`serverCAs` of the phase:

```json
{"serverCAs": [{"subject": "CN=Acme Root", "notAfter": "2030-01-01T00:00:00Z", "sha256": "..."}]}
```

`sha256` is the hash of the DER bytes of the certificate, in 64 lower-case hexadecimal digits. `notAfter`
is in RFC 3339 and UTC. The list has 1 to 64 entries, and an absent field means none.

The server checks the field after the proof and the nonce and before it uses the handoff token, in the same place as
the step user. A list that is empty or too long, an unknown or a double key, a subject outside the limits or
another hash gives 400 `invalid` (`protocol.ErrorInvalid`) with one fixed reason. The refusal writes a denied audit entry. The
values are a report of the launcher: the server does not use them for a decision.

```go
package job

// ServerCA names one CA that a launcher added for its connection to the server.
type ServerCA struct {
	Subject  string
	NotAfter time.Time
	SHA256   string
}

// CheckServerCAs returns ErrInvalid for a list outside the limits.
func CheckServerCAs(cas []ServerCA) error

// Phase.ServerCAs is the list of the last launcher of the phase, or nil.

// RecordStore.RecordServerCAs replaces the list of the phase of pc. It returns ErrInvalid for a
// bad list, namespace.ErrFenced for a stale fence, ErrNotFound for an unknown job, and
// ErrClaimLost for a claim that is not live. It also works while a cancel is requested.
RecordServerCAs(ctx context.Context, pc PhaseClaim, cas []ServerCA) error
```

`protocol.SessionRequest` gets `ServerCAs json.RawMessage` with the tag `json:"serverCAs,omitempty"`. A
strict tokenizer reads it, like the step user. `runner.SessionOpen` does not change.

The handler records the list after it made the answer of the session, in the same place as the audit entry
of the step user. A record that fails gives the error of the store, and the launcher starts no step. The
session of a sweep has no job and no phase: the server checks the list and records nothing.

The phase in the job record gets `serverCAs`. The job record is one stored document, so no table and no
column changes. The task 2.2 checks this first and corrects this section if a column is necessary.
