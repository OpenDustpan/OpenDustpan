## Context

The sign-in service (`internal/signinsvc`) runs one order for OIDC, plain OAuth, CAS, LDAP and passkeys. The port `session.RedirectMethod` (`pkg/session/method.go:275`) already has the SAML fields: the field Fresh of `session.BeginInput` means ForceAuthn (`:207`), the field RequestID of `session.PendingRedirect` keeps the request ID (`:228`), and the field SAMLResponse of `session.Callback` holds the response (`:266-268`). The conformance suite names 23 SAML cases and marks them unwritten (`pkg/session/sessiontest/method_redirect.go:86-87`, `:95-118`). No adapter exists, and `pkg/session/providerconfig.go:179-183` refuses the mode `saml`.

This change adds the adapter `internal/samlauth`, its storage, its routes, its tests and the differential test.

## Owner decisions that apply

- **Owner decision, 24 Nov 2026: keep SAML, with heavy testing and fuzzing.** This is the reason for the size of the test part of this change: four fuzz targets, the attack corpus, one regression test for each known advisory, a hostile table for each layer, and the differential test against independent validators.
- **Owner decision, 24 Nov 2026: the extra validators, with all their additional dependencies, run in CI only; none of them go in the repository's go.mod.** The validators run in pinned container images and one nested Go module (`test/samldiff/crewjam/go.mod`). The root `go.mod` gets the three modules of ADR 285 and their two indirect modules only.
- **ADR 285 (owner, 31 Oct 2026)** approved `github.com/russellhaering/gosaml2`, `github.com/russellhaering/goxmldsig` and `github.com/beevik/etree`.
- **ADR 321 decision 21 (owner, ADR 285):** "The checks of decision 14 hold as if the library failed."
- **ADR 332 (owner, 2026-11-07)** decisions 1, 3, 4 and 5 for IdP-started SAML.
- **ADR 297, owner decision (b):** "The sign-in request cookie is `__Host-dustpan_signin` with `SameSite=Lax`."
- **ADR 250 (owner):** defense in depth.

## Contract

| Route | Auth | Body or query | Answer | Errors |
|---|---|---|---|---|
| `GET /api/server/sign-in/{provider}/saml/metadata` (NEW) | public | none | 200 `application/samlmetadata+xml`: entity ID, ACS URL and the signing want | 404 `sign-in provider not found` |
| `GET /api/server/sign-in/{provider}` (exists) | public | `return` | 302 to the identity provider with `SAMLRequest`, `RelayState` (HTTP-Redirect); sets `__Host-dustpan_signin` | 400 `sign-in failed: start the sign-in again` and an audit entry when the provider has no accepted certificate; 404 |
| `POST /api/server/sign-in/{provider}/saml/acs` (NEW) | public | form: `SAMLResponse`, `RelayState`; body at most 256 KiB | 200 `text/html`: a page that posts the two fields to the callback route of the same origin; `Content-Security-Policy` with the hash of its one script; a "Continue" button | 400 `sign-in failed: start the sign-in again` (body too large, not a form, no `SAMLResponse`, a field repeated). `RelayState` can be absent: the page then has an empty hidden input |
| `POST /api/server/sign-in/{provider}/callback` (NEW method on the path of `internal/api/server/signin.go:47`) | public; the header `Origin` must be there and must equal the origin of the public URL | form: `SAMLResponse`, `RelayState`; body at most 256 KiB | 303 to the `return` path of the sign-in request, sets the session cookie | 400 `sign-in failed: start the sign-in again`; 403 `a request with the session cookie comes from another site` (the text of `sessionauth.ErrOtherSite`); 405 for a provider that is not SAML. The `GET` of the route gives 405 for a SAML provider |
| `POST /api/server/sign-in-providers` (exists) | site administrator, fresh | `{"id","mode":"saml","saml":{...}}`, with `saml.metadataUrl`, or `saml.metadata` and `reason` | 201 provider with the effective `saml` settings | 400 names the field; 403; 502 the metadata URL does not answer |
| `PATCH /api/server/sign-in-providers/{id}` (exists) | site administrator, fresh | `{"version":1,"saml":{...}}` | 200 | 400; 403; 409 another entity ID, another `subject`, or an old `version` |
| `POST /api/server/sign-in-providers/{id}/saml/metadata` (NEW) | site administrator, fresh | `{"metadata":"...","reason":"...","removes":["<fingerprint>"],"endSessions":true,"acceptRemovedKeys":["<fingerprint>"]}`; `endSessions` is required when `removes` is not empty; `acceptRemovedKeys` is optional; body at most 2 MiB, document at most 1 MiB | 200 with the answer of a removal: the certificates of the upload replace the accepted set, and the SSO URL of the upload applies | 400 metadata not valid or no reason; 403; 409 another entity ID; 409 `sign-in.certificates-removed` (NEW) with the list `removes` when the upload removes accepted certificates and `removes` of the body is not exactly that list; 409 `sign-in.key-removed` (NEW) (decision 7); 409 `local-user.no-sign-in-path`; 503 `maintenance.in-maintenance` in maintenance mode when it removes a certificate |
| `GET /api/server/sign-in-providers/{id}/saml/certificates` (NEW) | site administrator | none | 200 `{"accepted":[...],"pending":[...],"entityId":"...","ssoUrl":"..."}`, each certificate with `fingerprint` (SHA-256), `notAfter`, `seenAt` | 403, 404 |
| `POST /api/server/sign-in-providers/{id}/saml/certificates/{fingerprint}/remove` (NEW) | site administrator, fresh | `{"reason":"...","endSessions":true}`; `endSessions` is required | 200 `{"removed":["<fingerprint>"],"endedFor":3,"signInBlocked":true,"kept":"..."}`. `endedFor` is the number of persons whose sessions end. `kept` is the text of decision 7 on what stays | 400 no reason or no `endSessions`; 403; 404 no such certificate; 409 `local-user.no-sign-in-path`; 503 `maintenance.in-maintenance` in maintenance mode (decision 20) |
| `POST /api/server/sign-in-providers/{id}/saml/certificates/{fingerprint}/accept` (NEW) | site administrator, fresh | `{"reason":"...","acceptRemovedKeys":["<fingerprint>"]}`; `acceptRemovedKeys` is optional | 200 | 400 no reason; 403; 404 no pending certificate; 409 `sign-in.certificate-limit` (NEW) when 10 certificates are accepted; 409 `sign-in.key-removed` (NEW) |

The NEW `saml` object:

| Field | Type | Default | Rule |
|---|---|---|---|
| `metadataUrl` | string | none | `https:` only; fetched through the egress client. A create needs exactly one of `metadataUrl` and `metadata`. |
| `metadata` | string | none | write-only, on create: the metadata document, at most 1 MiB. Its certificates are accepted. |
| `entityId` | string | from the metadata | read-only: the entity ID of the identity provider. It never changes for the provider |
| `ssoUrl` | string | from the metadata | read-only: the HTTP-Redirect sign-in address, `https:` only |
| `spEntityId` | string | the URL of the metadata route at the time of the create | read-only: the entity ID of the server, which never changes for the provider |
| `metadataState` | object | none | read-only: `fetchedAt` (integer milliseconds since the Unix epoch, absent before the first fetch), `error` of the last fetch, and `blocked`, the reason why each sign-in is refused now |
| `subject` | `{"source":"nameid"}` or `{"source":"attribute","name":"..."}` | `nameid` | `nameid` needs the persistent format. Set at the create only: a change is a 409 |
| `nameIDFormat` | string | `urn:oasis:names:tc:SAML:2.0:nameid-format:persistent` | read-only |
| `allowIdpStarted` | bool | `false` | owner, ADR 332 d3. The API description states the risk of decision 8 |
| `maxAssertionAge` | int (seconds) | `300` | read-only; ADR 332 d4 |
| `clockSkew` | int (seconds) | `120` | read-only; ADR 321 d14 |
| `signatureAlgorithms`, `digestAlgorithms` | list | the allowlist below | read-only |

Each management route needs the action `server:manage-sign-in`. The read of the certificates needs `server:read-tokens`, as the read of a provider does. `autoCreate` is true by default, as for each mode of main except `oauth`.

Tables, in both dialects (SQLite types, with the PostgreSQL type when it differs):

