## Context

`source.Fetcher` (read only) `internal/source/source.go` is the port of the server to the git protocol of a Git host. It has no adapter. This change adds the client of the protocol, the git address on the Forge port, and the adapter of `Fetch`.

The client follows these documents of git: `gitprotocol-v2` (the capability advertisement, the command `fetch` and the sections of its answer), `gitprotocol-http` (the smart HTTP transport: the two requests, their content types and the header `Git-Protocol`), `gitprotocol-common` (the pkt-line format and its largest size), `gitprotocol-pack` (the side-band stream codes) and `gitformat-pack` (the header and the trailer of a pack). The code is written from these documents. No code of git, libgit2 or go-git is copied or imported.

## Decisions

The decisions D1 to D6 are in `proposal.md`. The points below are how the code applies them.

- One exchange is two requests: `GET <repository>/info/refs?service=git-upload-pack` and `POST <repository>/git-upload-pack`. Both carry `Git-Protocol: version=2`.
- The body of the POST is: `command=fetch`, `agent=opendustpan` when the host advertises `agent`, `object-format=<format>` when the host advertises it, a delimiter packet, `no-progress`, `ofs-delta`, `want <commit>`, `deepen 1`, `done`, a flush packet.
- The answer is an optional `shallow-info` section and the `packfile` section. In the `packfile` section, stream code 1 is the pack, 2 is progress text that the client reads over, and 3 is a fatal error of the host. The progress text and the pack packets with no pack data count against a limit of 1 MiB, with the length of each packet: the request asks for no progress, and these bytes do not count against the pack limit.
- Memory: the client holds one read buffer of 131,040 bytes, the size of two pkt-lines of the largest size. It gives each part of the pack to the writer from that buffer, with no buffer of its own. The memory and the number of allocations do not grow with the pack: the benchmark measures 128 allocations for a pack of 1 MiB and for one of 64 MiB.
- Time: the adapter sets one deadline for the whole fetch (30 minutes by default), and the client ends a request when the host sends no byte for the idle time (1 minute by default). The idle time does not run while the writer works, so a slow blob store does not end a fetch.

## Structure

- `gitwire.Credential` has unexported fields, and only `gitwire.NewCredential` makes one. It always names its host. The one function that sets the `Authorization` header compares the host of the request with it. So no caller can make a credential with no host, and no code path sends one to another host. It implements `fmt.Formatter`, so every format verb prints only its host.
- `gitwire.NewClient` copies the HTTP client of its caller and sets its own redirect rule on the copy. So no caller can give a client that follows a redirect. This matters because `net/http` sends the `Authorization` header again after a redirect to the same host name on another port or with no TLS.
- The reader of pkt-lines returns a kind (data, flush, delimiter, response end) with each packet. Each state of the answer reader handles each kind in one `switch`, so a special packet cannot pass as data.
- `packSink` is the only writer of pack bytes. It counts before it writes, so no caller can pass the limit.
- A structure cannot remove the need for the checks of untrusted bytes (lengths, section names, stream codes). Each is a guard with a removal test.
- No lint setting changes. No call site of other packages is rewritten: `GitURL` is a new method, and one adapter implements the port.

## Contract

### `internal/gitwire` (new)

```go
var (
	ErrInvalid     error // a request that the client refuses before it sends a byte
	ErrProtocol    error // an answer that breaks the git protocol
	ErrUnsupported error // no protocol version 2 over smart HTTP, no shallow fetch, or another object format
	ErrRemote      error // the Git host refused the fetch with a message of its own
	ErrTooLarge    error // the pack is above Request.MaxPack
	ErrRedirect    error // a redirect, or an answer from another address
	ErrStalled     error // no byte from the Git host in the idle time
)

type StatusError struct{ Code int } // an HTTP status other than 200

type ObjectFormat string // SHA1 = "sha1", SHA256 = "sha256"

// WriteError wraps an error of the writer of the pack.
type WriteError struct{ Err error }

type Credential struct{ /* unexported */ }

// ErrInvalid: an empty value, ':' in the user name, a control character.
func NewCredential(host, username string, secret []byte) (Credential, error)

type Client struct{ /* unexported */ }

// NewClient uses a copy of hc that follows no redirect, whatever the
// redirect rule of hc is. idle is a time.Duration; zero means
// DefaultIdleTimeout (1 minute).
// ErrInvalid: a nil hc or a negative idle time.
func NewClient(hc *http.Client, idle time.Duration) (*Client, error)

type Request struct {
	Repository string // https URL, no user name, query, fragment or '%'
	Commit     string // lowercase hex, 40 or 64 digits
	Format     ObjectFormat
	Credential *Credential // nil sends none
	MaxPack    int64 // bytes
}

type Result struct {
	Size   int64  // bytes
	SHA256 string // hex
}

// Errors: each sentinel above, *StatusError, io.ErrUnexpectedEOF for an
// answer that ends early, *WriteError for an error of w, the error of the
// context, and the error of the HTTP client.
func (c *Client) Fetch(ctx context.Context, req Request, w io.Writer) (Result, error)
```

