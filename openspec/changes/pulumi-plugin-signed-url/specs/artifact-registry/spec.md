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
- **THEN** the answer has no entry for it, the continuation token does not tell that it was left out, and the server writes one denied audit entry through the denial limiter.

#### Scenario: Each listed URL is audited
- **WHEN** a list answers two entries
- **THEN** the audit log holds one entry for the issue of each URL, and a list whose entry cannot be written answers no URL.

#### Scenario: Bad list request
- **WHEN** `name` is missing or outside its allowlist, or `limit` is outside 1 to 499
- **THEN** the server answers 400 with code `registry.invalid`.

### Requirement: Signed plugin URL

The server SHALL sign each plugin download URL with the purpose key of the session key ring, over a length-prefixed message of the prefix `pu1`, the namespace ID, the plugin, the version, the expiry, the principal ID, the subject, the kind and the administrator flag of the issuer and the issuance ID, to which the ring adds the purpose label and the key ID. The server SHALL put the signature in a path segment, and SHALL accept it for at most 360 seconds.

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

### Requirement: Plugin URL key from the session key ring

The server SHALL sign each plugin download URL with a key that HKDF-SHA256 derives from the version of the session key ring that seals now, with the label `opendustpan plugin-download-url v1`. The token SHALL name that version. The verifier SHALL accept a version that the ring holds and has not retired.

#### Scenario: New version keeps issued URLs
- **WHEN** the session key ring adds a version after a URL is issued
- **THEN** the URL still downloads until it expires.

#### Scenario: Retired version ends issued URLs
- **WHEN** the version that signed a URL is retired
- **THEN** the URL answers 403 with code `registry.signature-invalid` on each instance within 1 minute.

#### Scenario: A URL token is not a session cookie
- **WHEN** a client sends a URL token as the session cookie
- **THEN** the server authenticates no session.

#### Scenario: A session cookie is not a URL token
- **WHEN** a client sends a session cookie value as the token of a download
- **THEN** the download route answers 403 with code `registry.signature-invalid`.

#### Scenario: Another purpose refused
- **WHEN** a token carries a MAC made with the key of another purpose of the same version
- **THEN** the download route answers 403 with code `registry.signature-invalid`.

### Requirement: Plugin URL bound to one principal

The server SHALL bind each plugin download URL to the ID of the principal record of its issuer. At the download it SHALL read the record by that ID, refuse a record that is gone or disabled, and authorize the current record. It SHALL issue no URL to a caller with no principal record, except a bootstrap administrator, and none to a job token. The URL of a bootstrap administrator names no ID, and the server SHALL refuse it when a record has the subject.

#### Scenario: Principal made again after issue
- **WHEN** an administrator deletes the issuer principal after the issue, makes a new principal with the same subject, and grants it `registry:read`
- **THEN** the download with the old URL answers 404 with code `registry.not-found`, sends no archive byte and writes a denied audit entry that names the issuer and the issuance ID, and a URL of the new principal downloads.

#### Scenario: Principal renamed after issue
- **WHEN** the record of the issuer gets another subject after the issue
- **THEN** the download authorizes the current subject and kind of the record with the ID of the URL.

#### Scenario: Temporary administrator ended after issue
- **WHEN** the issuer is a temporary administrator whose end passed after the issue, and the expiry sweep did not run
- **THEN** the download answers 404 with code `registry.not-found`, sends no archive byte and writes a denied audit entry.

#### Scenario: Caller with no principal record
- **WHEN** a caller that is not a bootstrap administrator has no principal record, or the caller is a job token
- **THEN** the lookup answers 404 and the list answers no entry, and each gives out no URL and writes a denied audit entry.

#### Scenario: URL with no principal ID
- **WHEN** a client sends a token whose payload has no field for the principal ID
- **THEN** the download route answers 403 with code `registry.signature-invalid`.

#### Scenario: Principal cannot be read
- **WHEN** the server cannot read the principal record at the lookup or at the download
- **THEN** the server gives out no URL and no archive byte, and writes a failure audit entry.

### Requirement: Download with a signed plugin URL

When a client requests `GET /api/dustpan/v1/plugin-downloads/{token}/{file}`, the server SHALL verify the signature and the expiry before any store read. It SHALL check again that the issuer holds `registry:read` on the namespace and that the version is not revoked, and check the SHA-256 of the stored archive before the first byte. It SHALL audit each answer, with the issuer, the issuance ID and the session key version when the URL verifies.

#### Scenario: Valid download
- **WHEN** the Pulumi CLI downloads with a valid URL and no `Authorization` header
- **THEN** the server streams the checked archive with `Cache-Control: no-store` and `X-Dustpan-Archive-SHA256`, and writes an audit entry with the issuer principal, the grants that give `registry:read`, the issuance ID, the session key version ID and the platform.

#### Scenario: Grants cannot be read
- **WHEN** the server cannot read the grants of the issuer at the issue or at the download
- **THEN** the server gives out no URL and no archive byte, and writes a failure audit entry.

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
- **THEN** the command prints the plugin, the version, the platform and the SHA-256, prints the full path of the Pulumi CLI, runs it, deletes the temporary directory, and exits with the exit code of the Pulumi CLI.

#### Scenario: Checksum mismatch stops the install
- **WHEN** the downloaded bytes do not match `X-Dustpan-Archive-SHA256`, or the header is missing
- **THEN** the command does not run the Pulumi CLI and exits with code 1.

#### Scenario: Pulumi CLI of the current directory refused
- **WHEN** `--pulumi` has no path separator and `PATH` finds the program at a relative path or in the current directory
- **THEN** the command sends no request, runs no program and exits with code 1.

#### Scenario: Pulumi CLI gets a fixed list of variables
- **WHEN** the command starts the Pulumi CLI
- **THEN** its environment holds only variables of the list on the docs page, and no proxy variable is among them.

#### Scenario: Token in a variable of the list refused
- **WHEN** a variable of the list, for example `PULUMI_HOME`, has a value that holds an access token of the command
- **THEN** the command names the variable without its value, sends no request and exits with code 1.

#### Scenario: Cancel deletes the archive
- **WHEN** a developer interrupts the command while the Pulumi CLI runs
- **THEN** the command interrupts the Pulumi CLI, waits at most 10 seconds and deletes the archive.

#### Scenario: Bad argument refused before a request
- **WHEN** an argument is outside its allowlist
- **THEN** the command sends no request and the server writes no audit entry.