| Table | Columns | Keys |
|---|---|---|
| `sign_in_providers` (exists) | NEW, each `NOT NULL DEFAULT ''`: `saml_metadata_url`, `saml_entity_id`, `saml_sso_url`, `saml_sp_entity_id`, `saml_subject_source`, `saml_subject_attribute`, `saml_fetch_error`. NEW: `saml_allow_idp_started INTEGER` (`BOOLEAN`) `NOT NULL DEFAULT 0`, `saml_fetched_at_ms INTEGER` (`BIGINT`) `NOT NULL DEFAULT 0` | as today; `saml` joins the CHECK of `mode` |
| `sign_in_provider_certificates` (NEW) | `provider_id TEXT`, `fingerprint TEXT` (SHA-256 of the DER bytes), `key_digest TEXT` (SHA-256 of the SubjectPublicKeyInfo), `state TEXT` (`accepted`, `pending`), `certificate BLOB` (`BYTEA`), `not_after_ms INTEGER` (`BIGINT`), `seen_at_ms INTEGER` (`BIGINT`), `accepted_by TEXT`, `accepted_at_ms INTEGER` (`BIGINT`), all `NOT NULL` | primary key (`provider_id`, `fingerprint`); foreign key to the provider with `ON DELETE CASCADE` |
| `sign_in_provider_removed_keys` (NEW) | `provider_id TEXT`, `key_digest TEXT`, `removed_at_ms INTEGER` (`BIGINT`), all `NOT NULL` | primary key (`provider_id`, `key_digest`); the same foreign key; the newest 100 rows of a provider stay |

Go signatures (NEW, in `pkg/session` unless another package is named):

```go
// SAMLCertificate is one certificate of a provider.
type SAMLCertificate struct {
	NotAfter, SeenAt, AcceptedAt time.Time
	Fingerprint, KeyDigest       string // SHA-256, in lowercase hexadecimal
	AcceptedBy                   string
	DER                          []byte
	Accepted                     bool
}

// CertificateAccept accepts one pending certificate.
type CertificateAccept struct {
	At                time.Time
	ProviderID        string
	Fingerprint       string
	AcceptedBy        string
	AcceptRemovedKeys []string // the fingerprints that the caller named
}

// CertificateRemove removes the key of one certificate.
type CertificateRemove struct {
	At          time.Time
	ProviderID  string
	Fingerprint string
	EndSessions bool
}

// CertificateReplace is one upload.
type CertificateReplace struct {
	At                time.Time
	ProviderID        string
	SSOURL            string
	AcceptedBy        string
	Certificates      []SAMLCertificate
	Removes           []string
	AcceptRemovedKeys []string
	EndSessions       bool
}

// CertificateRemoved is what a removal did.
type CertificateRemoved struct {
	Removed       []string // fingerprints
	EndedFor      int64    // persons
	SignInBlocked bool
}

// MetadataFetch is the result of one read of the metadata URL.
type MetadataFetch struct {
	At            time.Time
	ProviderID    string
	Err           string // empty for a good read
	Certificates  []SAMLCertificate
	Entries       []audit.Entry
	Notifications []notify.Notification
}

type SAMLCertificateReader interface {
	// AcceptedCertificates returns the accepted certificates of a provider, at most 10.
	AcceptedCertificates(ctx context.Context, providerID string) ([]SAMLCertificate, error)
	// PendingCertificates returns the pending certificates of a provider, at most 10.
	PendingCertificates(ctx context.Context, providerID string) ([]SAMLCertificate, error)
}

type SAMLCertificateStore interface {
	SAMLCertificateReader
	// AcceptCertificate returns ErrCertificateNotFound, ErrCertificateLimit,
	// ErrCertificateExpired or ErrKeyRemoved.
	AcceptCertificate(ctx context.Context, c CertificateAccept, e audit.Entry, n notify.Notification) error
	// RemoveCertificate and ReplaceCertificates apply guard in the
	// transaction, after the write. A nil guard applies the strictest rule.
	// RemoveCertificate returns ErrCertificateNotFound,
	// localuser.ErrNoSignInPath or the error of the maintenance mode.
	RemoveCertificate(ctx context.Context, c CertificateRemove, e audit.Entry, n notify.Notification, guard setting.Guard) (CertificateRemoved, error)
	// ReplaceCertificates returns also ErrCertificatesRemoved, with the list.
	ReplaceCertificates(ctx context.Context, c CertificateReplace, e audit.Entry, n notify.Notification, guard setting.Guard) (CertificateRemoved, error)
	// RecordFetch writes the pending certificates, the audit entries and the
	// notifications of one read of the metadata URL, all or none.
	RecordFetch(ctx context.Context, f MetadataFetch) error
}

// The change of the metadata URL and of allowIdpStarted uses the existing
// UpdateProviderConfig of ProviderConfigStore, which gets the NEW parameter
// n []notify.Notification and writes them in its transaction. It also gets
// certs []SAMLCertificate, the pending certificates of a new metadata URL.
// CreateProviderConfig gets the same two parameters. Each method writes all
// in one transaction. For another mode, both are empty.

// SAMLSubject says where the subject comes from.
type SAMLSubject struct {
	Source    string
	Attribute string
}

// in internal/sessionauth: the session of the cookie with no check of the
// CSRF header. It returns the NEW
// ErrNoSession when the browser has none.
func (c *Checker) Current(r *http.Request) (session.Session, error)

// in internal/samlauth
type Config struct {
	Certificates    session.SAMLCertificateReader
	Assertions      *samlreplay.Assertions
	Now             func() time.Time
	ProviderID      string
	EntityID        string
	SSOURL          string
	SPEntityID      string
	ACSURL          string
	Subject         session.SAMLSubject
	AllowIdPStarted bool
}

func New(cfg Config) (*Method, error)
func ParseMetadata(raw []byte, now time.Time) (Metadata, error)
func RenderACSPage(w io.Writer, action, response, relayState string) error
```

No field takes a SHA-1 algorithm. A field the API does not know is a 400.

## Decisions

1. **SP-started first (ADR 332 d1).** The start route makes an `AuthnRequest` with an `ID` of 128 random bits, keeps the ID in the sealed sign-in request, and sends it with HTTP-Redirect (ADR 321 d13). A fresh request sets ForceAuthn="true" (ADR 321 d22).
   - The sealed sign-in request has no place for these two values today. `session.Begin` and `session.Request` get the NEW fields `RequestID` and `Fresh`, and the sealed form holds both. `startSignIn` sets them for SAML, and `parseCallback` copies them into `session.PendingRedirect`. Today it sets `RequestID` to an empty text, and it reads `Fresh` from `HasMaxAge`, which only OIDC sets.
   - `Finish` refuses a pending request with an empty `RequestID` with `session.ErrRequestBinding`. So a lost ID never compares equal to an absent `InResponseTo`.
   - `session.Request` also gets the NEW field `Method`, the kind of the method. SAML has no nonce and no PKCE verifier, and `Request.Validate` needs both today. For SAML, `Validate` requires `RequestID` and refuses a nonce and a verifier. For each other kind, it keeps its rules and refuses a `RequestID`. An unknown kind is refused.
   - The `AuthnRequest` is not signed. Metadata with `WantAuthnRequestsSigned="true"` is refused at the create and at an upload, with a text that says to switch it off. `NameIDPolicy` asks for the persistent format when the subject is the `NameID`. With an attribute as the subject, the request has no `NameIDPolicy`.
   - `RelayState` holds the state of the sign-in request. With a pending request, the callback refuses a `RelayState` that is absent or is not the state in the cookie, with `session.ErrRequestBinding`. With no pending request, `RelayState` can be absent, because the HTTP-POST binding does not require it. The server never uses `RelayState` as an address.
