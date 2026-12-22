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
   caller has no read access is left out, and neither the answer nor its
   continuation token tells that. Each URL writes the entry of its issue
   (decision 10), so a count entry would add nothing. A list that left out a
   namespace writes one denied entry in the installation scope, through the
   denial limiter. The entry names no namespace.
4. **Life cycle.** `latest` selects the highest version in the state
   `published` or `deprecated`. The list uses the same rule. An exact version
   in the state `retracted` resolves (a pinned install keeps working). An exact
   version in the state `revoked` gets 404 with the text of decision 2. Before
   `artifact-registry-lifecycle-cli` lands, every version is `published`.
5. **The signed plugin URL.** The URL is
   `<public URL>/api/dustpan/v1/plugin-downloads/<token>`. The CLI appends
   `/pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`. The token is
   `pu1.<key ID>.<payload>.<mac>`, the last two parts base64url with no
   padding, at most 1024 bytes in all. `pu1` names the purpose (plugin
   download URL) and the format version. No sealed value of the session key
   ring and no other purpose uses this prefix: a sealed session value starts
   with `v1.` (`session.ErrCookieMalformed` names the form
   `v1.<key ID>.<base64url>`), so the two forms never parse as each other. The payload holds, in fixed
   order with a length prefix for each field: the namespace ID, the plugin name, the version, the expiry in
   Unix seconds, the subject, the kind and the administrator flag of the issuer, the issuance ID (16 random bytes)
   and the principal ID of the issuer. The principal ID is empty for a bootstrap administrator only. The key ID
   names the session key version that the URL key comes from (decision 7). The payload holds no grant ID: a principal can hold the action through
   more than one grant, so the audit entries name the grants (decision 10). The URL key is
   HKDF-SHA-256 of the session key version, with the whole HKDF info equal
   to the label `opendustpan plugin-download-url v1` and no salt (ADR 420
   decision 3.2). The ring derives it; the signer never sees it. The signer
   builds the message m: in fixed order, with a length prefix for each
   field, `pu1`, the namespace ID, the plugin name, the version, the expiry,
   the subject, the kind and the administrator flag of the issuer, the issuance ID and the principal ID of the issuer. It calls
   `PurposeKey.MAC(m)` to sign and `PurposeKey.Verify(m, mac)` to verify.
   The ring adds the label and the key ID to the MAC input, and `Verify`
   checks the 32-byte length and compares in constant time (the #5099
   Contract). So a MAC made for another purpose or another version never
   matches. The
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
7. **The signing key: a purpose key from the session key ring (ADR 420,
   owner decision of 2026-12-16).** The server makes no key of its own. The URL key
   is HKDF-SHA256 (`crypto/hkdf`) from the raw bytes of one version of the
   session key ring of ADR 297, with no salt and the info
   `opendustpan plugin-download-url v1` (a fixed label). The ring is the
   ADR 297 key ring that seals the console session cookies, with the port
   `session.KeyStore` and the version type `session.WrappedKey` in
   (read only) `pkg/session/cookie.go`. Its versions are `sk-…`, wrapped by the
   key-encryption key, a new version every 30 days
   (`session.DefaultKeyRotation`) or at `session.KeySealCountRotate` seals,
   reloaded by each replica each `session.KeyReloadInterval` (1 minute).
   On main the ring has its ports only:
   the branch work/dec16-session-key-ring implements it, and this change depends on it.
   - **Sign.** The signer takes the version that seals now (the newest
     version after its `SealsFrom`) and writes its ID into the token.
   - **Verify.** The verifier checks the key ID with
     `session.ValidKeyID` (form `^sk-[a-z0-9]{20}$`) and accepts a key ID of
     any version that the ring holds and that is not retired. A key ID that the replica does not hold
     makes the ring reload once, with the on-demand bound of the ring
     (`session.KeyOnDemandReloadEvery`, 10 seconds).
   - **What a ring change does to issued URLs.** Adding a version does not
     end URLs already issued: they verify with their own version until it
     retires or until they expire. Retiring a version ends each URL that it
     signed, on each replica within `session.KeyReloadInterval`. The docs
     page says both.
   - **Purpose separation.** The ring hands out no raw key bytes. The signer
     uses the port `session.PurposeKeys` of the ring change (#5099, branch
     work/dec16-session-key-ring), cited in the Contract below as is.
     `session.Purpose` is a closed struct with an unexported label; the
     signer passes `session.PurposePluginDownloadURL` and takes no label
     from any caller. The session cookies use the raw version key with
     AES-GCM and the cookie name as associated data. The URL uses a purpose
     key with HMAC-SHA256. So a URL token never opens as a cookie, and a
     cookie value never verifies as a URL. A hostile test covers each
     direction.
   - **No ring (defense in depth only).** A server with no key-encryption
     key does not start: `opendustpan serve` refuses before it opens the
     database ((read only) `cmd/opendustpan/main.go` `requireDecisions`),
     `dustpan.NewServer` returns `ErrMissingOption`, and #5099 `NewRing`
     returns `ErrInvalid` for a nil wrapper. The registry service still
     refuses when it holds no signer: discovery answers 503
     `secret.key-not-configured` with a denied entry, and the download route
     answers 503 with a denied entry. The code comment says that this check
     is a defense-in-depth layer and that it does not rely on the start
     check of the binary, the option check of `dustpan.NewServer` or the
     nil check of `NewRing`, so that an embedder that wires the service
     without a ring gets a refusal and not a URL that no one can check.
   - **Errors of the ring.**
     - `ErrRingStale` (#5099: no successful reload for `KeySealDelay`, 5
       minutes) from `SigningKey` or `VerifyingKey`: 503 with code
       `secret.key-not-configured`, `Retry-After: 60` and a denied entry, at
       discovery and at download. Never 200 and never 403: the URL may be
       valid, and the replica cannot tell.
     - `ErrNoSealingKey` from `SigningKey`: 503 with the same code and a
       denied entry at discovery.
     - Each other error of `VerifyingKey` (`ErrInvalid`,
       `ErrPurposeKeyUnknown`) and `ErrPurposeMAC` of `PurposeKey.Verify`:
       403 `registry.signature-invalid` and a denied entry at download.
   - **Validity against the ring (start check).** ADR 420 decision 5 asks
     that a value of a purpose is valid for a shorter time than the time
     between the last seal of a version and its retirement.
     `NewPluginURLSigner` calls `keys.SealToRetire()` and returns
     `ErrInvalid` when it is not greater than `PluginURLValidity +
     PluginURLClockSkew` (the constants, 300 s + 60 s). The server start
     then fails with that error. #5099 returns `MaxLengthBound` (7 days) as
     the guaranteed gap; a replica signs only while its ring is fresh
     (#5099 decision 8b), which makes the gap hold.
   - **Restore.** A backup holds no session key version, and a restore makes
     a new ring. So a restore ends each issued URL, as it ends each session.
     The docs page says so.
   - **Never stored.** The purpose key is not written to SQL, a blob, a
     backup, a file, a log, an audit entry, an error, a metric or an API
     answer. The ring computes it again for each sign and each verify.
8. **No key management of its own.** No new table, no new key storage and no
   rotation route. The rotation and the retirement of the session key ring
   are the only key events, and the ring change audits them. The audit entry
   of each issue and each download names the key ID, so a person can see
   which URLs a retirement ended.
9. **Point-of-use checks at download.** After the signature check and before
   the blob is read, the service: reads the namespace by ID and refuses a
   namespace in the state `disabled` or `deleted`; authorizes the issuer
   principal of the payload for `registry:read` on the namespace object again
   (a grant revoked after the issue stops the URL); reads the release and
   refuses `revoked` with 409 `registry.version-revoked`. Then the existing
   path runs: the spool bound, the SHA-256 check before the first byte, the
   stream.
10. **Audit.** Rewritten 2026-12-21 to match main. The issue writes one
    success entry with the action `registry:read` and the reason "plugin
    download URL issued": the principal, the plugin, the version, and the
    changes `registry.urlIssuance`, `registry.urlKeyId`,
    `registry.urlExpiresAt` and `registry.readGrants`. The last one holds the
    IDs of the stored grants that give `registry:read` on the namespace, from
    `access.Authorizer.GrantIDsFor`. `Explain` lists every grant of the
    principal on the object, also one that gives another action only, so it
    does not say why the read is allowed. The value is `administrator` for an
    administrator, who holds the action through no grant, and `none` when no
    stored grant gives the action. With no readable grants no URL and no
    archive goes out. Each refusal of discovery writes a denied entry through
    the shared denial limiter. A refusal that names no readable namespace goes
    to the installation scope, as on main. Each entry of a download with a URL
    that verifies names the principal, the outcome, the issuance
    ID, the key ID and the expiry of the URL, and, after the authorization,
    the grants at the time of the download. Each refused verify writes a
    denied entry of the subject `registry-plugin-url` through the shared denial
    limiter, with the reason sentinel. It names no field of the token, the key
    ID included, because a field of an unchecked token is not a fact. No
    entry, log line, metric label or error text holds the token or the MAC.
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
    through `exec.LookPath`). It refuses a program that `PATH` finds at a
    relative path or in the current directory, also through a full path or a
    link. A `--pulumi` value with `/` is the choice of the person, and a
    relative one starts at the current directory. It prints the full path of
    the program before it runs it. It checks each argument with the allowlists of
    decision 2 before it sends a request. It downloads from the existing token
    route into a file of mode 0600 in a new directory from `os.MkdirTemp`, with
    a bound of 512 MiB and the timeout of the client. It compares the SHA-256 of
    the bytes with `X-Dustpan-Archive-SHA256` and refuses a mismatch or a
    missing header. It then runs
    `exec.Command(pulumi, "plugin", "install", "resource", name, version, "--file", path)`
    with an argument list, never a shell, and with a fixed list of variables, which
    the docs page names. The list holds no proxy variable, because the install
    sends no request through a proxy, and no variable for a token. The command
    refuses a variable of the list whose value holds one of its tokens, before
    the download: with no `PULUMI_HOME`, the Pulumi CLI would install the plugin
    in another directory and report success. On Linux
    it deletes the name of the archive first and gives the open file as
    `/dev/fd/3`: Pulumi CLI 3.200.0, 3.250.0, 3.262.0 and 3.282.0 read it. On
    macOS nothing proves this read, so `path` stays in the directory of mode
    0700. On both systems another process of the same user can still change the
    archive, on Linux through `/proc`. A sealed memory file would not help:
    such a process can do more than that. The directory stays open for the run,
    and the command checks its mode and its owner. It deletes the
    directory at the end, also on failure. It prints the plugin, the version,
    the platform and the SHA-256, and it exits with the exit code of the Pulumi
    CLI.

