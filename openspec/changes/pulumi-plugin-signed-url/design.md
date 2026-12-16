## Context

On main, a developer downloads a private Pulumi plugin from
`GET /api/dustpan/v1/namespaces/{namespace}/registry/plugins/{file}` with an
access token (`internal/api/registry/plugin.go` `downloadPlugin`). The service
checks `registry:read` on the namespace, checks the SHA-256 of the stored blob
before the first byte, bounds the spools and audits each answer
(`internal/registry/service/plugin.go` `ResolvePluginArchive`,
`StreamPluginArchive`).

The Pulumi CLI cannot use that route: its https plugin source sends no
credential and appends the archive name to the URL path
(sdk/go/common/workspace/plugins.go (in pulumi/pulumi) `httpSource.Download` at
`pulumi/pulumi@61cf895`). It does ask the backend registry route with the
backend access token before it downloads, unless `--server`, `--file`, a
built-in name or `PULUMI_DISABLE_REGISTRY_RESOLVE` turns the lookup off. The
proposal gives the source lines and the log of the real CLI 3.268.0.

So the server answers the lookup with a URL that carries a short-lived
signature in a path segment. The owner chose this on 2026-12-16 (RFC 137 option
3), with two fallbacks.

## Decisions

1. **Discovery routes in the Pulumi adapter.** `internal/api/pulumi` serves
   `GET /api/registry/packages/{source}/{publisher}/{name}/versions/{version}`
   and `GET /api/registry/packages`. The adapter maps the path to a
   `service.PluginRef` request and calls the registry service. It never calls
   `internal/api/registry` (adapters never call each other). The URL comes back
   from the service as a value of the NEW type `registry.PluginURL`.
2. **Mapping, with an allowlist.** `source` must be the literal `private`.
   `publisher` must pass `namespace.ParseName`. `name` must pass the plugin name
   rule of `registry.Address.Validate` (lowercase letters, digits, single
   dashes, at most 64 characters). `version` must be `latest` or a version that
   `semver` parses with no build part, at most 64 bytes. Any other value gets
   404, the same answer as an unknown plugin. The service resolves the
   namespace name to its namespace ID once, and every later read uses the ID.
3. **List route for the bare name.** `name` is required and is an exact match.
   `limit` is 1 to 499 (the CLI sends 499), default 499. `continuationToken` is
   the namespace name after which the page starts, checked with
   `namespace.ParseName`. The answer holds one entry for each namespace where
   the caller holds `registry:read` and a plugin of that name has a version
   that `latest` selects, ordered by namespace name. A namespace where the
   caller has no read access is left out and is not audited one by one: the
   answer writes one audit entry with the count of entries.
4. **Life cycle.** `latest` selects the highest version in the state
   `published` or `deprecated`. The list uses the same rule. An exact version
   in the state `retracted` resolves (a pinned install keeps working). An exact
   version in the state `revoked` gets 404 with the text of decision 2. Before
   `artifact-registry-lifecycle-cli` lands, every version is `published`.
5. **The signed plugin URL.** The URL is
   `<public URL>/api/dustpan/v1/plugin-downloads/<token>`. The CLI appends
   `/pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`. The token is
   `v1.<payload>.<mac>`, both parts base64url with no padding, at most 512
   bytes in all. The payload holds, in fixed order with a length prefix for
   each field: the namespace ID, the plugin name, the version, the expiry in
   Unix seconds, the issuer principal ID, the issuance ID (16 random bytes) and the key
   ID. The payload holds no grant ID: a principal can hold the action through
   more than one grant, so the audit entries name the grants (decision 10). The MAC is HMAC-SHA256 over
   the version label `v1` and the payload, with the key of the key ID. The
   payload holds no secret: it is integrity-protected, not encrypted, and the
   docs say so. The payload has no platform, so one URL serves each platform of
   the version.