2. **The cross-site POST and the `Lax` cookie.** The identity provider posts the response from its own origin. A browser does not send a `SameSite=Lax` cookie with a cross-site POST, so the sealed sign-in request (`internal/api/server/signin.go:400`) is not there. ADR 297 owner decision (b) keeps `Lax`. The ACS route therefore does only the shape checks (size, form, one value for each field) and answers a page that posts the same two fields to the callback route of the server. That POST is same-site, so the cookie goes with it. The callback route checks the origin of the request with the origin check of `internal/sessionauth/sessionauth.go` before it reads the body, answers 403 and records the refusal with `recordOtherSiteSignIn` (`internal/api/server/signin.go:798`) when it fails, and then runs the full checks. `sameSite` accepts a request with no `Origin` when it has Fetch Metadata. The callback `POST` is stricter: it needs an `Origin` that equals the origin of the public URL, and an absent `Origin` or `null` is refused. The other allowed console origins do not count, because the page comes from the public URL only. The check runs before `finishSignIn` clears the sign-in cookie, and a 403 sets no cookie, so another site cannot cancel a sign-in. A browser sends `Origin` with each `POST`. Nothing in the ACS route reads the XML. The re-post page has these rules (the lead accepted the page with them, 2026-11-24):
   - The ACS page makes a cross-site POST same-origin. So the check of `Origin` does not prove that the person started the sign-in. The binding to the sign-in request does: the state, the request ID and the sealed cookie. With IdP-started sign-in on, that binding is not there (decision 8).
   - The ACS route accepts `POST` only. Another method gets 405. It reads at most 256 KiB of body, the same limit as the callback; a larger body gets 400 and no page.
   - The page is rendered with `html/template` only. `SAMLResponse` and `RelayState` are hidden inputs. The template escapes every field value in its attribute context; no value is put in a script, a URL attribute or a style.
   - The page holds the form, the two hidden inputs and a visible submit button labeled "Continue", and nothing else: no other text, no image, no style sheet, no font and no other external resource.
   - The answer has `Content-Security-Policy: default-src 'none'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'`. When the page has its one auto-submit script, the policy adds `script-src 'sha256-<hash>'` for that script only, never `'unsafe-inline'`. The script holds no field value, so its hash is fixed at build time.
   - The answer has `Cache-Control: no-store` and `Referrer-Policy: same-origin`. With `no-referrer` a browser sends `Origin: null` with the POST of the page, and the callback refuses that origin.
   - The visible button is the fallback for a browser that runs no script.
   - The callback step does every check again. It does not trust that a request came through the ACS page: the same-site check, the body limit, the form shape and all the checks of decision 3 run at the callback. Each such check carries the defense-in-depth comment that names the other layers it does not rely on.
3. **Checks as if the library failed (ADR 321 d14, d21).** The adapter does each of these checks itself. Each check has its own hostile test with a verifier seam that simulates a library that accepts everything (decision 9).
   - The body is at most 256 KiB before the decode (ADR 321 d16). The value is standard base64. A value that decodes to compressed data or to more than 256 KiB is refused. The HTTP-POST binding has no compression, so the adapter never inflates a value.
   - The order is: the size, the guarded reader, `github.com/mattermost/xml-roundtrip-validator`, `etree`. The validator is slow for many small elements, so the token limit comes first. The adapter calls the validator directly, so it is a direct module. gosaml2 calls it only in its response functions, which the adapter does not use.
   - The guarded reader is a pass over the tokens with `encoding/xml`: it refuses a `DOCTYPE`, an `ENTITY`, a processing instruction other than the XML declaration, a depth above 64, more than 20,000 tokens, more than 64 attributes on one element, and a value above 64 KiB. It relies on neither the validator nor the library. The limit of the size is a parameter, because metadata has another limit.
   - The adapter compares the namespace URI and the local name of each element that it reads. It refuses an attribute with a prefix and the local name `ID`. `etree` returns such an attribute for `ID`, and `SelectElement` matches any namespace.
   - The base64 value may have line breaks: the adapter removes CR and LF and no other character.
   - The whole document has exactly one element in the SAML assertion namespace with the local name `Assertion` or `EncryptedAssertion`, at any depth. A verified element with more than 1000 elements, or with a comment at any place, is refused. For a signed `Response`, this counts the whole `Response`.
   - Each `ds:Signature` element is a direct child of the `Response` or of the one `Assertion`, with at most one in each. A signature at any other place is refused. At least one is there, and each one that is there must verify. The values come from the `Assertion` inside the verified element.
   - A signature has exactly one `Reference`, and its `URI` is `#` followed by the `ID` of the element that holds the signature. An `ID` that is not unique in the document is refused. Each child of `Signature`, `SignedInfo` and `Reference` is there at most once.
   - The transforms are exactly the enveloped signature and then exclusive C14N with no comments. CanonicalizationMethod is exclusive C14N with no comments. The library also accepts inclusive C14N, comments, and no canonicalization, so the adapter checks this itself. The exclusive C14N transform may have one `InclusiveNamespaces` child with a `PrefixList`. Any other child of a transform, and any child of CanonicalizationMethod, is refused.
   - Signature algorithms: RSA-SHA256, RSA-SHA384, RSA-SHA512, ECDSA-SHA256, ECDSA-SHA384, ECDSA-SHA512. Digest algorithms: SHA-256, SHA-384, SHA-512. SHA-1 is refused for both (B4). The adapter reads SignatureMethod and DigestMethod from the parsed tree itself and refuses before it calls the library.
   - For ECDSA, `SignatureValue` is `r` and then `s`, each with the byte length of the curve order. The library hands the value to `x509`, which needs ASN.1, so it refuses each standard ECDSA signature. The adapter refuses another length, and converts the value to ASN.1 DER in its copy before it calls the library. `SignedInfo` does not cover `SignatureValue`. The test vectors come from xmlsec1, not from goxmldsig: a test identity provider that signs with goxmldsig hides this fault.
   - Each verification starts from a new copy of the parsed document. The adapter changes only the `Signature` that it verifies in that copy. Else a change of the inner `SignatureValue` or `KeyInfo` breaks the digest of the outer signature.
   - `KeyInfo` is ignored. The key is only an accepted certificate of the provider (decision 7). The library reads the certificate of a `KeyInfo` and refuses a signature that has none when its store has more than one certificate. So the adapter removes only the `KeyInfo` child of the `Signature` that it verifies, from its copy. The enveloped-signature transform leaves this `Signature` out of the digest, and `SignedInfo` does not cover `KeyInfo`, so the removal does not change the signed bytes. It then calls the library one time for each accepted certificate, with a store that holds that one certificate. The number of accepted certificates is at most 10.
   - An accepted certificate outside its own validity time does not verify. The library checks this, and the adapter checks it before the call.
   - Exactly one of each of these is there: `Subject`, `NameID` as its direct child, `SubjectConfirmation` with the method `urn:oasis:names:tc:SAML:2.0:cm:bearer`, SubjectConfirmationData with no NotBefore, `Conditions`, and `AuthnStatement`. At least one `AudienceRestriction` is there, and each one holds `spEntityId`. `OneTimeUse` and `ProxyRestriction` are the only other conditions that the adapter accepts. It meets both, because each assertion is used once and the server issues no assertion. Any other condition is refused. `Version` is `2.0` in the `Response` and in the `Assertion`.
   - `NameQualifier` of the `NameID`, when present, is the entity ID of the provider, and `SPNameQualifier`, when present, is `spEntityId`. Another value is refused: the same `NameID` under another qualifier is another person.
   - The adapter ignores `SessionNotOnOrAfter`. The session limits of the installation apply, and the guide says so.
   - `Recipient` of the SubjectConfirmationData equals the ACS URL. `Issuer` of the `Assertion` equals the entity ID of the provider. NotBefore and `NotOnOrAfter` of the `Conditions` and `NotOnOrAfter` of the SubjectConfirmationData hold with 120 seconds of skew. IssueInstant is not more than 120 seconds in the future.
   - `Destination` of the `Response` equals the ACS URL, `Issuer` of the `Response` (when present) equals the entity ID, and the StatusCode is `Success`. Another StatusCode is `session.ErrMethodRejected`. When only the `Assertion` is signed, an attacker can write these three. The checks stay, but no other check relies on them.
   - `InResponseTo` counts only in the signed SubjectConfirmationData. For a pending request, it must be there and equal the field RequestID of `session.PendingRedirect`. The attribute of the `Response`, when present, must be equal too. An assertion is unsolicited only when both are absent. So an attacker cannot make an unsolicited assertion look solicited with an unsigned attribute.