### `pkg/forge` (one new method on `Tokens`)

```go
// GitURL returns the https address of repo for the git protocol. It makes
// no call to the Git host. It returns ErrInvalid for a repository name
// that fails the check of the other methods.
GitURL(repo string) (string, error)
```

The GitHub adapter answers `https://github.com/<owner>/<name>.git` for the API address `https://api.github.com`, and `https://<host>/<owner>/<name>.git` for an API address `https://<host>/api/v3` of GitHub Enterprise Server. For any other API address it answers the address with the same host and no path prefix.

### `internal/gitfetch` (new)

```go
// ErrConnection: no answer from the Git host, with one text for every cause.
var ErrConnection error

// Connections opens a forge connection; *forge.Service implements it.
type Connections interface {
	Open(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (forge.Forge, error)
}

// Namespaces reads a namespace, for the fence of an audit entry.
type Namespaces interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Auditor appends an audit entry; the audit store implements it.
type Auditor interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

type Config struct {
	Connections Connections
	Namespaces  Namespaces
	Audit       Auditor
	Rules       egress.Rules
	TLS         tlspolicy.Policy
	RootCAs     *x509.CertPool // nil means the system roots
	Resolver    *net.Resolver  // nil means the system resolver; a test sets it
	Timeout     time.Duration  // the whole fetch; zero means 30 minutes
	IdleTimeout time.Duration  // zero means gitwire.DefaultIdleTimeout
	MaxPack     int64          // bytes; zero means source.MaxPack
	Now         func() time.Time
	AuditLost   func() // counts an audit entry that the adapter could not write
	Logger      *slog.Logger // gets the cause of a failed connection
}

// source.ErrInvalid (pkg/source): a nil dependency, a negative time or a
// negative byte limit.
func New(cfg Config) (*Adapter, error)

func (a *Adapter) CloseIdleConnections()

// For returns the Fetcher of one caller. e holds who asks and why; the
// adapter uses it for the audit entry of a refusal.
func (a *Adapter) For(e audit.Entry) *Fetcher

// Fetch implements source.Fetcher.Fetch.
//   source.ErrInvalid (pkg/source): a request that fails Request.Validate,
//     or an entry of the caller that cannot make a valid denial entry.
//   source.ErrFetchFailed: the connection, the repository or the commit is
//     not there or not given, the Git host does not support the fetch, it
//     answered a redirect, or the rules refuse the address as it is written.
//   source.ErrTooLarge: the pack is above the limit.
//   any other error can pass, and the durable fetch retries it:
//     ErrConnection, a status such as 429 or 500, gitwire.ErrStalled, the
//     deadline, and an error of the writer.
func (f *Fetcher) Fetch(ctx context.Context, r source.Request, w io.Writer) (int64, string, error)
```

The audit entry of a refusal has the action `source:fetch`, the kind `security`, the outcome `denied`, the namespace of the request, the connection as the object ID, a reason that names the class (`address-refused` or `redirect`), and one change with the key `host` and the host of the repository address as it is written. It holds no credential, no address that a name resolved to and no part of an answer of the Git host. The write of an entry has a limit of 10 seconds of its own.

## Layers (defense in depth)

The attacker controls the repository of a code location (a namespace member), the DNS answers of its host, and every byte of the answer of the Git host.