6. **Validity.** Expiry is issue time plus 300 seconds. The verify accepts an
   expiry that is after the current time and not more than 360 seconds after
   it (60 seconds of clock skew between instances). The download checks the
   expiry when the request arrives. The stream then finishes, bounded by the
   existing archive size and the server write timeout. The values are
   constants. The discovery answer shows the expiry as
   `pluginDownloadURLExpiresAt` (an extra field, which the Pulumi CLI ignores),
   and `GET /api/dustpan/v1/settings` shows
   `registry.pluginURLValiditySeconds: 300` and
   `registry.pluginURLClockSkewSeconds: 60` as effective values that the
   operator cannot change.
7. **The signing key.** A random 32-byte key from `crypto/rand`. The server
   seals it with `secret.InstallationSecrets.Seal` under the installation scope
   `registry-plugin-url-key`, bound to the key ID, and stores it in the NEW
   table `registry_url_keys`. Every instance reads the same rows (ADR 280). The
   server makes the first key at the first issue, with an insert that keeps the
   first row when two instances race. The key never leaves the process in
   clear text. With no key-encryption key, discovery answers 503 with code
   `secret.key-not-configured`, and the download route refuses each request:
   the server issues no URL that it could not check.
8. **Rotation.** `POST /api/dustpan/v1/registry/plugin-url-keys/rotate`
   with the action `server:manage-settings`. It makes a new current key. The
   previous key verifies until the rotation time plus 360 seconds, and a
   housekeeping sweep then deletes it. With the body
   `{"endIssuedURLs": true}`, the previous key is deleted in the same
   transaction, and each URL issued before stops working at once. The table
   holds at most two rows. Each rotation and each delete writes an audit
   entry with the old key ID and the new key ID. `GET` on
   `/api/dustpan/v1/registry/plugin-url-keys` (action `server:read-settings`) lists the key IDs,
   their creation times and the time each previous key stops verifying. It
   never returns key bytes.
9. **Point-of-use checks at download.** After the signature check and before
   the blob is read, the service: reads the namespace by ID and refuses a
   namespace in the state `disabled` or `deleted`; authorizes the issuer
   principal of the payload for `registry:read` on the namespace object again
   (a grant revoked after the issue stops the URL); reads the release and
   refuses `revoked` with 409 `registry.version-revoked`. Then the existing
   path runs: the spool bound, the SHA-256 check before the first byte, the
   stream.
10. **Audit.** Discovery writes one entry for each answer: the principal, the
    grant IDs that `access.Authorizer.Explain` names for `registry:read` on
    the namespace (or the administrator flag, which holds the action through
    no grant), the namespace ID, the plugin, the version, the issuance ID and the
    expiry, with the action `registry:read` and the event
    `registry.plugin-url-issued`. Each refusal of discovery writes a denied
    entry through the shared denial limiter. A refusal that names no readable
    namespace goes to the installation scope, as on main. The download writes
    one entry for each answer with the event `registry.plugin-downloaded` or a
    denied entry: the issuer principal from the payload, the grant IDs that
    `Explain` names at the time of the download, the issuance ID, the platform and the outcome. An entry for a token that fails
    the signature check names no field of the payload, because a field of an
    unchecked payload is not a fact. No entry, log line, metric label or error
    text holds the token or the MAC.