4. **The typed signed assertion (C7).** After the library checks the signature, the library returns the signed element. The adapter writes it with the canonical settings of `etree`, which escape a CR, a tab and a line feed. It then parses these bytes again, as a new document, with the same guarded reader. It fills the NEW type `samlauth.signedAssertion` from that document only. The type has unexported fields (`id`, `issuer`, `subject`, `nameIDFormat`, `audience`, `recipient`, `inResponseTo`, `notBefore`, `notOnOrAfter`, `confirmationNotOnOrAfter`, `issueInstant`, `authnInstant`, `attributes`) and one constructor, `newSignedAssertion(canonical []byte, ...)`, that refuses a missing field. Only `inResponseTo` can be absent, for an unsolicited assertion, and `notBefore`. Every later check and the subject read take a `signedAssertion`. No function that takes the original tree returns a value that becomes part of an identity. This makes the signature-wrapping class (a value read from an unsigned copy) a compile error, not a check.
5. **Replay (ADR 321 d15 with ADR 469, and the consequence of ADR 321).** A NEW table `used_assertions` (`provider_id`, `digest` of the assertion ID, `until_ms`) in both dialects, with the port `samlreplay.Store` in NEW package `internal/samlreplay` and its conformance suite `samlreplaytest`. The port follows `session.TicketStore`, and both use the same insert code. `until` is the `NotOnOrAfter` of the assertion plus the 120 seconds of skew: the server accepts the assertion until then, so a record that ends earlier lets a replay pass. An assertion with no `NotOnOrAfter`, or one more than 1 hour and 120 seconds after the receipt, is refused. The insert and the check are one statement in one transaction; a second use is `session.ErrReplay`. A store error fails closed. ADR 320 (`:86-91`) says that a method keeps its own one-use records, so the adapter calls `samlreplay.Assertions.Use` itself, with the ID of the signed `Assertion` and the time at which it stops to accept the assertion, which is the earlier of the two `NotOnOrAfter` times. The adapter itself refuses an assertion in which either time is more than 1 hour and 120 seconds after the receipt. It does not call the store, because `Use` adds the skew and rounds the end up. A prune keeps an ended record for 1 hour more, because the clocks of two servers can differ. A schedule deletes the expired records. It comes with the pull request that makes the method reachable.
6. **Subject (ADR 321 d18).** The default is the persistent `NameID`. The administrator can name an attribute instead. A transient, email or unspecified `NameID` is refused as a subject. An attribute matches by its `Name` only, and it must be there once with one value.
   - An attribute that a person or a help desk can change, for example `mail`, lets one person take the principal of another. The server cannot know which attribute can change. The API description and the guide say: "Name an attribute that does not change." The rule of the CAS method is the same.
   - The user name, the name and the email of the person come from the attributes `uid`, `displayName` and `mail` when the assertion has them once, by the names of the SAML attribute profile that the guide lists. They are for display only. The email is never verified.
   - `session.Assertion.Subject` is the value only. The service adds the provider ID, as for each other method, so two providers never share a person.
   - `ProviderConfig.Binding` gets a case for SAML, and `session.Provider` a NEW field for it. The binding is `saml:` and a JSON array of the entity ID, the subject source and the attribute name. A server records it at the create. A change of one of them is `session.ErrIssuerChanged`, a 409, from the first day on. Without this rule, a change from the `NameID` to an attribute lets a person who can write that attribute take the principal of another person. To change them, an administrator makes a provider with a new ID.
   - Groups are out of scope (ADR 332 d6-8 is a separate change).
7. **Signing certificates and metadata (ADR 321 d20).** Only a certificate that a site administrator accepted can verify a response.
   - An upload, in the create or at the metadata route, is the acceptance of its certificates. A certificate from the metadata URL is pending, also the first one at the create.
   - The server reads the metadata URL at the create, at a change of the URL, and one time each day with the NEW schedule `saml-metadata-refresh`. A failed read keeps the stored values and shows its error in `metadataState`.
   - A fetch that finds a new certificate writes the certificate row, an audit entry with the reason `sign-in.certificate-pending` and a notification for the site administrators in one transaction: all commit, or none. `session.AlertStore` cannot do this, because it writes an alert only together with a new session. The code follows like `internal/removalalertsvc/removalalertsvc.go`, which appends to the notification outbox. The dedupe key is the kind of the alert, the provider, the fingerprint and the time at which the pending row was made. A read that finds an existing pending row sends nothing, so a daily read gives one alert. A certificate that comes back after a removal makes a new row, so it gives a new alert. For another SSO URL or entity ID, the key has the digest of the new value. For an end date, it has the fingerprint and the end.
   - A provider with no accepted certificate refuses each sign-in at the start route and at the callback. `metadataState.blocked` says why, and the certificates route shows the fingerprints to compare.
   - An upload replaces the accepted set. When it removes accepted certificates, the first answer is a 409 that names them. The administrator sends the upload again with exactly that list. So nobody removes a certificate without a look at it.
   - In an upload, a key counts as removed only when no certificate of the upload has it. The old certificate of a renewed key goes away and is in `removes`, and its key gets no row in `sign_in_provider_removed_keys`.
   - An upload or an accept of a certificate with a removed key is a 409 `sign-in.key-removed` with the fingerprints. The body can name exactly these fingerprints in `acceptRemovedKeys`. The key then has no removed row any more, and the audit entry and the alert say it. So an old metadata file does not bring a stolen key back without a word.
   - An upload makes a pending row with the same fingerprint an accepted one. Other pending rows stay. The accept of a certificate that ended is a 400.
   - A site administrator can remove an accepted or a pending certificate, with a fresh authentication, a reason and an audit entry. This is the way out after the key of the identity provider was stolen. The removal of the last accepted certificate is allowed, under the rule of decision 21. The answer then says that the provider refuses each sign-in.
   - A removal acts on the key and not on the certificate. It removes each accepted and each pending certificate with the same SubjectPublicKeyInfo, and the answer lists them. The server keeps the digest of a removed key.
   - A stolen key can have made a session already. So a removal must say with `endSessions` whether it also ends each session of the provider, in the same transaction. The answer gives the number of persons, `endedFor`. When the session generation of a person replaces the stored sessions, it gives the same number. An upload that removes certificates must say it too.
   - A session can have made a personal access token, a passkey, a grant or a sign-in provider. A removal does not revoke them. The answer says so in `kept`: "Access tokens, passkeys, grants and providers that these sessions made stay. List the sign-ins with this certificate: `opendustpan audit list --action session:sign-in`." The audit entry of each accepted sign-in holds the fingerprints of its certificates.
   - A new sign-in and a removal are serialized on the row of the provider. `session.Assertion` gets the NEW field `Signers`, the fingerprint of each certificate that verified a signature of the response. A `Response` and an `Assertion` can have two. The transaction that makes the session reads the certificates again. It makes no session when one of them is not accepted any more.
   - Each accept, removal, upload, change of `metadataUrl` and change of `allowIdpStarted` sends a notification to the site administrators in the transaction of the change. A change of a trusted identity provider raises an alert.
   - A change of `metadataUrl` keeps the accepted set, and each certificate that is new is pending. A fetch deletes each pending certificate that the document does not have any more, so a hijacked URL cannot fill the 10 places for ever.
   - A certificate that an administrator removed and that the document still has is pending again, with an alert that says that its key was removed before. The comparison uses the key, so a new certificate for a removed key gets the same alert.
   - `Finish` reads the accepted certificates from the store at each callback. The built method is cached while the settings are the same, and a row of another table does not change the settings. So the method holds no certificate.
   - A site administrator accepts a pending certificate with a fresh authentication and a reason. A response that only a pending certificate verifies is refused with the reason `sign-in.certificate-pending`. That check runs only to name the reason. It opens no session.
   - A certificate needs an RSA key of 2048 to 8192 bits or an ECDSA key on P-256, P-384 or P-521. A provider keeps at most 10 accepted and 10 pending certificates. A fetch with more is refused as a whole.
   - Metadata has its own limit of 1 MiB, for an upload and for a fetch, and otherwise the same guarded reader. The root is one `EntityDescriptor`. It has one `IDPSSODescriptor`. Only a `KeyDescriptor` of it with `use="signing"` or with no `use` counts. A fetch follows no redirect and uses the timeout of the egress client.
   - A document whose `validUntil` is over is refused.
   - The schedule sends one alert when an accepted certificate ends in less than 30 days and no other accepted certificate ends later. After the end, nobody can sign in with the provider.
   - A fetched document cannot change the entity ID or the SSO URL. A difference keeps the stored value, and gives the audit entry and the alert. An administrator applies another SSO URL with an upload or a change of the metadata URL. These two are the only ways. The entity ID is part of the binding (decision 6), so a change of it is always a 409. The entity ID and the SSO URL of the first fetch apply at once. The certificates route shows both next to the fingerprints, because a person must check all three.
