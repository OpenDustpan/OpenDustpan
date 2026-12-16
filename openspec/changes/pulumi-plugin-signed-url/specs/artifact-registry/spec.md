## ADDED Requirements

### Requirement: Resolve a private plugin for the Pulumi CLI

When a caller with an access token asks `GET /api/registry/packages/private/{namespace}/{name}/versions/{version}` of the Pulumi-compatible API, the server SHALL answer the package metadata with a signed `pluginDownloadURL` only when the caller holds `registry:read` on the namespace and the version resolves, and SHALL answer 404 with the same text for each other cause.

#### Scenario: Exact version resolves
- **WHEN** a caller with `registry:read` in `acme` asks for `private/acme/payments` version `1.0.0`, and that version is published
- **THEN** the server answers 200 with `source` `private`, `publisher` `acme`, `name` `payments`, `version` `1.0.0`, a `pluginDownloadURL` under `/api/dustpan/v1/plugin-downloads/` and a `pluginDownloadURLExpiresAt` 300 seconds after the answer.

#### Scenario: Latest version resolves
- **WHEN** a caller with `registry:read` asks for version `latest`
- **THEN** the server answers the highest version that is published or deprecated, and never a retracted or revoked version.

#### Scenario: Retracted exact version resolves
- **WHEN** a caller asks for an exact version that is retracted
- **THEN** the server answers 200 with a signed URL, so that a pinned install keeps working.

#### Scenario: Revoked version not found
- **WHEN** a caller asks for an exact version that is revoked
- **THEN** the server answers 404 with code `registry.not-found` and issues no URL.

#### Scenario: No read access looks like no plugin
- **WHEN** a caller without `registry:read` in `acme` asks for a plugin that exists in `acme`
- **THEN** the server answers the same 404 status, code and text as for a plugin that does not exist, and writes a denied audit entry.

#### Scenario: Source other than private
- **WHEN** a caller asks for a source other than `private`, or a publisher, name or version outside its allowlist
- **THEN** the server answers 404 and reads no store.

#### Scenario: No token
- **WHEN** the request has no valid access token
- **THEN** the server answers 401 and issues no URL.

### Requirement: List a private plugin by its bare name

When a caller asks `GET /api/registry/packages?name={name}`, the server SHALL answer one entry with a signed URL for each namespace where the caller holds `registry:read` and a plugin of that name has a version that `latest` selects, and SHALL leave out every other namespace.

#### Scenario: Two readable namespaces
- **WHEN** a caller can read `acme` and `beta`, and both hold a plugin `payments`
- **THEN** the answer holds two entries ordered by namespace name, and the Pulumi CLI reports the name as ambiguous.

#### Scenario: Unreadable namespace left out
- **WHEN** a namespace that the caller cannot read holds a plugin of that name
- **THEN** the answer has no entry for it.

#### Scenario: Bad list request
- **WHEN** `name` is missing or outside its allowlist, or `limit` is outside 1 to 499
- **THEN** the server answers 400 with code `registry.invalid`.

### Requirement: Signed plugin URL

The server SHALL sign each plugin download URL with HMAC-SHA256 over the namespace ID, the plugin, the version, the expiry, the issuer principal ID, the issuance ID and the key ID, SHALL put the signature in a path segment, and SHALL accept it for at most 360 seconds.

#### Scenario: URL covers each platform of the version
- **WHEN** the Pulumi CLI appends `pulumi-resource-payments-v1.0.0-darwin-arm64.tar.gz` to a URL issued for `acme/payments` version `1.0.0`
- **THEN** the download route accepts the signature.

#### Scenario: URL does not cover another version
- **WHEN** a client appends the archive name of version `1.0.1` to a URL issued for version `1.0.0`
- **THEN** the download route answers 403 with code `registry.signature-invalid` and sends no archive byte.

#### Scenario: Expired URL refused
- **WHEN** a client uses a URL more than 360 seconds after its issue
- **THEN** the download route answers 403 with code `registry.signature-invalid`.