## Structure

Rewritten 2026-12-18 to match main: `pkg/registry` is part of the public SDK
and imports no `internal` package, and the purpose-key port is
`sessionkeysvc.PurposeKeys` in `internal/sessionkeysvc`. So the signer lives in
the NEW package `internal/registry/pluginurl` (`Signer`, `NewSigner`, `Claims`,
`NewClaims`, `Verified`, `Platform`, the reason sentinels and
`ErrUnavailable`), with the names below mapped: `PluginURLSigner` is
`pluginurl.Signer`, `VerifiedPluginURL` is `pluginurl.Verified`,
`PluginURLValidity` and `PluginURLClockSkew` are `pluginurl.Validity` and
`pluginurl.ClockSkew`. The claims name the namespace ID and the namespace
name; the download reads the namespace by name and refuses a record with
another ID. The claims also name the subject, the kind and the
administrator flag of the issuer, so the download authorizes the same
principal again. They name the ID of the principal record of the issuer too.
`identity.Principal` holds no ID, so the service reads the record through the
NEW port `service.PrincipalReader`, which `principal.Store` satisfies: by
subject at the issue, and by the ID of the URL at the download, before the
authorization. The download authorizes the subject and the kind of the current
record. A record that is gone or disabled gives 404 and a denied entry. The same is
true for a temporary administrator after its end, which the service reads
through the NEW port `service.TempAdminReader` with its own clock: it does not
wait for the expiry sweep. A read that fails gives 500, as an authorizer that
fails does, and a failure entry. A
bootstrap administrator has no record: its URL has an empty ID, and a record
that gets the subject later ends it. Any other caller with no record, and a job
token, gets no URL. A URL does not carry the bound of a job token to one unit. The service methods are `ResolvePluginPackage`,
`VerifyPluginURL` and `OpenSignedPluginArchive`, which reuses
`ResolvePluginArchive` and `StreamPluginArchive`: the issuer is authorized
again in both, the revoked check and the SHA-256 check run as for the token
route.