11. **Headers of the download answer.** `Cache-Control: no-store`,
    `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and
    `X-Dustpan-Archive-SHA256: <hex>` (the stored SHA-256 that the server
    checked). The existing token route gets the same SHA-256 header, so that
    fallbacks A and B can check the archive.
12. **The route guard does not change.** The download route is registered as
    a signed route, like `internal/api/tfe/registry.go` `enforceSigned` does for the provider
    file route: no `Authorization` header is read, and the handler checks the
    signature before any store read. `route.Guard.Authenticate` keeps the
    `token` and `Bearer` schemes only (owner decision 2 of 2026-12-16).
13. **Fallback A, curl.** The docs page gives three commands: `curl` with the
    token and `-D` to keep the headers, `sha256sum -c` against the
    `X-Dustpan-Archive-SHA256` value, and
    `pulumi plugin install resource payments 1.0.0 --file <archive>`. The
    Pulumi CLI checks no checksum with `--file`, so the docs check it before.
14. **Fallback B, `opendustpan registry plugin install`.** The command takes
    `<namespace>/<name> <version>`, with `--os` and `--arch` (default: the
    platform of the process) and `--pulumi` (default: `pulumi` from `PATH`,
    through `exec.LookPath`). It checks each argument with the allowlists of
    decision 2 before it sends a request. It downloads from the existing token
    route into a file of mode 0600 in a new directory from `os.MkdirTemp`, with
    a bound of 512 MiB and the timeout of the client. It compares the SHA-256 of
    the bytes with `X-Dustpan-Archive-SHA256` and refuses a mismatch or a
    missing header. It then runs
    `exec.Command(pulumi, "plugin", "install", "resource", name, version, "--file", path)`
    with an argument list, never a shell, and with an environment that holds no
    variable of the OpenDustpan CLI that carries a token. It deletes the
    directory at the end, also on failure. It prints the plugin, the version,
    the platform and the SHA-256, and it exits with the exit code of the Pulumi
    CLI.

## Structure

- The NEW unexported type `pluginURLClaims` in NEW file `pkg/registry/pluginurl.go`
  holds the fields of the payload. Only `newPluginURLClaims` makes one, and it
  checks each field with the allowlists of decision 2 and a non-zero
  expiry. The NEW type `PluginURLSigner` holds an unexported key set; only
  `NewPluginURLSigner` makes one and it refuses a key shorter than 32 bytes and
  an empty key ID. `Sign` takes `pluginURLClaims` only, so no caller can sign a
  free-form value.
- `Verify` returns the NEW type `VerifiedPluginURL`, which has unexported
  fields and no exported constructor. `service.StreamSignedPluginArchive`
  takes a `VerifiedPluginURL`, so no code path can stream a signed download
  with a token that was not verified. This makes the bug class "the handler
  forgets to verify" impossible by type, not by a check.
- The key bytes live in an unexported field of the signer and have no
  `String`, `GoString` or `LogValue` method that prints them. `LogValue`
  returns the key ID only. golangci-lint `forbidigo` gets a rule that refuses
  `fmt.Sprint`/`slog.Any` on a `PluginURLSigner` value, so that a later change
  cannot log it.
- The check of the archive name against the claims stays a check: no type can
  make the CLI send a name that matches. A mutation test removes it.
- No call site needs a rewrite: the change adds routes and types.

## Contract

### Pulumi-compatible API

`GET /api/registry/packages/{source}/{publisher}/{name}/versions/{version}`

- Authorization: access token (`Authorization: token <t>` or `Bearer <t>`),
  through the existing guard of the Pulumi adapter. Action `registry:read` on
  the object `namespace/<namespace ID>`, checked in the service.
- 200, `Content-Type: application/json`:

  ```json
  {
    "name": "payments",
    "publisher": "acme",
    "source": "private",
    "version": "1.0.0",
    "isFeatured": false,
    "packageStatus": "ga",
    "readmeURL": "",
    "schemaURL": "",
    "pluginDownloadURL": "https://dustpan.example.com/api/dustpan/v1/plugin-downloads/v1.<payload>.<mac>",
    "pluginDownloadURLExpiresAt": "2026-12-16T10:05:00Z",
    "createdAt": "2026-12-16T09:00:00Z",
    "visibility": "private"
  }
  ```

  `createdAt` is the publish time of the version, RFC 3339 in UTC.
  `pluginDownloadURLExpiresAt` is RFC 3339 in UTC, to the second.
- 401: no token or a token that is not valid. The existing answer of the
  adapter.
- 404, `{"code": 404, "message": "plugin acme/payments version 1.0.0 not found"}`:
  a source other than `private`, a value outside an allowlist, an unknown
  namespace, no `registry:read`, an unknown plugin or version, a revoked
  version. Error code in the audit entry: `registry.not-found`.
- 503, `{"code": 503, "message": "..."}` with code `secret.key-not-configured`
  in the audit entry: no key-encryption key.
- No paging, no ETag. `Cache-Control: no-store`.

`GET /api/registry/packages?name=<name>&limit=<n>&continuationToken=<namespace>`

- Authorization as above, for each namespace of the answer.
- 200: `{"packages": [<the object above>, ...], "continuationToken": "<namespace>"}`.
  `continuationToken` is absent on the last page.
- 400, code `registry.invalid`: `name` missing or outside the allowlist,
  `limit` outside 1 to 499, `continuationToken` outside the namespace name
  rule.

### Tool-neutral API

`GET /api/dustpan/v1/plugin-downloads/{token}/{file}`

- No authorization header. The signature is the authorization. Point-of-use
  authorization of the issuer principal: `registry:read` on
  `namespace/<namespace ID>`.
- `{file}`: `pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`, with
  `<name>` and `<version>` equal to the claims and `<os>` and `<arch>` in
  `[a-z0-9]{1,32}`.
- 200: the archive bytes, `Content-Type: application/octet-stream`, the
  headers of decision 11.
- 403, code `registry.signature-invalid`: a token outside the allowlist, an
  unknown version label, an unknown key ID, a MAC that does not match, an
  expiry in the past or too far in the future, a file name that does not match
  the claims. Body: "the plugin download URL is not valid or has expired: run
  pulumi plugin install resource <namespace>/<name> <version> again" only when
  the claims verified, else "the plugin download URL is not valid".
- 403, code `registry.archive-corrupt`: the SHA-256 check of the stored blob
  fails (existing answer).
- 404, code `registry.not-found`: the issuer lost `registry:read`, the
  namespace is disabled or deleted, the platform has no archive.
- 409, code `registry.version-revoked`: the version is revoked.
- 503, code `registry.spools-busy`, `Retry-After` (existing answer).

`GET /api/dustpan/v1/registry/plugin-url-keys`

- Action `server:read-settings` on the installation.
- 200: `{"keys": [{"keyID": "puk-…", "createdAt": "<RFC 3339>", "state": "current"},
  {"keyID": "puk-…", "createdAt": "<RFC 3339>", "state": "previous", "verifiesUntil": "<RFC 3339>"}],
  "validitySeconds": 300, "clockSkewSeconds": 60}`.

`POST /api/dustpan/v1/registry/plugin-url-keys/rotate`

- Action `server:manage-settings` on the installation. Header
  `Idempotency-Key` required.
- Body: `{"endIssuedURLs": false}` (default `false`).
- 200: the list answer above. 400 `registry.invalid` for an unknown field.
  403 `forbidden`.

`GET /api/dustpan/v1/settings` gains the read-only effective
values `registry.pluginURLValiditySeconds` (300) and
`registry.pluginURLClockSkewSeconds` (60).

### Go

```go
// pkg/registry/pluginurl.go (NEW file)
type PluginURLSigner struct{ /* unexported */ }
func NewPluginURLSigner(keys []PluginURLKey, now func() time.Time) (*PluginURLSigner, error) // ErrInvalid
type PluginURLKey struct{ ID string; Secret []byte; VerifiesUntil time.Time } // VerifiesUntil zero: current key
func (s *PluginURLSigner) Sign(c pluginURLClaims) (PluginURL, error)          // ErrInvalid
func (s *PluginURLSigner) Verify(token, file string) (VerifiedPluginURL, error) // ErrSignatureInvalid
type PluginURL struct{ Token string; ExpiresAt time.Time }
type VerifiedPluginURL struct{ /* unexported */ }
func (v VerifiedPluginURL) Namespace() namespace.ID
func (v VerifiedPluginURL) Plugin() string
func (v VerifiedPluginURL) Version() string
func (v VerifiedPluginURL) Platform() (os, arch string)
func (v VerifiedPluginURL) Issuer() (principalID, issuanceID string)