8. **IdP-started SAML (ADR 332 d3, d4, d5).** `Finish` decides by this table, also when the setting is off:

   | Pending request | Signed `InResponseTo` | Setting | Result |
   |---|---|---|---|
   | yes | equal | any | go on |
   | yes | absent, or another value | any | `signinsvc.ReasonBinding` |
   | no | present | any | `signinsvc.ReasonBinding` |
   | no | absent, and the unsigned `Response` has one | any | `signinsvc.ReasonBinding` |
   | no | absent in both | off | `sign-in.unsolicited` |
   | no | absent in both | on | the four checks |

   A sign-in that took more than 10 minutes has no cookie and has an `InResponseTo`, so its reason is `ReasonBinding`. Its audit entry does not lead an administrator to switch the setting on. When the setting is `true`, the callback accepts an unsolicited assertion with no pending request only after the four checks: the assertion ID is one-time (decision 5), the IssueInstant of the assertion is not older than 300 seconds, the `Audience` check passes, and the `Recipient` check passes.
   - The sign-in is never fresh. The method returns `AuthTimeKnown` false for an unsolicited assertion, and the service refuses a fresh result when the request has no pending request. Each layer stops it alone.
   - The browser goes to `/`. The server ignores `RelayState`.
   - **A browser that has a valid session keeps it.** After all checks pass, the server uses up the assertion ID, writes an audit entry with the reason `sign-in.session-kept`, opens no session, and sends the browser to `/`. So another site cannot change the person of a session, and a person who clicks the portal tile two times sees no error. `signinsvc.Request` gets the NEW field `Current`, the valid session of the browser, for this rule. `Checker.Authenticate` needs the CSRF header for a `POST`, and a form cannot send it. So the callback finds the session with a NEW read-only method, `Checker.Current`, which checks the cookie and the session and not the CSRF header. An error other than "no session" refuses the sign-in. An assertion that fails a check gives the 400 as always.
   - **The risk that stays.** In a browser with no session, another site can start a sign-in with an assertion of the attacker. The person then works in the account of the attacker. The API description and the guide say so, and the setting is off by default.
   - The port doc of the field Pending of `session.Callback` (`pkg/session/method.go:254-256`) gets this case: a SAML method with the setting on may accept a nil `Pending` for an unsolicited assertion, and the result is never fresh.
9. **Verifier seam (C4).** The adapter calls the library through a NEW unexported interface `verifier` with one method, `verify(el *etree.Element, cert *x509.Certificate) (*etree.Element, error)`. Production uses `ValidationContext.Validate` of `goxmldsig`, which returns the signed element. `Validate` fails for an `Assertion` whose namespace prefix is declared on the `Response`, so the adapter detaches the element with `etreeutils.NSDetatch` before the call. The adapter writes the result to bytes for decision 4. It does not use the response functions of `gosaml2`: they decompress a body, they decode logout messages, and they read `KeyInfo`. `gosaml2` gives the XML types of the metadata. Tests inject `acceptAll`, which returns an element that the test chooses, to show that each adapter check refuses on its own.
10. **Encrypted assertions come in a later change.** This change always refuses an `EncryptedAssertion`, before any decryption, with the reason `sign-in.encrypted-off`. The text of the code says what to do: "Switch off the encryption of the assertion at the identity provider. The assertion travels in TLS and is signed." There is no setting.
   - The reason is the library. gosaml2 v0.12.0 refuses the standard identifier of SHA-256 for RSA-OAEP. It also uses the hash of the digest for the mask function, so it cannot open a message with SHA-256 and MGF1 with SHA-1. So it can open no message that a safe allowlist accepts. The project does not write its own decryption.
   - ADR 321 decision 17 stays. This proposal defers the optional mode. A separate change must test the sealed installation key, the provider opt-in, RSA-OAEP key transport and AES-GCM content encryption before accepting encrypted assertions.
11. **Errors.** Every callback refusal answers 400 with the one text of `internal/api/server/signin.go:61`, as `classifySignIn` maps it (`:739-740`), and writes the reason to the audit entry. The NEW codes go in `internal/errcode/catalog_signin.go` and are the audit reasons, as the sign-in-methods change does with its codes: `sign-in.unsolicited`, `sign-in.encrypted-off`, `sign-in.certificate-pending`, `sign-in.session-kept`. `sign-in.certificates-removed` is the code of the 409 of an upload. `sign-in.certificate-limit` and `sign-in.key-removed` are the codes of the other two 409s. `sign-in.no-certificate` (NEW) is the reason when the provider has no accepted and no pending certificate, at the start and at the callback. Its sentinel `samlauth.ErrNoCertificate` (NEW) wraps `session.ErrMethodAnswer`. The NEW sentinels `samlauth.ErrUnsolicited`, `samlauth.ErrEncryptedOff` and `samlauth.ErrCertificatePending` wrap `session.ErrMethodAnswer`, and `answerReason` (`internal/signinsvc/refuse.go:128-150`) maps them before the `ReasonAnswer` case. The other reasons exist: `signinsvc.ReasonAnswer`, `signinsvc.ReasonReplay`, `signinsvc.ReasonBinding` (`internal/signinsvc/service.go:70-75`).
12. **Single logout (B5).** Out of scope (ADR 321 d23). A `LogoutRequest` or `LogoutResponse` at the callback is refused as a document whose root is not `Response`.
13. **Libraries and pins (B1).** `github.com/russellhaering/gosaml2` v0.12.0, `github.com/russellhaering/goxmldsig` v1.6.1 and `github.com/beevik/etree` v1.8.1 in the root `go.mod`. `etree` is on main already. `github.com/mattermost/xml-roundtrip-validator` v0.1.0, the version that gosaml2 uses, is a direct module (lead, 2026-12-23). `github.com/jonboulle/clockwork` v0.5.0 is indirect. The pull request body names both. `make trivy` and `make licenses` run on them.

14. **SAML takes no client secret (lead-approved 2026-12-07).** A SAML provider has no client secret: the response is checked with the accepted certificates of the provider (decision 7), and no assertion is encrypted (decision 10). The client secret of Create is therefore required for the modes `oidc` and `oauth`, refused for the mode `saml`, and an unknown mode is refused before any seal. Each layer does its check alone:
   - HTTP handler, create (`internal/api/server/providers.go:287`): today `req.ClientSecret == nil` is a 400 for every mode. The check moves after the read of the mode: `oidc` and `oauth` need `clientSecret`; `saml` with a `clientSecret` (also an empty string) is a 400 with `errProviderCreateBody`; a mode that is not `oidc`, `oauth` or `saml` is a 400 before the service call. The change route (`:364`) gives 400 for a `clientSecret` on a stored SAML provider.
   - Service (`session.ProviderAdmin.Create`, `pkg/session/provideradmin.go:206`): the check `in.ClientSecret == ""` becomes a check by mode. `oidc` and `oauth` without a secret, and `saml` with a secret, give `ErrInvalidProvider`. For `saml`, Create calls no `Seal`, and `SealedSecret` stays empty. `sealChange` (`:408`) refuses a secret for a SAML provider. `createdChanges` (`:541`) records `clientSecret` only for a mode that has one. `ProviderAdmin.ClientSecret` (`:188`) returns `ErrInvalidProvider` for a SAML provider and opens nothing.
   - Domain (`ProviderConfig.Validate`, `pkg/session/providerconfig.go:116`): `SealedSecret` has 1 to 4096 bytes for `oidc` and `oauth`, and 0 bytes for `saml`. `validateMode` refuses an unknown mode first. The store adapters call `Validate` in `providerRowOf` (`internal/store/sqlite/providers.go:353` and the postgres copy), so this check also runs at the store.
   - Store schema: the column `client_secret` stays `NOT NULL`; a SAML row holds an empty value. A NEW CHECK in both baselines (task 3.3): `(mode = 'saml') = (length(client_secret) = 0)` in SQLite and `(mode = 'saml') = (octet_length(client_secret) = 0)` in PostgreSQL. The mode CHECK already refuses an unknown mode.
   - Build (`pkg/dustpan/storedproviders.go:222`): the SAML method reads no client secret. The call of `s.admin.ClientSecret` moves into the `oidc` and `oauth` branches. The defense-in-depth comment at `:213-216` names this change.
   - The provider answer shows `clientSecretSet` false for a SAML provider (`internal/api/server/providers.go:454` reads the length of `SealedSecret`).