#### Scenario: Altered URL refused
- **WHEN** one byte of the token is changed
- **THEN** the download route answers 403 with code `registry.signature-invalid` and writes a denied audit entry that names no field of the payload.

#### Scenario: Effective validity shown
- **WHEN** a site administrator reads `GET /api/dustpan/v1/settings`
- **THEN** the answer shows `registry.pluginURLValiditySeconds` 300 and `registry.pluginURLClockSkewSeconds` 60.

#### Scenario: Instances share the key
- **WHEN** one instance of an installation issues a URL and another instance of the same installation serves the download
- **THEN** the download succeeds.

### Requirement: Rotate the plugin URL signing key

A site administrator SHALL be able to rotate the signing key through `POST /api/dustpan/v1/registry/plugin-url-keys/rotate`, and the server SHALL keep the previous key for 360 seconds unless the request ends issued URLs.

#### Scenario: Rotation keeps URLs in flight
- **WHEN** a site administrator rotates the key with no body field
- **THEN** a URL issued before the rotation still downloads for 360 seconds, and the list of keys shows the time the previous key stops.

#### Scenario: Rotation ends issued URLs
- **WHEN** a site administrator rotates the key with `"endIssuedURLs": true`
- **THEN** each URL issued before the rotation answers 403 at once, and the audit log names the old and the new key ID.

#### Scenario: Key bytes never returned
- **WHEN** a site administrator lists the keys
- **THEN** the answer holds key IDs and times and no key bytes.

### Requirement: Download with a signed plugin URL

When a client requests `GET /api/dustpan/v1/plugin-downloads/{token}/{file}`, the server SHALL verify the signature and the expiry before any store read, SHALL check again that the issuer holds `registry:read` on the namespace, SHALL refuse a revoked version, SHALL check the SHA-256 of the stored archive before the first byte, and SHALL audit each answer with the issuer, the grants and the issuance ID.

#### Scenario: Valid download
- **WHEN** the Pulumi CLI downloads with a valid URL and no `Authorization` header
- **THEN** the server streams the checked archive with `Cache-Control: no-store` and `X-Dustpan-Archive-SHA256`, and writes an audit entry with the issuer principal, the grants that give `registry:read`, the issuance ID and the platform.

#### Scenario: Grant revoked after issue
- **WHEN** the grant of the issuer is revoked after the issue and before the download
- **THEN** the server answers 404, sends no archive byte and writes a denied audit entry.

#### Scenario: Version revoked after issue
- **WHEN** the version is revoked after the issue and before the download
- **THEN** the server answers 409 with code `registry.version-revoked` and sends no archive byte.

#### Scenario: Corrupt stored archive
- **WHEN** the stored blob does not match its SHA-256
- **THEN** the server answers 403 with code `registry.archive-corrupt` and sends no archive byte.

#### Scenario: No secret in logs
- **WHEN** a download succeeds or any refusal happens
- **THEN** no log line, audit entry, metric label or error text of the server holds the token.

#### Scenario: Guard unchanged
- **WHEN** a request to any other route carries `Authorization: Basic ...`
- **THEN** the route guard refuses it as on main.

### Requirement: Install a private plugin with the OpenDustpan CLI

`opendustpan registry plugin install <namespace>/<name> <version>` SHALL download the archive with the access token, SHALL check its SHA-256 before it runs the Pulumi CLI, and SHALL run `pulumi plugin install resource <name> <version> --file <archive>` with an argument list.

#### Scenario: Install succeeds
- **WHEN** a developer runs `opendustpan registry plugin install acme/payments 1.0.0` with a token that holds `registry:read`
- **THEN** the command prints the plugin, the version, the platform and the SHA-256, runs the Pulumi CLI, deletes the temporary directory, and exits with the exit code of the Pulumi CLI.

#### Scenario: Checksum mismatch stops the install
- **WHEN** the downloaded bytes do not match `X-Dustpan-Archive-SHA256`, or the header is missing
- **THEN** the command does not run the Pulumi CLI and exits with code 1.

#### Scenario: Bad argument refused before a request
- **WHEN** an argument is outside its allowlist
- **THEN** the command sends no request and the server writes no audit entry.
