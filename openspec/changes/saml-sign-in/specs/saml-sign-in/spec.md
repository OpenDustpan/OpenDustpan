## ADDED Requirements

### Requirement: SAML provider settings

The server SHALL accept a sign-in provider in the mode `saml` only with an `https:` metadata URL or an uploaded metadata document, a subject rule, and no SHA-1 algorithm, and SHALL show the effective value of each SAML setting in the provider answer.

#### Scenario: Effective defaults
- **WHEN** an administrator creates a SAML provider with only a metadata URL
- **THEN** the provider answer shows `allowIdpStarted` false, the persistent `NameID` subject, a maximum assertion age of 300 seconds and a clock skew of 120 seconds.

#### Scenario: SHA-1 refused
- **WHEN** an administrator sends a field that names a SHA-1 signature or digest algorithm, which the settings do not have
- **THEN** the server gives 400 and stores no change.

#### Scenario: Client secret and client ID by mode
- **WHEN** an administrator creates a SAML provider with a client secret or a client ID, an OIDC provider with no client secret or no client ID, or a provider of an unknown mode
- **THEN** the server gives 400, seals no secret and stores no provider.

#### Scenario: Empty client ID or secret of a provider that is not SAML
- **WHEN** an administrator creates an `oidc` or `oauth` provider whose client ID or client secret is present but empty
- **THEN** the HTTP handler, the service and the store adapter each refuse it alone: the server gives 400, seals no secret and stores no provider.

### Requirement: Response checks as if the library failed

The server SHALL refuse a SAML response unless the whole document has exactly one assertion, each signature is a direct child of the response or of the assertion and verifies, has exactly one reference whose URI is the ID of its element, uses only the allowed transforms, the algorithms are SHA-256 or stronger, and the destination, recipient, audience, issuer, request ID and times match, also when the signature library accepts the response.

#### Scenario: Two assertions
- **WHEN** a response holds one signed and one unsigned assertion
- **THEN** the server gives 400 with the text "sign-in failed: start the sign-in again" and opens no session.

#### Scenario: Signature wrapping
- **WHEN** a response moves a copy of the signed element to another place in the document and changes the original
- **THEN** the server gives 400 and opens no session.

#### Scenario: Attacker certificate in the message
- **WHEN** the `KeyInfo` of a response holds the certificate of an attacker who signed the response
- **THEN** the server checks only the accepted certificates, gives 400 and opens no session.

#### Scenario: Two accepted certificates
- **WHEN** a provider has two accepted certificates and a response signed by either one has no `KeyInfo`
- **THEN** the server accepts the response.

#### Scenario: Two signatures
- **WHEN** a response has a signature on the response and one on the assertion, and one of them does not verify
- **THEN** the server gives 400 and opens no session. When both verify, it accepts the response.

#### Scenario: Unsigned request ID
- **WHEN** only the assertion is signed, it has no `InResponseTo`, and the unsigned response has the request ID of the browser
- **THEN** the server gives 400 and opens no session.

#### Scenario: Confirmation that is not bearer
- **WHEN** the assertion has a `holder-of-key` confirmation, or two confirmations
- **THEN** the server gives 400 and opens no session.

#### Scenario: Transform that is not on the list
- **WHEN** a signature names a transform or a canonicalization that is not on the list
- **THEN** the server gives 400 before it calls the library.

#### Scenario: State that does not match
- **WHEN** the `RelayState` is not the state in the cookie
- **THEN** the server gives 400 and opens no session.

#### Scenario: Fresh sign-in with an old authentication
- **WHEN** a fresh sign-in gets an assertion whose AuthnInstant is more than 60 seconds before the start of the request
- **THEN** the server gives 400 and changes no session.

#### Scenario: Standard ECDSA signature
- **WHEN** a response has an ECDSA-SHA256 signature by a P-256 key that another XML signature library made, with `r` and `s` as raw bytes
- **THEN** the server accepts it, and refuses a value with one byte more or less.

#### Scenario: Name in another namespace
- **WHEN** a response has the attribute `z:ID` before `ID`, or a `NameID` element of another namespace
- **THEN** the server gives 400 and opens no session.