15. **SAML stores an empty client ID (lead-approved 2026-12-07).** A SAML provider has no OAuth client, so it has no client ID. The client ID follows the same mode rule as the client secret (decision 14): `oidc` and `oauth` need a client ID, `saml` with a client ID (also one of only spaces) is refused, and an unknown mode is refused. The field `ClientID` is not used for the entity ID of the provider: one field means one thing. The code on main has no entity ID field; the entity ID of the provider is the read-only `entityId` of the NEW `SAMLSettings` (the Contract table, task 3.1), read from the metadata. The rule is per provider kind: the empty client ID of `saml` never makes an empty client ID or an empty client secret valid for `oidc` or `oauth`. Each layer refuses a present but empty value for those modes alone, not only an absent field (task 1.12a). The layers are the same as in decision 14:
   - HTTP handler, create (`internal/api/server/providers.go:287`): today `req.ClientID == nil` is a 400 for every mode. The check moves after the read of the mode: `oidc` and `oauth` need `clientID`; `saml` with a `clientID` is a 400 with `errProviderCreateBody`. The change route (`:364`) gives 400 for a `clientID` on a stored SAML provider.
   - Service (`session.ProviderAdmin.Create`, `pkg/session/provideradmin.go:201`): `saml` with a client ID gives `ErrInvalidProvider` before any seal or binding. `createdChanges` records `clientID` only for a mode that has one.
   - Domain (`ProviderConfig.validateNames`, `pkg/session/providerconfig.go:150`): `ClientID` has 1 to the maximum bytes for `oidc` and `oauth`, and 0 bytes for `saml`. The store adapters run this check through `providerRowOf`.
   - Store schema: the column `client_id` stays `NOT NULL`; a SAML row holds `''`. A second NEW CHECK in both baselines (task 3.3): `(mode = 'saml') = (client_id = '')`.
   - The provider answer shows `clientID` as `""` for a SAML provider.
16. **The entity ID of the server.** `spEntityId` is the URL of the service provider metadata route of the provider. The server stores it when it makes the provider and shows it in the API. A later change of the public URL of the installation does not change it. The ACS URL follows the public URL. When the two no longer agree, `metadataState` says so, and the guide says what to change at the identity provider.
17. **A callback with no cookie, and the method of the callback.** A SAML provider takes `POST` only, and reads both fields from the body only, never from the query. Each other provider takes `GET` only. The wrong method gives 405 before the server reads a cookie. The order is: a unit of the limiter, the provider, the method (405), `Origin` (403), the clear of the cookie, the body, the cookie, `Finish`. A 405 and a 403 count as a failure of the unit.
   - Today `parseCallback` (`internal/api/server/signin.go`) refuses a callback with no sign-in request cookie before it calls a method. For a SAML provider, it gives the method a nil `Pending`, also with the setting off, so that `Finish` names the reason. Decision 8 then applies. Each other provider keeps the refusal. A cookie that is there but is not valid is always a refusal: it never becomes an IdP-started sign-in.
   - `exchanges.begin` refuses a nil `Pending` and allows 64 callbacks at once, because the other methods call the identity provider. `Finish` of SAML makes no network call, so the SAML callback does not take a place. With a pending request, it still uses the state once. With a nil `Pending`, the assertion ID is the value that is used once. For each other kind, `exchanges.begin` still refuses nil.
18. **The source of the person.** `pkg/principal` gets the NEW source `saml`, for the person that a first SAML sign-in makes. A fresh authentication reads `AuthnInstant`. It must not be more than 60 seconds (`session.AssertionSkew`) before the start of the pending request, the rule of the CAS method. The rule of 120 seconds is for the times of the assertion only. An identity provider that ignores ForceAuthn can so pass a sign-in of the last 60 seconds as fresh, and the guide says it. An `AuthnInstant` up to 120 seconds ahead of the server becomes the time of the receipt, because `session.CheckAssertion` refuses a time more than 60 seconds ahead.
19. **Limits of the work.** The ACS route and the callback route use the rate limiter of the sign-in. A callback makes at most 40 signature checks: two signatures, each with 10 accepted and 10 pending certificates. The start, the ACS route and the callback each cost one unit, so a sign-in costs three. At most as many SAML callbacks as the server has CPUs do their XML and signature work at once. Another one waits up to 3 seconds and then gets the 503 of `sign-in.provider-busy`. These places are not the 64 places of `exchanges`.
20. **Backup and restore.** `sign_in_provider_certificates` is an access table, as `sign_in_providers` is. A restore without `server:restore-access` keeps the live certificates. A restore that replaces the access tables can bring back a certificate that an administrator removed. So it sets each certificate of a SAML provider to pending, and an alert asks a person to accept them again. The guide and the result of the restore name the break-glass path. The check of the path in a restore counts each enabled provider, as main does, and does not look at the certificates. So an old backup with an ended certificate still restores. The restore then sets the certificates to pending. When no path is left, its result says so.
   - `sign_in_provider_removed_keys` is an access table too. A restore that replaces the access tables keeps each live removed key of a provider that the backup has, so the alert and the 409 of decision 7 still work.
   - Main journals the disable of a provider in maintenance mode, so that a restore does not give the access back. A certificate removal has no such record. So in maintenance mode the server refuses a certificate removal and an upload that removes one, with the code of the maintenance mode. The administrator disables the provider instead, which main journals and which ends its sessions. Maintenance mode refuses each new sign-in, so a stolen certificate opens no session before the end of the maintenance mode. The end of each open session works there.
   - When SAML is the only path, main refuses the disable too, and it refuses a write of the password sign-in setting in maintenance mode. One step works: the operator sets `signIn.localPassword.enabled` to `true` in the static configuration and starts the server again. The static value counts as a path, so the disable of the provider then passes in maintenance mode. The administrator disables the provider before the end of the maintenance mode, so no server takes a sign-in with the stolen certificate. The guide gives these steps in this order. A test runs them against a store in maintenance mode. While `freshAuthEnabled` is on, the disable needs a console session with a recent sign-in, and maintenance mode gives no new one. So the guide tells the administrator to sign in again directly before the start of the maintenance mode. An administrator with no such session disables the provider first after the end of the maintenance mode. In this time a sign-in with the stolen certificate is possible, and the guide says it.
21. **The sign-in path rule.** Main refuses a write that leaves the password sign-in off and no enabled provider (`internal/signinpath`). It counts enabled providers.
   - A SAML provider counts only when it has an accepted certificate inside its validity time. `CountEnabledSignInProviders` of both stores gets this condition. The two checks of the handler in `internal/api/server/settings_localpassword.go` use the same count.
   - The start of the server keeps the count of enabled providers (`pkg/dustpan/signin_path.go`). When no path but a SAML provider with no valid certificate is there, the start writes a WARN line and an audit entry and goes on. Both say what the administrator does next: run `opendustpan host create-temp-admin` on the host, then accept a new certificate or switch the password sign-in on with the token of this command. While `freshAuthEnabled` is on, the server refuses this token for both changes. The text then names the other step: sign in with a break-glass account, or set `signIn.localPassword.enabled` to `true` in the static configuration and start the server again. An ended certificate must not stop the state API.
   - A removal or an upload that breaks the rule is a 409 `local-user.no-sign-in-path`. The text names the step: switch the password sign-in on first, and then send the request again. It also names the other way out: disable the provider after another path works. There is no switch that skips the rule. After a theft with no other path, the administrator first switches the password sign-in on, which takes one request, and then removes the certificate. When the static configuration holds the password sign-in off, the operator changes the configuration first. Main has the same limit for the disable of the last provider.
   - The end of a certificate by time is not a write. The alert of decision 7 comes 30 days before it.