| # | Layer | Where | Stops | Hostile test |
| --- | --- | --- | --- | --- |
| 1 | The request check | `gitwire.Request` | http, user name in the URL, query, fragment, `%`, a commit that is not an object ID (pkt-line injection), a credential for another host | request table: no request leaves |
| 2 | The credential match and the redirect rule of the client | `gitwire.NewClient`, `gitwire.Client` send | a credential to another host, to another port or without TLS | an HTTP client that follows redirects: the address of the redirect gets no request |
| 3 | The answer origin and status | `gitwire.Client` send | a redirect, an answer of another address, a status that is not 200, the "dumb" protocol | HTTP table |
| 4 | The pkt-line reader | `gitwire` | a length that is not valid, a packet above the largest size, an answer that ends early | pkt-line table and fuzz |
| 5 | The advertisement reader | `gitwire` | protocol version 0 or 1, a list with no end, a missing capability, another object format | advertisement table and fuzz |
| 6 | The answer reader | `gitwire` | a section that was not asked for, an unknown stream code, data after the end, an error text with control characters | answer table and fuzz |
| 7 | The pack sink | `gitwire` | a pack above the limit, bytes that are not a pack | limit rows: at the limit and one byte over |
| 8 | The idle time and the deadline | `gitwire`, `gitfetch` | a host that holds the connection open | stall tests |
| 9 | The outbound address rules at dial | `egresshttp` through `gitfetch` | a name that resolves to a loopback, private, link-local, metadata or mapped address; a numeric host form | resolver table: each refused range, with an audit entry |
| 10 | No redirect in the HTTP client | `egresshttp` through `gitfetch` | a redirect to any address | redirect test with an audit entry |
| 11 | The token only for the git address | `gitfetch` | a repository URL of another host or another repository with the token of the connection | table of URLs: no token is asked for or sent |
| 12 | The text of an error | `gitfetch` | a Git host that repeats the token in its message or in any other text of its answer that an error quotes, and a network error that names an address | a host that repeats the token; a connection that the network resets in the pack |
| 13 | The check of the denial entry before the fetch | `gitfetch` | a fetch that the adapter could not audit | an entry of the caller with no subject: no request leaves |

Each layer stops its attack alone. Layers 2, 3 and 10 overlap on purpose, and so do 1, 2 and 11.

## Threat model

- Server-side request forgery: a member sets the repository to a name that resolves to an internal address. Layers 9 and 10 stop it, and the reason for the job does not tell a refused address from a failed connection (D5).
- Credential theft: a member sets the repository to a host that they control, to get the token of the connection. Layers 1, 2, 10 and 11 stop it.
- A hostile or broken Git host: it sends an answer with no end, a huge packet, or a pack above the limit. Layers 4 to 8 bound the memory, the bytes and the time.
- Secrets in text: no error, log line or audit entry holds a token. `Credential` prints only its host with every format verb, and the tests check each error text.
- The pack content is not trusted by this change. The launcher checks every object (ADR 135 decision 4).

## Risks

- A Git host that serves only protocol version 0 or 1 fails with a reason that says so. D1 accepts this. The tests run against `git http-backend` only. The behavior of each hosted Git service is not measured here.
- A public repository of another account on the Git host of an app connection, given as a URL, is the git address of a repository that the installation cannot read. The forge answers `ErrNotFound` and the fetch fails. D4 accepts this: the address is on the host of the connection, so it gets the token or nothing.
- Each attempt of a durable fetch of a refused address writes one denial entry. The number of attempts of an operation bounds them. The worker change decides whether the shared denial limiter applies.
- A name with several addresses: the dialer skips a refused address and can connect to an allowed one. No connection opens to a refused address. When the allowed address does not answer, the error of the dialer is not the refusal, and no denial entry is written.
- The client asks for a commit by its ID. A Git host can give a commit that no branch of the repository reaches, for example a commit of a fork on a host that shares objects between forks. The job start resolves and stores the commit, and this change does not check how the commit relates to the ref.
- The interop tests need the program `git`. They skip on a machine with none. CI has git.
- Nothing calls the adapter until the worker change, which also makes it in the server with the rules of the Git hosts. Until then a reader of the code can see the adapter and its tests, and no job uses it.
- A refusal of the address rules answers at once, and a failed connection can take longer. A person who measures the time of a job could tell the two apart. The reason text does not, and the audit entry tells an administrator about each refusal.
- The conformance cases of `GitURL` and the tests of the adapter run in CI from this change on.