#### Scenario: Unknown condition
- **WHEN** the signed assertion has a condition that is not an audience, `OneTimeUse` or `ProxyRestriction`
- **THEN** the server gives 400 and opens no session.

#### Scenario: Qualifier of another provider
- **WHEN** the `NameID` has a `NameQualifier` that is not the entity ID of the provider, or an `SPNameQualifier` that is not the entity ID of the server
- **THEN** the server gives 400 and opens no session.

#### Scenario: Library that accepts everything
- **WHEN** a test replaces the signature verifier with one that accepts every document and sends a response with a wrong audience
- **THEN** the adapter refuses the response.

### Requirement: XML limits

The server SHALL refuse a SAML response body above 256 KiB, a compressed value, a DTD, an entity, a depth above 64 and more than 20,000 XML tokens, before the signature check.

#### Scenario: Billion laughs
- **WHEN** a response holds a DTD with nested entities
- **THEN** the server gives 400, does not expand the entities, and opens no session.

#### Scenario: Depth 65
- **WHEN** a response has elements nested 65 deep
- **THEN** the server gives 400 and opens no session.

### Requirement: Assertion replay

The server SHALL accept each assertion ID once for each provider, SHALL keep a digest of it until 120 seconds after its `NotOnOrAfter`, and SHALL refuse an assertion with no `NotOnOrAfter` or with a `NotOnOrAfter` more than 1 hour and 120 seconds after receipt.

#### Scenario: Replayed response
- **WHEN** a browser posts a response whose assertion ID a sign-in used before
- **THEN** the server gives 400, opens no session, and writes one audit entry with the reason "sign-in value was used before".

#### Scenario: Clock ahead
- **WHEN** an identity provider whose clock is 120 seconds ahead issues an assertion that lives exactly 1 hour
- **THEN** the server accepts it, and refuses an assertion that ends one second later.

#### Scenario: Replay in the skew
- **WHEN** a browser posts the same response again in the last second of the skew
- **THEN** the server gives 400 and opens no session.

### Requirement: Same-origin callback

The server SHALL answer the identity provider's POST to the ACS route with a page that posts the same fields to the callback route of the server, and SHALL refuse a callback POST with no `Origin` or with an `Origin` that is not the origin of the public URL. The server SHALL take a SAML callback only as a `POST` with its fields in the body, and a callback of each other method only as a `GET`.

#### Scenario: Cross-origin callback
- **WHEN** a POST to the callback route has an `Origin` of another site
- **THEN** the server gives 403 with the text "a request with the session cookie comes from another site", reads no SAML field and does not clear the sign-in cookie.

#### Scenario: Wrong method
- **WHEN** a `GET` with a `SAMLResponse` in the query comes to the callback of a SAML provider, or a `POST` comes to the callback of an OIDC provider
- **THEN** the server gives 405 and reads no cookie.

#### Scenario: Callback with no origin
- **WHEN** a POST to the callback route has no `Origin`, or has the `Origin` `null`
- **THEN** the server gives 403 and reads no SAML field.

#### Scenario: No JavaScript
- **WHEN** the browser runs no script on the ACS page
- **THEN** the page shows a "Continue" button that posts the fields.

#### Scenario: Callback reached without the ACS page
- **WHEN** a same-site POST reaches the callback route directly, with a response that fails a check of the adapter
- **THEN** the server gives 400 and opens no session, as for a response that came through the ACS page.

### Requirement: ACS re-post page

The server SHALL answer the ACS route only for `POST` with a body of at most 256 KiB, SHALL render the page with `html/template` with every field value escaped, and SHALL put only the form, the two hidden fields and a visible "Continue" button in the page, with no external resource.

#### Scenario: Hostile RelayState
- **WHEN** the identity provider posts a `RelayState` that holds a double quote, `</script>` and a `javascript:` URL
- **THEN** the page holds the value only as escaped text in the value of a hidden input, and no new element, attribute, script or link comes from it.

#### Scenario: Hostile SAMLResponse
- **WHEN** the identity provider posts a `SAMLResponse` that holds a double quote, `</script>` and a `javascript:` URL
- **THEN** the page holds the value only as escaped text in the value of a hidden input, and no new element, attribute, script or link comes from it.