## Advisories and their regression tests (C3)

Each test is named for the behavior. The advisory IDs are only here and in the pull request body, not in the code.

| Advisory | Behavior | Test |
|---|---|---|
| CVE-2026-33487 (goxmldsig) | A signature whose `Reference` points to a different element than the one the caller reads is refused. | `TestAReferenceToAnotherElementIsRefused` |
| GHSA-5hj8-q7fv-qrj6 (gosaml2) | A response with an encrypted assertion and a short `CipherValue` is refused with no decryption and no panic. | `TestAnEncryptedAssertionIsNeverDecrypted` |
| CVE-2023-26483 (gosaml2) | A compressed body that expands above the limit is refused before it expands fully. | `TestACompressedBodyAboveTheLimitIsRefused` |
| CVE-2022-41912 (crewjam/saml; the same class of bug) | A response with two assertions, one signed and one not, is refused. | `TestTwoAssertionsAreRefused` |
| GHSA-pcgw-qcv5-h8ch, GO-2026-6820 (gosaml2) | An unsigned `LogoutRequest` or `LogoutResponse` at the callback is refused. | `TestALogoutMessageIsRefused` |
| GO-2026-4760 (gosaml2) | A response with CBC content encryption is refused with no decryption and no panic. | `TestAnEncryptedAssertionIsNeverDecrypted` |
| GO-2026-6819 (gosaml2) | A document above the size or the token limit is refused before the round trip check (decision 3). | `TestParseRefusals` |
| GO-2026-6821 (goxmldsig) | A `SignedInfo` with more than one `Reference` or with other transforms than the two of decision 3 is refused before the library. | `TestALargeSignedInfoIsRefused` |
| CVE-2020-29509 (encoding/xml) | An element or attribute name with a colon that does not round-trip is refused. | `TestANameThatDoesNotRoundTripIsRefused` |

## Attack corpus (C2)

The corpus is in NEW directory `internal/samlauth/testdata/attacks/`, one XML file for each case, built at test time from a template and the fakecred keys (no key in the repository). Each case is a row of `TestAttackCorpusIsRefused` and a seed of `FuzzVerifyAndExtract`.

- Signature wrapping XSW1 to XSW8 (the eight placements of a copy of the signed element).
- A comment inside the `NameID` (the text before the comment differs from the text after).
- Two `Assertion` elements; an `Assertion` and an `EncryptedAssertion`; an `Assertion` in `Extensions`.
- A `Reference` with an empty `URI`, a `URI` to another `ID`, two `Reference` elements, a duplicate `ID`.
- A signed `Response` with an unsigned `Assertion`; a signed `Assertion` in an unsigned `Response` with a changed `Destination`; no signature.
- `rsa-sha1` signature, `sha1` digest, an unknown algorithm, `HMAC`.
- `KeyInfo` with an attacker certificate.
- A `DOCTYPE`, an external entity (XXE), billion laughs, depth 65, 20,001 tokens, a body of 256 KiB plus 1 byte, a deflate bomb.
- An `EncryptedAssertion` with a GCM `CipherValue` of 1 byte, and one with CBC content encryption.
- A signature in `Extensions`; two signatures in one element; an outer signature that does not verify with an inner one that does, and the reverse.
- Inclusive C14N, C14N with comments, no canonicalization, an XPath transform.
- Two `SubjectConfirmation`, `AuthnStatement` or `Conditions` elements; the method `holder-of-key`; a second `AudienceRestriction` for another audience; a subject attribute with two values or two times.
- A document that only the round-trip validator refuses.
- Expired `NotOnOrAfter`; NotBefore in the future by 121 seconds; no `NotOnOrAfter`; each of the two `NotOnOrAfter` times, alone, 1 hour and 121 seconds after receipt; a replayed assertion ID; an IdP-started assertion of 301 seconds.
- Wrong `Destination`, wrong `Recipient`, wrong `Audience`, wrong `Issuer`, wrong `InResponseTo`, missing `InResponseTo` with the setting off; an unsolicited signed assertion in a `Response` with an unsigned, right `InResponseTo`.

## Fuzz targets (C1)

NEW file `internal/samlauth/fuzz_test.go`, seeds in `internal/samlauth/testdata/fuzz/<target>/`.

| Target | Input | Invariants |
|---|---|---|
| `FuzzDecodeResponse` | the form value | no panic; an accept gives at most 256 KiB; any non-base64 or compressed input is refused |
| `FuzzParseXML` | bytes | no panic; an accept has no `DOCTYPE`, depth at most 64, at most 20,000 tokens; parse then write then parse gives the same tree |
| `FuzzVerifyAndExtract` | a mutation of a signed response | no panic; an accept gives a `signedAssertion` whose ID is the `ID` of an element whose canonical bytes verify with an accepted key; a mutation of a signed byte never accepts |
| `FuzzParseMetadata` | bytes | no panic; an accept gives only certificates with a key of an allowed type and size, and no SHA-1 |

`make check` runs `make fuzz-saml`: each target for 10 seconds (`go test -run '^$' -fuzz '^FuzzX$' -fuzztime 10s ./internal/samlauth/`), 40 seconds of fuzzing in total. The long weekly run goes into `.github/workflows/fuzz.yml` in a separate tooling change.

## Differential test (C8)

The target `make saml-diff` (not in `make check`) runs the driver `test/samldiff` (build tag `samldiff`). The driver makes each case (the attack corpus, the fuzz seeds, the crashers, and a time-boxed fuzz run of 5 minutes), runs the OpenDustpan adapter in process, and sends the case to each validator as one JSON line on its standard input:

```json
{"case":"xsw3","response":"<base64>","acsURL":"https://sp.test/acs","audience":"https://sp.test","idpEntityID":"https://idp.test","certificates":["<PEM>"],"requestID":"id-1","now":"2026-11-24T10:00:00Z"}
```

Each validator answers one JSON line: `{"case":"xsw3","verdict":"accept"|"refuse","nameID":"...","assertionID":"...","error":"..."}`. Each validator overrides its clock with `now`. Each container runs as `docker run -i --rm --network none <image>@sha256:<digest>`.

Validators (each pin to be fixed by task 0.x where the table says so):

| Validator | Version and pins | License | Pin source |
|---|---|---|---|
| crewjam/saml | `github.com/crewjam/saml` v0.6.3, in `test/samldiff/crewjam/go.mod` | BSD-2-Clause | proxy.golang.org, 2026-11-08 |
| python3-saml | `python3-saml` 1.16.0, `xmlsec` 1.3.18, `lxml` 6.1.3 (built from source against the same libxml2), `isodate` 0.7.2 | MIT, MIT, BSD-3-Clause, BSD-3-Clause | PyPI; the dates are 2023-10-09, 2026-10-29, 2026-09-02, 2024-10-08 |
| xmlsec1 (signature only) | Debian trixie `xmlsec1` 1.2.41-1, `libxml2` 2.12.7+dfsg+really2.9.14-2.1+deb13u3 | MIT | Debian trixie |
| OpenSAML | `opensaml-saml-impl` 5.2.3 | to be confirmed by task 0.3 (expected Apache-2.0) | build.shibboleth.net, 2026-06-18 |
| ruby-saml | `ruby-saml` 1.18.1, `nokogiri` 1.19.7, `rexml` 3.4.4 | MIT, MIT, BSD-2-Clause | RubyGems; 2025-07-29, 2026-11-02, 2025-09-10 |
| node-saml | `@node-saml/node-saml` 5.2.0, `xml-crypto` 6.4.0, `@xmldom/xmldom` 0.8.15, `xpath` 0.0.35, `xml-encryption` 3.1.0, `xml2js` 0.6.2, `xmlbuilder` 15.1.1, `@xmldom/is-dom-node` 1.0.1 | MIT (all) | npm; lockfile made with `npm install --before` 14 days back |

Base image digests (Debian trixie slim builds for Python, Ruby, Node, Go and the Java runtime) are to be fixed by task 0.2: the newest build at least 14 days old, with the digest and the push date in the table. The Docker Hub tags were pushed again on the day of this design, so no digest is recorded here.