var ErrSignatureInvalid = errors.New("registry: plugin URL signature is not valid")

// pkg/registry/ports.go
type PluginURLKeyStore interface {
	// CurrentPluginURLKey returns the sealed current key, or ErrNotFound.
	CurrentPluginURLKey(ctx context.Context) (SealedPluginURLKey, error)
	// CreatePluginURLKey stores k as the current key unless a current key
	// exists, and returns the stored current key either way.
	CreatePluginURLKey(ctx context.Context, k SealedPluginURLKey) (SealedPluginURLKey, error)
	// RotatePluginURLKey makes next the current key and the current key the
	// previous key that verifies until verifiesUntil. A zero verifiesUntil
	// deletes the current key. It returns ErrConflict when the current key is
	// not expectCurrent.
	RotatePluginURLKey(ctx context.Context, expectCurrent string, next SealedPluginURLKey, verifiesUntil time.Time) error
	// ListPluginURLKeys returns the current key and the previous key, if any.
	ListPluginURLKeys(ctx context.Context) ([]SealedPluginURLKey, error)
	// DeleteExpiredPluginURLKeys deletes each previous key whose
	// verifiesUntil is before now and returns the deleted key IDs.
	DeleteExpiredPluginURLKeys(ctx context.Context, now time.Time) ([]string, error)
}