#### Scenario: GET to the ACS route
- **WHEN** a browser sends `GET` to the ACS route
- **THEN** the server gives 405 and renders no page.

#### Scenario: Body above the limit
- **WHEN** the ACS route gets a body of 256 KiB plus 1 byte
- **THEN** the server gives 400 and renders no page.

### Requirement: IdP-started SAML off by default

The server SHALL refuse an unsolicited SAML response unless `allowIdpStarted` is on for the provider, and when it is on SHALL require a one-time assertion ID, an assertion age of at most 300 seconds, and the audience and recipient checks, SHALL never mark that sign-in as fresh, SHALL send the browser to `/` only, and SHALL keep the session of a browser that has a valid one.

#### Scenario: Unsolicited response with the setting off
- **WHEN** a response with no `InResponseTo` arrives for a provider with `allowIdpStarted` false
- **THEN** the server gives 400 and writes one audit entry with the reason `sign-in.unsolicited` (NEW).

#### Scenario: Late answer to a sign-in
- **WHEN** a response with an `InResponseTo` arrives and the browser has no sign-in request any more, with the setting on or off
- **THEN** the server gives 400 and writes one audit entry with the reason "callback does not match the sign-in request", and not `sign-in.unsolicited`.

#### Scenario: No RelayState
- **WHEN** an unsolicited response has no `RelayState` and the setting is on
- **THEN** the server handles it as one with a `RelayState`. With a pending request, a response with no `RelayState` gets 400.

#### Scenario: Session that cannot be read
- **WHEN** an unsolicited assertion passes each check, and the read of the current session fails
- **THEN** the server refuses the sign-in and replaces no session.

#### Scenario: Cookie that is not valid
- **WHEN** a response with no `InResponseTo` comes with a sign-in request cookie that is not valid, and the setting is on
- **THEN** the server gives 400 and opens no session.

#### Scenario: Browser with a session
- **WHEN** an unsolicited assertion passes each check, and the browser has a valid session
- **THEN** the server keeps that session, uses up the assertion ID, writes one audit entry with the reason `sign-in.session-kept` (NEW), and sends the browser to `/`.

#### Scenario: RelayState of an unsolicited response
- **WHEN** an unsolicited response has a `RelayState` with an address
- **THEN** the server sends the browser to `/`.

#### Scenario: Old unsolicited response
- **WHEN** an unsolicited assertion is 301 seconds old and the setting is on
- **THEN** the server gives 400 and opens no session.

### Requirement: No encrypted assertions

The server SHALL refuse each `EncryptedAssertion` before any decryption, with a code whose text says how to switch the encryption off at the identity provider.

#### Scenario: Encrypted assertion
- **WHEN** a response holds an `EncryptedAssertion`, also one with a `CipherValue` of 1 byte or with CBC content encryption
- **THEN** the server gives 400, decrypts nothing, does not panic, and writes one audit entry with the reason `sign-in.encrypted-off` (NEW).

### Requirement: Pending signing certificates

The server SHALL store each certificate that it reads from a metadata URL as pending, also the first one, SHALL raise one alert for it, and SHALL not verify a response with it until a site administrator accepts it with a fresh authentication and a reason. An upload of the metadata SHALL be the acceptance of its certificates.

#### Scenario: Response signed by a pending certificate
- **WHEN** a response is signed only by a pending certificate
- **THEN** the server gives 400 and writes one audit entry with the reason `sign-in.certificate-pending` (NEW).

#### Scenario: Certificate that comes back
- **WHEN** a fetched certificate was accepted and then removed, and the next fetch finds it again
- **THEN** it is pending and a second alert is sent.

#### Scenario: Provider with no accepted certificate
- **WHEN** an administrator creates a provider with a metadata URL and accepts no certificate
- **THEN** the start route gives 400 with one audit entry, the callback opens no session, and the provider answer says why and shows the fingerprints.

#### Scenario: Create with an upload
- **WHEN** an administrator creates a provider with a metadata document in the body
- **THEN** its certificates are accepted, and a person can sign in.