Mismatch rules:

- The OpenDustpan adapter accepts and any full validator refuses: a failure. This is the class that the differential test exists for.
- The OpenDustpan adapter refuses and all full validators accept: a failure, unless the case is in the fixed, in-code list of stricter-by-design classes: SHA-1, depth above 64, more than 20,000 tokens, a `DOCTYPE`, a transient `NameID` as the subject, an encrypted assertion, an IssueInstant older than 300 seconds for an IdP-started assertion, a `KeyInfo` certificate that is not accepted, a transform or a canonicalization outside the allowlist, and a comment inside an assertion.
- Validators that disagree with each other: a report line, not a failure.
- xmlsec1 checks the signature only. Its accept does not count for "all accept"; its refuse of a signature that the adapter accepted is a failure.
- A validator that crashes or does not answer in 10 seconds: a failure of the run.

The CI job is a workflow patch: the staging copy is NEW file `test/samldiff/saml-diff.workflow.yml`, as `cmd/s3bench/bench-s3.workflow.yml` is for the S3 bench, and the pull request body holds the diff under "Workflow patch (apply locally)". The fixture keys come from NEW helpers `fakecred.SigningKey` and `fakecred.SigningCertificate` in `internal/fakecred`, which make an RSA-3072 key and a self-signed certificate at run time. No private key goes into the repository.

## Real identity provider e2e (C6)

Needs approval before task 5.x (the lead approves). The lead approved group 5 on 2026-11-24: CI only, gated by `E2E_SAML_IDP=1`, the image pinned by digest, and the image at least 14 days old. The release date was checked from the quay.io tag API: the first image of 26.8.2 (tag 26.8.2-0) was pushed on 2026-11-05, and the chosen tag 26.8.2-1 on 2026-11-09. The tags 26.8.2 and 26.8.2-3 moved on 2026-11-19 and are not used. The GitHub release page could not be read from this session; task 0.2 confirms the release date there. If task 0.2 finds a release date less than 14 days before the work starts, it takes the newest release that is old enough. The in-process e2e step (ADR 321 consequence, ADR 55) does not need it.

| Candidate | Image | License | Last push | Result |
|---|---|---|---|---|
| Keycloak 26.8.2-1 | `quay.io/keycloak/keycloak@sha256:723b1d6e254c0fc96d5cffec860c7e0744d6a3277822b865bb538cf891575e41` (amd64 `sha256:c126f032d43b941ed7c5ccca7d6571596d8eab84d748afd7c86989e48ef07b8f`, 265,049,401 bytes compressed) | Apache-2.0, to be confirmed by task 0.2 | image tag 26.8.2-1 pushed 2026-11-09 (15 days); the first image of the release, 26.8.2-0, was pushed 2026-11-05 (19 days), from the quay.io tag API | chosen; its start time is measured by task 5.1 |
| SimpleSAMLphp (cirrusid/simplesamlphp) | `sha256:ae33d1fa...`, 272 MB | LGPL-2.1 | 2026-10-23 | refused: license |
| kristophjunge/test-saml-idp | no digest in the registry API, 190 MB | not checked | 2018-02-04 | refused: not maintained |
| A Go test IdP | none | n/a | n/a | not independent: it signs with `goxmldsig`. Used for the in-process e2e step only. |

The step runs only with `E2E_SAML_IDP=1`, as `e2e/compose_test.go:51-55` runs the Docker step only with `E2E_COMPOSE=1`.

## Threat model (STRIDE)

| Threat | Example | Guard |
|---|---|---|
| Spoofing | Signature wrapping; a `KeyInfo` attacker certificate; a comment in the `NameID` | Decisions 3, 4, 7 |
| Tampering | A changed `Destination`, `Audience` or `Recipient`; algorithm downgrade | Decision 3 |
| Repudiation | A sign-in with no record | Every accept and refusal writes an audit entry |
| Information disclosure | XXE reads a file | Decision 3: no `DOCTYPE` and no entity |
| Denial of service | Billion laughs, depth, token flood, deflate bomb, short `CipherValue` panic | Decisions 3, 10; the fuzz targets |
| Elevation of privilege | Replay of a captured response; an unsolicited response; a pending certificate | Decisions 5, 7, 8 |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
|---|---|---|
| HTTP boundary (ACS route) | `POST` only, 256 KiB, form shape, one value for each field, no XML read | `TestACSRefusals` |
| ACS page (encode) | `html/template`, fixed CSP with a script hash, `no-store`, `same-origin` referrer, hostile values inert | `TestACSPageIsInert`, `TestACSPageHeaders` |
| HTTP boundary (callback route) | `Origin`, 256 KiB, form shape | `TestSAMLCallbackRefusals` |
| Decode | base64 only, size after decode, no compression | `TestDecodeRefusals`, `FuzzDecodeResponse` |
| Parse | no DTD, no entity, depth 64, 20,000 tokens, round trip | `TestParseRefusals`, `FuzzParseXML` |
| Structure (adapter, verifier seam `acceptAll`) | one assertion, one `Reference` to the signed `ID`, algorithm allowlist, `KeyInfo` ignored | `TestStructureRefusalsWithAnAcceptAllVerifier` |
| Signed values (`signedAssertion`) | audience, recipient, destination, issuer, `InResponseTo`, time | `TestSignedAssertionRefusals` |
| Replay store (port adapter) | one use, a life until the end of the skew, a ceiling of 1 hour plus two times the skew, fail closed | `samlreplaytest` |
| Service | IdP-started never fresh; reasons to the audit | `TestCompleteSAMLReasons` |
| Domain settings | no SHA-1, `https:` metadata URL, subject rule | `TestValidateSAMLProvider` |
| Client secret and client ID by mode (handler) | `oidc` and `oauth` need a secret and a client ID, `saml` refuses both, unknown mode refused | `TestProviderCreateSecretByMode` |
| Client secret and client ID by mode (service) | the same rows; no seal for `saml` | `TestProviderAdminCreateSecretByMode` |
| Client secret and client ID by mode (domain and store) | `Validate` by mode, the two schema CHECKs | `TestValidateSecretByMode`, `sessiontest` case `secretByMode`, `TestProviderSecretCheck` |
| Certificates | a pending certificate does not verify | `TestAPendingCertificateDoesNotVerify` |

## Structure

- `internal/samlauth` (NEW): the NEW files internal/samlauth/samlauth.go (`New`, `Begin`, `Finish`), internal/samlauth/decode.go, internal/samlauth/xmlguard.go, internal/samlauth/structure.go, internal/samlauth/signed.go (`signedAssertion`), internal/samlauth/verifier.go, internal/samlauth/metadata.go and internal/samlauth/acspage.go; the NEW tests internal/samlauth/hostile_test.go, internal/samlauth/advisory_test.go, internal/samlauth/attacks_test.go, internal/samlauth/fuzz_test.go and internal/samlauth/leak_test.go.
- `internal/samltest` (NEW): the in-process test identity provider for the e2e step and the conformance fixture, as `internal/ldaptest` is for LDAP.
- `pkg/session`: `SAMLSettings` in NEW file `pkg/session/providersaml.go`; `pkg/session/providerconfig.go` lets `saml` through with valid settings; the ports of decision 5.
- Store: the mode CHECK of `sign_in_providers` allows `saml`; NEW columns for the `saml` settings; NEW tables `used_assertions`, `sign_in_provider_certificates` and `sign_in_provider_removed_keys`; both baselines change in place (no tag shipped a schema, `internal/store/AGENTS.md`).
- HTTP: the routes of the contract in `internal/api/server/signin.go` and `internal/api/server/providers.go`; NEW `samlOperationLabels()` in `internal/api/server/operations.go`, joined by `joinLabels`.
- Build: `pkg/dustpan/storedproviders.go` builds a `samlauth.Method` with the egress client and the assertion store.

## Risks

- XML signature libraries have a history of bypasses. Mitigation: the checks of decision 3 as if the library failed, the typed signed assertion, the fuzz targets and the differential test.
- The ACS page adds a step in the browser. Mitigation: no JavaScript is needed (the "Continue" button), and the page holds only the two fields that the browser already holds.
- A validator image may change behavior when its pin moves. Mitigation: pins by digest, moved only by a reviewed change.