// internal/registry/service
func (s *Service) ResolvePluginPackage(ctx context.Context, c *Caller, req PluginPackageRequest) (PluginPackage, error)
	// ErrNotFound, ErrInvalid, ErrAuthorizeFailed, secret.ErrKeyNotConfigured
func (s *Service) ListPluginPackages(ctx context.Context, c *Caller, req PluginPackageList) (PluginPackagePage, error)
	// ErrInvalid, ErrAuthorizeFailed, secret.ErrKeyNotConfigured
func (s *Service) StreamSignedPluginArchive(ctx context.Context, v registry.VerifiedPluginURL, w PluginWriter) error
	// ErrNotFound, ErrVersionRevoked, ErrIntegrity, ErrSpoolsBusy
func (s *Service) RotatePluginURLKey(ctx context.Context, c *Caller, endIssued bool) ([]PluginURLKeyInfo, error)
	// ErrAuthorizeFailed, ErrConflict, secret.ErrKeyNotConfigured
```

The conformance suite `pkg/registry/registrytest` gets the cases of
`PluginURLKeyStore`: the first create wins a race, a rotate with a stale
`expectCurrent` returns `ErrConflict`, a zero `verifiesUntil` leaves one row,
the delete removes only expired previous keys.

### Stored schema

Baseline migration of each dialect (`internal/store/schema/`):

| Column | SQLite | PostgreSQL | Note |
| --- | --- | --- | --- |
| `key_id` | `TEXT PRIMARY KEY` | `text PRIMARY KEY` | `puk-` and 26 characters of `ident` |
| `sealed` | `BLOB NOT NULL` | `bytea NOT NULL` | the output of `InstallationSecrets.Seal` |
| `wrapper_id` | `TEXT NOT NULL` | `text NOT NULL` | for the start-up check of the key-encryption key |
| `created_at` | `INTEGER NOT NULL` | `timestamptz NOT NULL` | |
| `verifies_until` | `INTEGER` | `timestamptz` | null for the current key |

A partial unique index on `verifies_until IS NULL` allows one current key.

### CLI output

`opendustpan registry plugin install acme/payments 1.0.0` on success prints
one line to standard error before the Pulumi CLI runs, and the output of the
Pulumi CLI after it:

```text
downloaded plugin acme/payments version 1.0.0 for linux-amd64, sha256 <hex>
```

On a SHA-256 mismatch it prints, exit code 1:

```text
error: the archive of plugin acme/payments version 1.0.0 for linux-amd64 fails its checksum: run opendustpan registry plugin install acme/payments 1.0.0 again
```

## Layers (defense in depth)

One table for each layer of code. Each row is a guard and its own hostile test,
which sends the input straight to that layer as if each other layer failed.

### Discovery handler (`internal/api/pulumi`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | Allowlists of decision 2 for `source`, `publisher`, `name`, `version`; length caps; `name`, `limit`, `continuationToken` of the list. | Table: `source=pulumi`, `publisher=ACME`, `../`, `%2F`, NUL, 65-byte name, `version=1.0.0+build`, `limit=0`, `limit=500`. Expect 404 or 400, and the fake service records no call. |
| Encode | JSON encoder only; the message names only allowlisted values; no request header in the answer. | A name with `<script>` reaches the handler with the allowlist removed through a test hook; the answer is JSON-escaped and the service is not called. |
| Limit | The list answer has at most 499 entries; the body of the request is not read. | A fake service returns 600 entries; the handler sends 499 and a continuation token. |
| Authorize | The handler passes the caller of the guard; a nil caller gets 401. | Call the handler with no caller in the context; expect 401 and no service call. |
| Fail closed and record | Any service error that is not `ErrNotFound` or `ErrInvalid` gives 500 or 503, never 200; the refusal is audited by the service. | A fake service returns an unknown error; expect 500 and no URL in the body. |

### Registry service (`internal/registry/service`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | The request type re-checks each field (defense in depth, the handler checks too). | Call `ResolvePluginPackage` direct with each hostile value of the handler table; expect `ErrInvalid` and no store read. |
| Encode | The claims hold the namespace ID from the store, never the name of the request. | Rename a namespace after an issue; the URL still names the same namespace ID and downloads the same release. |
| Limit | Expiry fixed to 300 seconds; scope is one namespace, plugin and version. | Sign, then verify with a file name of another version; expect `ErrSignatureInvalid`. |
| Authorize | `registry:read` on `namespace/<ID>` at issue, and again at download for the issuer. | Revoke the grant between issue and download; expect 404 and a denied audit entry that names the issuer and the grant. |
| Fail closed and record | Revoked, unknown state, missing key-encryption key, authorizer error: refuse and audit through the denial limiter. | An authorizer that returns an error; expect `ErrAuthorizeFailed`, no URL, one denied entry. An unknown state value in the store row; expect refusal. |

### Signer (NEW file `pkg/registry/pluginurl.go`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | Token: `^v1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`, at most 512 bytes; file name allowlist. | Table: 513 bytes, padding `=`, `v2.`, three dots, empty MAC, `%00`, a file name with `/`. Expect `ErrSignatureInvalid` before any MAC work. |
| Encode | Length-prefixed fields in fixed order; HMAC-SHA256; `hmac.Equal`. | Move one byte from the plugin field to the version field with equal total length; expect refusal. Flip each byte of the MAC; expect refusal. |
| Limit | Expiry after now and at most now plus 360 seconds. | Expiry at now, now minus 1, now plus 361; expect refusal. A URL signed with a previous key after `verifiesUntil`; expect refusal. |
| Authorize | The key ID must be in the key set; a previous key verifies only until `verifiesUntil`. | A token with a key ID that is not in the set; expect refusal. |
| Fail closed | A signer with no key, a key under 32 bytes, an unknown version label: error. | `NewPluginURLSigner` with a 31-byte key; expect `ErrInvalid`. |

### Download handler (`internal/api/registry`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | The token and file allowlists before `Verify` (defense in depth, the signer checks too). | Send the signer table through the route with the signer replaced by one that accepts everything; expect 403 and no service call. |
| Encode | The answer reflects no path value; the request log and the audit entry hold the route pattern, never the token. | After a download and after each refusal, scan the log buffer, the audit entries and the metric labels for the token and the MAC; expect no match. |
| Limit | Existing spool bound and archive size bound; `Cache-Control: no-store`. | Existing spool tests run on the new route; the header test reads `no-store`. |
| Authorize | The handler passes only a `VerifiedPluginURL` to the service; an `Authorization` header is ignored. | A request with a valid access token and a bad signature; expect 403. |
| Fail closed and record | Each refusal answers with no archive byte and is audited. | Corrupt the stored blob; expect 403 `registry.archive-corrupt`, zero body bytes, one denied entry with the issuance ID. |

### `opendustpan registry plugin install` (`internal/cli`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | Allowlists of decision 2 for the arguments, `--os` and `--arch`; refusal before any request, with no audit entry. | Table of hostile arguments; a fake server records no request. |
| Encode | `exec.Command` with an argument list; the archive path is in a new temporary directory. | A name such as `a;touch x` is refused at the boundary; with the check removed through a test hook, the fake `pulumi` binary receives it as one argument and no shell runs. |
| Limit | 512 MiB bound; the timeout of the client; file mode 0600; the directory is deleted at the end. | A fake server sends 512 MiB plus one byte; expect refusal and no file left. |
| Authorize | The token goes only to the configured server; the environment of the Pulumi CLI holds no token variable of the OpenDustpan CLI. | The fake `pulumi` binary writes its environment names to a file; the test finds no token variable name. |
| Fail closed | A missing or wrong `X-Dustpan-Archive-SHA256` stops the command before the Pulumi CLI runs. | A fake server sends a wrong header; the fake `pulumi` binary is not run; exit code 1. |

## Risks

- A URL leaks through the error text of the Pulumi CLI or a CI log. Bound: one
  plugin version, at most 360 seconds, and the grant of the issuer must still
  hold. A site administrator can end every issued URL at once with a rotation.
- The Pulumi CLI changes its URL shape. The e2e suite runs the real CLI on each
  pinned version and fails on a change.
- Clock skew of more than 60 seconds between instances refuses fresh URLs.
  The readiness check already reports clock skew to the database.
- A namespace with many plugins of one name in many namespaces makes the bare
  name ambiguous. The CLI then says so and lists the candidates. The docs use
  the `<namespace>/<name>` form.

## Diagrams

```mermaid
sequenceDiagram
participant C as Pulumi CLI
participant P as Pulumi adapter
participant S as registry service
participant R as registry adapter
C->>P: GET /api/registry/packages/private/acme/payments/versions/1.0.0 (token)
P->>S: ResolvePluginPackage
S->>S: authorize registry:read, read state, sign claims, audit
S-->>P: PluginPackage with PluginURL
P-->>C: 200 pluginDownloadURL
C->>R: GET /api/dustpan/v1/plugin-downloads/<token>/pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz (no credential)
R->>R: Verify -> VerifiedPluginURL
R->>S: StreamSignedPluginArchive
S->>S: namespace state, authorize issuer again, revoked check, SHA-256 before first byte, audit
S-->>C: archive bytes
```

## Threat model

| Boundary | STRIDE | Threat | Guard |
| --- | --- | --- | --- |
| Network to discovery | S | A caller with no read grant learns that a plugin exists. | The same 404 for each cause; audit of each refusal. |
| Network to download | S | A guessed or altered token. | HMAC-SHA256 with a 256-bit key; constant-time compare. |
| Network to download | E | A URL of one plugin downloads another plugin or another namespace. | Claims name the namespace ID, plugin and version; the file name must match. |
| Logs and proxies | I | The token is stored by a log or a proxy. | Short validity, one version, `no-store`, no server log of the token; rotation with `endIssuedURLs`. |
| Server state | T | A version revoked after the issue still downloads. | State read at download. |
| Server state | R | A download that no one can trace to a person. | The audit entry names the issuer principal, the grants that `Explain` names and the issuance ID. |
| Key store | I | The signing key leaks from the database. | Sealed under an installation-scope data key that the key-encryption key wraps. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Discovery | Database outage. | The CLI fails; run the command again. | No URL issued, no audit entry (the audit write fails too); the error log names the cause. |
| Discovery | No key-encryption key. | Operator configures the key. | 503; no URL issued. |
| Download | The URL expired during a slow CI step between discovery and download. | Run the command again. | 403; denied entry. |
| Rotation | Two administrators rotate at once. | The second gets 409 and lists the keys. | One rotation applied. |
| Fallback B | The Pulumi CLI fails after the download. | Run the command again. | Temporary directory deleted; exit code of the Pulumi CLI. |