#### Scenario: Alert that cannot be stored
- **WHEN** a fetch finds a new certificate and the store cannot write the notification
- **THEN** the server stores no pending certificate, and the next fetch tries again.

### Requirement: Removal of a signing certificate

The server SHALL let a site administrator remove an accepted or a pending certificate with a fresh authentication and a reason, SHALL remove each other certificate of the provider with the same public key, SHALL stop to accept them at once on each server, and SHALL end the sessions of the provider in the same step when the administrator asks for it. An upload SHALL replace the accepted certificates only after the administrator named each certificate that it removes.

#### Scenario: Stolen key
- **WHEN** an administrator removes the only accepted certificate with `endSessions` true
- **THEN** each session of the provider ends, the audit log has the reason, and the answer gives the number of persons, says that the provider refuses each sign-in, and says that access tokens, passkeys, grants and providers that those sessions made stay.

#### Scenario: Second certificate with the same key
- **WHEN** an administrator removes one of two accepted certificates that have the same public key
- **THEN** both are removed, and the answer lists both.

#### Scenario: Renewal with the same key
- **WHEN** an upload has a new certificate for the key of the accepted one, and names the old one in `removes`
- **THEN** the new certificate is accepted, the old one is gone, and the key does not count as removed.

#### Scenario: Upload of a removed key
- **WHEN** an upload has a certificate with a key that an administrator removed, and does not name it in `acceptRemovedKeys`
- **THEN** the server gives 409 with the fingerprint and changes nothing.

#### Scenario: Two signatures by two certificates
- **WHEN** a response has two signatures by two certificates, and an administrator removes one of the two before the session is made
- **THEN** no session is made.

#### Scenario: Last sign-in path
- **WHEN** the password sign-in is off, no other provider is a sign-in path, and an administrator removes the last accepted certificate
- **THEN** the server gives 409, names the step to switch the password sign-in on first, and changes nothing.

#### Scenario: Maintenance mode
- **WHEN** the installation is in maintenance mode and an administrator removes a certificate
- **THEN** the server refuses it and names the disable of the provider.

#### Scenario: Theft in maintenance mode with SAML as the only path
- **WHEN** the installation is in maintenance mode, SAML is the only sign-in path, and the operator starts the server with the static value `true` of the password sign-in
- **THEN** the disable of the SAML provider succeeds in maintenance mode and ends its sessions, and a restore applies the disable again.

#### Scenario: Two servers
- **WHEN** an administrator removes a certificate at one server, and a response that it signed comes to another server
- **THEN** the other server gives 400 and opens no session.

#### Scenario: Removal during a sign-in
- **WHEN** an administrator removes a certificate with `endSessions` true while a sign-in with it is at the check of the response
- **THEN** no session of that sign-in stays.

#### Scenario: Upload that removes certificates
- **WHEN** an upload has not all of the accepted certificates and does not name the missing ones
- **THEN** the server gives 409 with their fingerprints and changes nothing.

#### Scenario: Upload with no word on the sessions
- **WHEN** an upload names each certificate that it removes and has no `endSessions`
- **THEN** the server gives 400 and changes nothing.

#### Scenario: Removed certificate in the metadata
- **WHEN** a fetch finds a certificate that an administrator removed
- **THEN** it is pending, and the alert says that its key was removed before.

#### Scenario: New certificate for a removed key
- **WHEN** a fetch finds a new certificate with the public key of a removed certificate
- **THEN** it is pending, and the alert says that its key was removed before.

#### Scenario: Pending certificate that is gone
- **WHEN** a fetched document does not have a pending certificate any more
- **THEN** the server deletes that pending certificate.

#### Scenario: Restore without the access tables
- **WHEN** an operator restores an old backup without `server:restore-access`
- **THEN** the live certificates stay.

#### Scenario: Restore with the access tables
- **WHEN** a restore replaces the access tables
- **THEN** each SAML certificate is pending, and an alert asks a person to accept it.

### Requirement: Alert for each change of the trust

When an administrator accepts or removes a certificate, uploads metadata, or changes the metadata URL or `allowIdpStarted`, the server SHALL send one notification to the site administrators in the transaction of the change. The server SHALL send one notification 30 days before the last accepted certificate ends.