- The NEW unexported type `pluginURLClaims` in NEW file `pkg/registry/pluginurl.go`
  holds the fields of the payload. Only `newPluginURLClaims` makes one, and it
  checks each field with the allowlists of decision 2 and a non-zero
  expiry. The NEW type `PluginURLSigner` holds an unexported
  `session.PurposeKeys`; only `NewPluginURLSigner` makes one, and it refuses a
  nil ring and a ring whose `SealToRetire` is too short (decision 7). The
  signer passes `session.PurposePluginDownloadURL` itself, and no exported
  function of `pkg/registry` takes a `session.Purpose` or a label string, so
  no caller can ask the ring for the key of another purpose through it. `Sign` takes `pluginURLClaims` only, so no caller can sign a
  free-form value.
- `Verify` returns the NEW type `VerifiedPluginURL`, which has unexported
  fields and no exported constructor. `service.OpenSignedPluginArchive`
  takes a `VerifiedPluginURL`, so no code path can stream a signed download
  with a token that was not verified. This makes the bug class "the handler
  forgets to verify" impossible by type, not by a check.
- The derived key bytes stay in the ring: `session.PurposeKey` (#5099) has
  unexported fields and gives only `KeyID`, `MAC(payload)` and
  `Verify(payload, mac)`. Its `String`, `GoString` and `LogValue` give the
  label and the key ID only. The signer never holds the bytes.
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
    "pluginDownloadURL": "https://dustpan.example.com/api/dustpan/v1/plugin-downloads/pu1.<key ID>.<payload>.<mac>",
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
  in the audit entry: the server has no signer (no session key ring), or
  `SigningKey` returns `session.ErrNoSealingKey`.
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
- 503, code `secret.key-not-configured`, `Retry-After: 60`: the ring is stale (`session.ErrRingStale`), or the service has no signer.

`GET /api/dustpan/v1/settings` gains the read-only effective
values `registry.pluginURLValiditySeconds` (300) and
`registry.pluginURLClockSkewSeconds` (60).

### Go

```go
// pkg/registry/pluginurl.go (NEW file)
type PluginURLSigner struct{ /* unexported */ }
const PluginURLValidity = 300 * time.Second
const PluginURLClockSkew = 60 * time.Second
// NewPluginURLSigner returns ErrInvalid for a nil keys or now, and when
// keys.SealToRetire() is not greater than PluginURLValidity+PluginURLClockSkew.
func NewPluginURLSigner(keys session.PurposeKeys, now func() time.Time) (*PluginURLSigner, error)
// Sign returns ErrInvalid for claims outside their allowlists, and wraps
// session.ErrNoSealingKey or session.ErrRingStale.
func (s *PluginURLSigner) Sign(ctx context.Context, c pluginURLClaims) (PluginURL, error)
// Verify returns an error that wraps ErrSignatureInvalid and one reason
// sentinel below, or one that wraps session.ErrRingStale (never mapped to
// ErrSignatureInvalid).
func (s *PluginURLSigner) Verify(ctx context.Context, token, file string) (VerifiedPluginURL, error)
type PluginURL struct{ Token string; ExpiresAt time.Time }
type VerifiedPluginURL struct{ /* unexported */ }
func (v VerifiedPluginURL) Namespace() namespace.ID
func (v VerifiedPluginURL) Plugin() string
func (v VerifiedPluginURL) Version() string
func (v VerifiedPluginURL) Platform() (os, arch string)
func (v VerifiedPluginURL) Issuer() (principalID, issuanceID string)

var ErrSignatureInvalid = errors.New("registry: plugin URL signature is not valid")

// Reason sentinels; each wraps ErrSignatureInvalid. The audit entry of a
// refused verify names the reason.
var (
	ErrURLMalformed    = fmt.Errorf("%w: malformed", ErrSignatureInvalid)              // form, length, prefix, ValidKeyID
	ErrURLKeyUnknown   = fmt.Errorf("%w: key unknown or retired", ErrSignatureInvalid) // a VerifyingKey error
	ErrURLMAC          = fmt.Errorf("%w: MAC does not verify", ErrSignatureInvalid)    // session.ErrPurposeMAC
	ErrURLExpired      = fmt.Errorf("%w: expired", ErrSignatureInvalid)
	ErrURLFileMismatch = fmt.Errorf("%w: file name does not match", ErrSignatureInvalid)
)

// pkg/session: the Contract of #5099 (branch work/dec16-session-key-ring,
// openspec/changes/session-key-ring/design.md, head 3f6c476), cited as is and
// not redefined here: the closed struct Purpose with
// PurposePluginDownloadURL; PurposeKey with unexported fields, KeyID(),
// MAC(payload) []byte and Verify(payload, mac) error; the port PurposeKeys
// with SigningKey, VerifyingKey and SealToRetire; ValidKeyID; and the errors
// ErrPurposeKeyUnknown, ErrPurposeMAC, ErrNoSealingKey and ErrRingStale.

// internal/registry/service
var ErrNoSigner = errors.New("registry: no plugin URL signer") // NEW; the server has no session key ring
func (s *Service) ResolvePluginPackage(ctx context.Context, c *Caller, req PluginPackageRequest) (PluginPackage, error)
	// ErrNotFound, ErrInvalid, ErrAuthorizeFailed, ErrNoSigner, session.ErrNoSealingKey, session.ErrRingStale
func (s *Service) ListPluginPackages(ctx context.Context, c *Caller, req PluginPackageList) (PluginPackagePage, error)
	// ErrInvalid, ErrAuthorizeFailed, ErrNoSigner, session.ErrNoSealingKey, session.ErrRingStale, session.ErrRingStale
func (s *Service) OpenSignedPluginArchive(ctx context.Context, v registry.VerifiedPluginURL, w PluginWriter) error
	// ErrNotFound, ErrVersionRevoked, ErrIntegrity, ErrSpoolsBusy
```

The conformance suite of `PurposeKeys` belongs to #5099.

### Stored schema

None. The change adds no table and no column. The key versions are the rows
of the session key ring.

### CLI output

`opendustpan registry plugin install acme/payments 1.0.0` on success prints
two lines to standard error before the Pulumi CLI runs, and the output of the
Pulumi CLI after it:

```text
downloaded plugin acme/payments version 1.0.0 for linux-amd64, sha256 <hex>
running "/usr/local/bin/pulumi"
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
| Authorize | `registry:read` on `namespace/<ID>` at issue, and again at download for the issuer. | Revoke the grant between issue and download; expect 404 and a denied audit entry that names the issuer and the issuance ID. |
| Fail closed and record | Revoked, unknown state, no signer (no ring), `ErrNoSealingKey`, authorizer error: refuse and audit through the denial limiter. | An authorizer that returns an error; expect `ErrAuthorizeFailed`, no URL, one denied entry. An unknown state value in the store row; expect refusal. |

### Signer (NEW file `pkg/registry/pluginurl.go`)

| Step | Guard | Hostile test |
| --- | --- | --- |
| Boundary check | Token: `^pu1\.sk-[a-z0-9]{20}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`, at most 1024 bytes, then `session.ValidKeyID` on the key ID; file name allowlist. | Table: more than 1024 bytes, padding `=`, `v1.` (a sealed session value), `pu2.`, key ID `sk-AAAA`, three dots, an empty MAC, `%00`, a file name with `/`. Expect `ErrURLMalformed` before any ring call. |
| Encode | The message m is length-prefixed in fixed order (`pu1`, namespace ID, plugin, version, expiry, issuer, issuance ID); `PurposeKey.MAC(m)` and `PurposeKey.Verify(m, mac)`; the ring adds the label and the key ID, checks the length and compares in constant time. | Move one byte from the plugin field to the version field with equal total length; flip each byte of the MAC; a 31-byte MAC. Expect `ErrURLMAC`. |
| Limit | Expiry after now and at most now plus 360 seconds. | Expiry at now, now minus 1, now plus 361; expect refusal. A URL whose key version is retired in a fake ring; expect refusal. |
| Authorize | `VerifyingKey` must return a key for the key ID: a version that the ring holds and has not retired. | An unknown key ID and a retired version in a fake ring (`ErrURLKeyUnknown`); a sealed session value sent as the token (`ErrURLMalformed`); a URL token sent as the session cookie to `sessionauth` (no session). |
| Fail closed | A signer with no ring or a short `SealToRetire` does not start; a ring error refuses. | `NewPluginURLSigner(nil, …)`; a fake ring with `SealToRetire` 360 s (`ErrInvalid`) and 361 s (accepted); a fake ring that returns an error. |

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
| Authorize | The token goes only to the configured server; the environment of the Pulumi CLI is a fixed list with no token variable. | The fake `pulumi` binary probes the names of the token variables; `TestPulumiEnv_FixedList` compares the names with the list. |
| Fail closed | A missing or wrong `X-Dustpan-Archive-SHA256` stops the command before the Pulumi CLI runs. | A fake server sends a wrong header; the fake `pulumi` binary is not run; exit code 1. |

## Risks

- A URL leaks through the error text of the Pulumi CLI or a CI log. Bound: one
  plugin version, at most 360 seconds, and the grant of the issuer must still
  hold. A retirement of the session key version ends every URL that it signed, within 1 minute. It also ends the console sessions sealed with that version.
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
R->>S: OpenSignedPluginArchive
S->>S: namespace state, authorize issuer again, revoked check, SHA-256 before first byte, audit
S-->>C: archive bytes
```

## Threat model

| Boundary | STRIDE | Threat | Guard |
| --- | --- | --- | --- |
| Network to discovery | S | A caller with no read grant learns that a plugin exists. | The same 404 for each cause; audit of each refusal. |
| Network to download | S | A guessed or altered token. | HMAC-SHA256 with a 256-bit key; constant-time compare. |
| Network to download | E | A URL of one plugin downloads another plugin or another namespace. | Claims name the namespace ID, plugin and version; the file name must match. |
| Logs and proxies | I | The token is stored by a log or a proxy. | Short validity, one version, `no-store`, no server log of the token; retirement of the session key version. |
| Server state | T | A version revoked after the issue still downloads. | State read at download. |
| Server state | R | A download that no one can trace to a person. | The audit entry names the issuer principal, the grants that give the read action and the issuance ID. |
| Key store | I | The signing key leaks from the database. | The session key versions are wrapped by the key-encryption key (ADR 297). The URL key is derived in memory and never stored. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Discovery | Database outage. | The CLI fails; run the command again. | No URL issued, no audit entry (the audit write fails too); the error log names the cause. |
| Discovery | No session key ring (no signer), or no version seals now. | Operator configures the key-encryption key; the ring adds a version. | 503; denied entry; no URL issued. |
| Download | The URL expired during a slow CI step between discovery and download. | Run the command again. | 403; denied entry. |
| Download | The session key version of the URL was retired. | Run the command again (the new URL uses the version that seals now). | 403; denied entry with the reason "key unknown or retired". |
| Fallback B | The Pulumi CLI fails after the download. | Run the command again. | Temporary directory deleted; exit code of the Pulumi CLI. |
