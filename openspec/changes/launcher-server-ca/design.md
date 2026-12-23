## Design

`cmd/dustpan-launcher` opens the file one time and checks the opened descriptor. It follows a link:
Kubernetes mounts a ConfigMap as `ca.crt -> ..data/ca.crt`, and `..data` is a link too. The path of the
target comes from the opened file, so the check of the directory and the read see the same file.

| Check | Refusal |
| --- | --- |
| The type | not a regular file |
| The size, before the read and again at the read | above 64 KiB |
| The place of the given path and of the target | in the work directory or the secrets directory |
| The mode | the group or other users can write |
| The owner, with a separate step user | the step user |
| The blocks | none, another type than `CERTIFICATE`, headers, or text after the last block |
| Each certificate | does not parse, or is not a CA (basic constraints) |

The open does not wait on a pipe (`O_NONBLOCK`). A refusal ends the launcher with the exit code 64.

The roots are the roots of the image plus the CAs of the file. If the launcher cannot read the roots of
the image, it uses only the CAs of the file. The transport uses this pool only when the address of the TLS
dial is the host and the port of `--server`. With an HTTPS proxy, `net/http` dials the
proxy with the same function, so the address decides and not the transport. The TLS connection to the
server through a proxy uses the pool, because its name is the name of the server.

A certificate that ended or is not valid yet is no refusal at the start. The log says it, and the
handshake fails with the usual error.

### Layers

| Hostile input | Layers |
| --- | --- |
| A file that a step wrote | the read before the first step; the check of the place, the mode and the owner |
| A link that moves to another file between two calls | one open; each check on the descriptor |
| A large file or a pipe | the check of the type and the size; the limit of the read |
| A private key | the check of the block type; the error text has no content |
| A certificate that is no CA | the check at the start; the check of the chain in `crypto/x509` |
| A proxy with a certificate of the added CA | the choice of the pool by the address; the check of the name |
| A subject with control characters in the log or the API | the encoding of the logger; the check of the text by the server |

## Contract

`dustpan-launcher run ... [--server-ca-file <file>]`. `pkg/launcher.Args` gets `ServerCAFile string`.

`POST /runner/v1/session` gets one optional field, and the job document gets the same list in the field
`launcherServerCAs` of the phase:

```json
{"serverCAs": [{"subject": "CN=Acme Root", "notAfter": "2030-01-01T00:00:00Z", "sha256": "..."}]}
```

The list has at most 64 entries, and a subject at most 1024 bytes. The server refuses a longer list, a
subject with a control character and a hash that is not 64 hexadecimal digits with 400 `invalid`. A
refusal writes a denied audit entry. The values are a report of the launcher: the server
does not use them for a decision.

The phase record gets the column `launcher_server_cas`: `jsonb` in PostgreSQL and `TEXT` in SQLite, empty
for none.