#### Scenario: Accept
- **WHEN** an administrator accepts a pending certificate
- **THEN** the site administrators get one notification with the administrator, the provider and the fingerprint.

#### Scenario: Notification that cannot be stored
- **WHEN** the store cannot write the notification of a change
- **THEN** the change is not applied.

#### Scenario: Certificate that ends soon
- **WHEN** the last accepted certificate ends in 29 days
- **THEN** the site administrators get one notification, and no second one the next day.

### Requirement: Limit of the work at once

The server SHALL do the XML and signature work of at most as many SAML callbacks at once as it has CPUs, and SHALL answer another callback with 503 after a wait of 3 seconds.

#### Scenario: All places are taken
- **WHEN** a callback waits 3 seconds for a place
- **THEN** the server gives 503 and opens no session.

### Requirement: Sign-in path of a SAML provider

The server SHALL count a SAML provider as a sign-in path only when the provider is enabled and has an accepted certificate inside its validity time. The start of the server and the check of a restore SHALL count each enabled provider, and SHALL give a warning when no other path is there.

#### Scenario: Password sign-in off with no accepted certificate
- **WHEN** the only enabled provider is a SAML provider with pending certificates, and an administrator switches the password sign-in off
- **THEN** the server gives 409 and the password sign-in stays on.

#### Scenario: Start with an ended certificate
- **WHEN** the static configuration holds the password sign-in off, and the only provider is a SAML provider whose certificate ended
- **THEN** the server starts, writes a WARN line and an audit entry that name `opendustpan host create-temp-admin` as the next step, and serves the state API.

#### Scenario: Restore of a backup with an ended certificate
- **WHEN** a restore replaces the access tables, the password sign-in is off, and the backup has only an ended certificate
- **THEN** the restore succeeds, and its result says that no sign-in path is left and names the break-glass accounts.

### Requirement: Values that a fetch cannot change

The server SHALL keep the stored entity ID and the stored sign-in URL of the identity provider when fetched metadata has other values, and SHALL raise an alert. The server SHALL refuse a change of the entity ID and of the subject rule of a provider.

#### Scenario: Fetched sign-in URL
- **WHEN** the metadata URL answers a document with another sign-in URL
- **THEN** the server keeps the stored URL, writes an audit entry and raises one alert.

#### Scenario: Another entity ID
- **WHEN** an administrator uploads metadata with another entity ID
- **THEN** the server gives 409 and changes nothing.

#### Scenario: Another subject rule
- **WHEN** an administrator changes the subject from the `NameID` to an attribute
- **THEN** the server gives 409 and changes nothing.

### Requirement: Entity ID of the server

The server SHALL store its own entity ID for each SAML provider when it creates the provider, SHALL show it in the provider answer, and SHALL not change it when the public URL of the installation changes.

#### Scenario: Public URL changed
- **WHEN** an operator changes the public URL of the installation
- **THEN** the provider answer shows the same entity ID as before, and says that the two differ.

### Requirement: SAML subject

The server SHALL take the subject from a persistent `NameID` or from the attribute that the provider names, and SHALL refuse a transient, email or unspecified `NameID` as a subject.

#### Scenario: Attribute with two values
- **WHEN** the subject is an attribute and the assertion has it two times or with two values
- **THEN** the server gives 400 and opens no session.

#### Scenario: Transient NameID
- **WHEN** the signed assertion has a transient `NameID` and the provider uses the `NameID`
- **THEN** the server gives 400 and opens no session.

### Requirement: ACS page headers

The server SHALL send the ACS page with `Content-Security-Policy` `default-src 'none'` and `form-action 'self'`, a script only by its `sha256` hash and never `'unsafe-inline'`, `Cache-Control: no-store` and `Referrer-Policy: same-origin`.

#### Scenario: Headers of the page
- **WHEN** the ACS route answers a valid form
- **THEN** the answer has a `Content-Security-Policy` with `default-src 'none'`, `form-action 'self'` and no `'unsafe-inline'`, `Cache-Control: no-store` and `Referrer-Policy: same-origin`.
