# Passkeys API

The passkeys of a person are the WebAuthn credentials that the person added to
the own account. This page describes the four routes that start and end the
add of a passkey, list the passkeys and remove one. It also describes the two
public routes that sign a person in with a passkey, and the two that take the
second factor after a password. The console uses these routes. A script can use them too. For the steps, see
[Add and remove a passkey](../guides/passkeys.md).

The paths of the API start with `/api/dustpan/v1`.

## Paths

| Method and path | Action | Fresh sign-in | Answer |
| --- | --- | --- | --- |
| `POST /me/passkeys/register/begin` | `caller:manage-sign-in` | Yes | 200 with the creation options |
| `POST /me/passkeys/register/finish` | `caller:manage-sign-in` | Yes | 201 with the passkey |
| `GET /me/passkeys` | `caller:read` | No | 200 with the passkeys |
| `DELETE /me/passkeys/{id}` | `caller:manage-sign-in` | Yes | 204 with no body |

Every person that signs in holds both actions with no grant. Every route needs
the console session of a person. A request with an access token answers 403:
the routes that need a fresh sign-in answer with the error code
`mfa.fresh-step-required`, and the list answers with the error code
`mfa.session-required`. A session of a principal that is not a person answers
403 with the error code `mfa.session-required`.

The routes are present only when the server has a public URL that gives a
relying party, and a store that keeps passkeys. Otherwise they answer 404 with
the error code `server.route-not-found`. The command `dev` has no such public
URL: see [Passkeys and dev](../guides/passkeys.md#passkeys-and-dev).

There is no route to rename a passkey. The two routes of the
[sign-in with a passkey](#sign-in-with-a-passkey) are public: they need no
session and no action.

## Start the registration

`POST /me/passkeys/register/begin` takes no body. It starts a register
ceremony for the person and the console session of the request, and answers the
creation options in the form of the WebAuthn protocol:

```json
{
  "publicKey": {
    "rp": { "name": "OpenDustpan", "id": "dustpan.example.com" },
    "user": { "id": "...", "name": "local:lus-...", "displayName": "Alice Example" },
    "challenge": "...",
    "pubKeyCredParams": [{ "type": "public-key", "alg": -7 }, "..."],
    "timeout": 300000,
    "authenticatorSelection": {
      "residentKey": "required",
      "requireResidentKey": true,
      "userVerification": "required"
    },
    "attestation": "none"
  }
}
```

The `user.name` is the subject of the person (for a local user, `local:` and the
ID of the local user record), never the user name. The `user.id` is the ID of
the principal, in base64url form. The `displayName` is the display name of the
person.

The challenge has 32 random bytes. It is valid for 300 seconds and works once.
The server keeps the SHA-256 digest of the challenge and never the challenge.
When the person holds passkeys, the options also have `excludeCredentials`
with them, so a device does not add the same key twice. The attestation is always `none`.

A person can start 10 ceremonies in 300 seconds. The 11th answers 429 with the
header `Retry-After` in whole seconds.

## Finish the registration

`POST /me/passkeys/register/finish` takes this body:

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the passkey: 1 to 100 characters of `a-z`, `A-Z`, `0-9`, `-`, `_` and `.`, not starting with `-` or `.` |
| `response` | object | The credential that the browser made from the creation options, as `JSON.stringify` writes it |

The body has at most 69,632 bytes (68 KiB). The response inside has at most
65,536 bytes. The route reads the body as one JSON object with no unknown field.

The answer is the new passkey:

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | The ID of the passkey. It starts with `pky-` |
| `name` | string | The name |
| `transports` | array of strings | The ways that the device connects: `usb`, `nfc`, `ble`, `smart-card`, `hybrid` or `internal` |
| `backupEligible` | boolean | `true` for a passkey that the device can sync |
| `createdAt` | string | The time of the add, as an RFC 3339 string in UTC |
| `lastUsedAt` | string | The time of the last use, or an empty string |
| `suspendedAt` | string | The time of the suspension, or an empty string |

The answer never holds a credential ID or a key.

## List the passkeys

`GET /me/passkeys` answers `{"passkeys": [...]}` with the passkeys of the
person in the order of the add. The members are the ones of the answer above.

## Remove a passkey

`DELETE /me/passkeys/{id}` removes the passkey `id` of the person. A passkey of
another person answers like a passkey that does not exist.

## Sign in with a passkey

A local user or a break-glass account signs in with a passkey and no user name
and no password. The two routes are public. Both need the sign-in of the
console and the passkey service, and both need a budget for the source
address. A server without them answers 404.

| Method and path | Answer |
| --- | --- |
| `POST /sign-in/passkey/begin` | 200 with the request options and the challenge cookie |
| `POST /sign-in/passkey/finish` | 204 with the session cookie |

`POST /sign-in/passkey/begin` takes no body. It makes a challenge and answers
the request options in the form of the WebAuthn protocol. The options name no
person and no credential (the field `allowCredentials` is not in the answer), and
they require user verification (`userVerification` is `required`). The challenge has 32 random
bytes and is valid for 300 seconds. A response that passed works once.

The server stores no challenge. The start sets the cookie
`__Host-dustpan_passkey`, which holds the challenge, its kind and its expiry.
The server seals the value with the session key ring, so a client cannot read or
change it. The cookie is `Secure`, `HttpOnly` and `SameSite=Strict`, has the path
`/` and lives for 300 seconds. The server checks the expiry in the sealed value.
The answer has `Cache-Control: no-store`.

The finish needs this cookie. A client that is not a browser must send it back.
The finish removes the cookie from the browser after a good and after a refused
response. It leaves the cookie when it refuses a request of another site or an
address over its budget.

`POST /sign-in/passkey/finish` takes this body:

| Field | Type | Meaning |
| --- | --- | --- |
| `response` | object | The credential that the browser made from the request options, as `JSON.stringify` writes it |
| `reason` | string | The reason of a break-glass sign-in, 1 to 500 characters with no control character and no hidden format character. A local user can omit it, and the server ignores it |

The body has at most 69,632 bytes, and the response inside has at most 65,536
bytes. The server checks the response against the relying party ID and the
origin of the public URL of the server. It never reads the `Origin` header, the
`Host` header or the `Referer` header for this check.

Both routes refuse a request that another site can send, so that a page of
another site cannot sign your browser in. When the browser sends an `Origin`
header, it must be one of the allowed origins of the console. When the browser
sends `Sec-Fetch-Site`, it must not be `cross-site`. `POST /sign-in/passkey/finish`
also needs the media type `application/json`. `POST /sign-in/passkey/begin`
takes no body, so it reads no media type. A request from another site gets
`403` with the code `sign-in.other-site`, and a finish with another media type
gets `415`. The server gives these answers before it reads the store. The
request spends no unit of a budget and sets no challenge cookie, and the server
writes a denied audit entry that names the public URL. A client that is not a browser, for example curl, sends
neither header.

A good sign-in answers 204 and sets the session cookie. The server records it as
a sign-in with the method `passkey` and two factors: the passkey, and the user
verification on the device. A sign-in with a passkey is a fresh sign-in, so the
session can make an access token at once.

### Limits of the source address

Each source address has two budgets. The address is the client address of the
request: an IPv4 address, or the first 64 bits of an IPv6 address.

- Each start of a ceremony spends one unit of the budget of the starts. The
  budget is 30 starts, and one unit comes back each 2 seconds. A source that
  used the budget gets 429 at once.
- Each failed finish spends one unit of the budget of the failures. 20 failures
  refuse the address for 15 minutes. A source at the limit gets 429 on both
  routes at once, and no ceremony starts.

The address is the client address that the server resolves, never the value of
a request header from a peer that is not a trusted proxy.

Some refusals spend no unit of a budget: a budget that refuses the address, an
invalid `reason`, a challenge cookie that the server cannot open during an outage,
and a request of another site. For each of these causes, a server process writes
at most one denied audit entry for an address in a minute, and the next entry
holds the count of the refusals between them. When very many addresses send such
requests, one entry can stand for a network of addresses.

No limit counts the starts or the failures of all addresses together. An
address that sent nothing gets its full budgets, whatever the other addresses
send.

The failures count by source address and never by credential. A count by
credential would let a person who knows a credential ID lock the owner out.
The sign-in with a passkey reads no lock of a user name, so a lock of the
password does not stop it.

### Break-glass accounts

A break-glass account signs in with a passkey and the `reason` field. Without a
valid reason the finish answers 400 with the error code
`mfa.break-glass-reason-required` and starts no session. The person starts the
sign-in again. A valid reason has 1 to 500 Unicode code points in the original
text, and no control or hidden characters. Even a leading tab or trailing
newline makes the reason invalid. The server trims spaces before it records
the reason and refuses a reason made entirely of spaces.

The finish checks a `reason` that is not empty before it checks the passkey,
for every account. An invalid reason gets the same 400 answer and a denied
audit entry, also for an account that is not a break-glass account. This
refusal does not count as a failed sign-in of the source address, so the limit
of one entry in a minute applies to it. An empty
`reason` passes this check, and only a break-glass account needs one.

A good break-glass sign-in does these things in one database transaction:

- It starts the session.
- It writes the audit entry of the sign-in with the reason and the change
  `breakGlass` set to `true`.
- It writes the notification `break-glass.used` to the outbox of the
  installation, with the severity `critical` and the administrators as the
  recipients. Its dedupe key is `break-glass.used/<session ID>`, and its
  attributes `session` and `principal` name the session and the account.

If one of these writes fails, none of them stays, and the person gets no
session. The session ends 1 hour after the sign-in, or at the limit of the
setting `session.breakGlassMaxLength`. When the server cannot read a valid
value of that setting, the answer is 503 with the error code
`break-glass.limit-unavailable` and no session cookie.

### Which answer a refusal gets

A request from another site gets 403 with the error code `sign-in.other-site`.
A finish with another media type gets 415 with the error code
`request.content-type-unsupported`. The server gives both answers before it
reads the response of the passkey, and each one writes an audit entry.

Each of these refusals of the finish writes an audit entry and answers 401 with the
error code `mfa.sign-in-failed`, with one text for every cause. These causes
are: a missing, changed or expired challenge cookie, the challenge of another
start, a response used twice, a response with a
wrong origin, relying party ID, signature or type, a response without user
verification, a user handle of another person, a counter that did not grow, a
suspended passkey, a disabled person, and a person that is not a local user and
not a break-glass account. A counter that did not grow also suspends the
passkey.

## Give the second factor

A password sign-in that needs a second factor answers 202 with the cookie
`__Host-dustpan_pending`. Two public routes take that cookie. They are present
only when the server has a sign-in with a password.

| Method and path | Answer |
| --- | --- |
| `POST /sign-in/second-factor/passkey-options` | 200 with the request options |
| `POST /sign-in/second-factor` | 204 with the session cookie |

Both routes accept the optional header `Idempotency-Key`. Use a new random
key for each request. To retry a request, send the same key, pending cookie
and body on the same route. The server checks the pending sign-in and the
factor lock again.

After a success, a retry answers 409 with
`request.idempotency-key-replayed-secret` and the ID of the challenge or
session. The server never sends the challenge or the session cookie again.
It does not use a second code or start another session. If you lost the
session cookie, sign in again.

`POST /sign-in/second-factor/passkey-options` takes no body. The challenge is
bound to the pending sign-in: a response to another challenge gives no session.

`POST /sign-in/second-factor` takes this body. A field that the method does not
name gives 401:

| Field | Type | Meaning |
| --- | --- | --- |
| `method` | string | `passkey`, `totp` or `recovery-code` |
| `response` | object | For `passkey`: the credential that the browser made from the request options |
| `code` | string | For `totp`: the 6 digits. For `recovery-code`: the code |

| Status | Error code | Cause |
| --- | --- | --- |
| 400 | `request.idempotency-key-invalid` | The key is empty, exceeds 255 characters or has a character outside printable ASCII |
| 401 | `mfa.second-factor-failed` | The factor or the pending sign-in is not valid. The audit log has the cause |
| 403 | `sign-in.other-site` | The request comes from another site |
| 409 | `request.idempotency-key-in-progress` | The first request with this key is still in progress |
| 409 | `request.idempotency-key-replayed-secret` | The first request succeeded. The answer gives only the object ID |
| 415 | `request.content-type-unsupported` | The finish needs the media type `application/json` |
| 422 | `request.idempotency-key-reused` | The same person used this key on this route with another body or another pending sign-in |
| 429 | `auth.rate-limited` | The source address used its budget. The header `Retry-After` has whole seconds |
| 503 | `mfa.unavailable` | A store cannot answer. The sign-in gets no session |

For the steps, see [Ask for a second factor after a password](../guides/mfa.md).

## Errors

An error has the fields `code` (the HTTP status), `message` and `errorCode`. A
client selects its text from `errorCode`.

| Status | `errorCode` | When |
| --- | --- | --- |
| 400 | `request.body-invalid` | The body is not one JSON object with the known fields |
| 400 | `mfa.passkey-invalid` | The name is not valid, or a value of the response is not valid |
| 400 | `mfa.ceremony-not-open` | No open ceremony has the challenge of the response: it expired, it was used already, or it never existed |
| 400 | `mfa.ceremony-failed` | The response failed a check of the protocol: the origin, the relying party ID, the signature, a flag or the user verification |
| 400 | `mfa.break-glass-reason-required` | The sign-in of a break-glass account has no reason, or the reason is not valid text |
| 401 | `mfa.sign-in-failed` | The sign-in with a passkey failed. The answer has one text for every cause |
| 401 | `mfa.fresh-step-required` | The sign-in of the console session is older than the fresh-authentication window. The answer can hold `reauthenticate` |
| 403 | `mfa.fresh-step-required` | The request has an access token and no console session |
| 403 | `mfa.session-required` | The route needs the console session of a person |
| 403 | `mfa.ceremony-wrong-person` | The ceremony belongs to another person or to another console session |
| 403 | `sign-in.other-site` | The sign-in request comes from another site. Open the server at its public URL |
| 404 | `mfa.passkey-not-found` | The person has no passkey with this ID |
| 409 | `mfa.passkey-exists` | A person already holds the credential |
| 409 | `mfa.passkey-limit` | The person holds 20 passkeys. `errorArgs.limit` holds the limit |
| 409 | `local-user.last-credential` | The removal leaves a local user with no password and no passkey, or a break-glass account with no passkey |
| 409 | `access.last-site-administrator` | After the removal, no site administrator whose role has no end could sign in |
| 409 | `local-user.demo-fixed` | The person is the demo user of a dev installation. A default `dev` has no passkey routes, so it does not give this answer |
| 413 | `request.body-too-large` | The body is longer than `errorArgs.maxBytes` bytes |
| 415 | `request.content-type-unsupported` | The media type of the finish of a sign-in is not `application/json` |
| 429 | `mfa.rate-limited` | The person started too many ceremonies. The header `Retry-After` holds the wait in seconds |
| 429 | `auth.rate-limited` | The source address used the budget of the starts or of the failed responses of the sign-in with a passkey |
| 503 | `break-glass.limit-unavailable` | The server cannot read a valid value of `session.breakGlassMaxLength` |
| 503 | `mfa.unavailable` | The store of the passkeys, the record of the used responses or the session key ring cannot answer |

## Audit

Every add, every removal and every refusal writes an entry in the scope
`@server`. One entry can count more than one refusal: see
[Limits of the source address](#limits-of-the-source-address). The actions are:

| Action | When |
| --- | --- |
| `passkey.added` | A passkey was added |
| `passkey.removed` | A passkey was removed |
| `passkey.add-refused` | A start or an end of a register ceremony was refused |
| `passkey.remove-refused` | A removal was refused |
| `passkey.list-refused` | A list was refused |
| `passkey.ceremony-refused` | The passkey service refused a start or an end of a sign-in ceremony. Causes of the challenge: no open challenge, the response of another start, a response used before. Other causes: a ceremony of another person or session, an unknown, suspended or foreign passkey, no user verification. The change `cause` holds the cause |
| `passkey.sign-in-refused` | The sign-in route refused a finish before the passkey service ran, for example for a body that is not valid. Causes of the challenge cookie: `no challenge cookie`, `challenge cookie not valid`, `challenge expired`. A start whose challenge cannot be sealed writes this entry too. The object is `passkey:unknown`, and the change `cause` holds the cause. Two causes have another form: an invalid `reason`, and a challenge cookie that the server cannot open during an outage. Their object is `@server`, their kind is `change`, and the reason of the entry holds the cause. The limit of one entry in a minute applies to them |
| `session:sign-in` | A sign-in with a passkey. The outcome `success` is a session. The outcome `denied` or `failure` is a refusal, or a session that could not start. It is also an address over a budget, or a request of another site. In a refusal after the check of the passkey, the change `principal` names the person. In a success, the object names the person |
| `passkey.suspended` | A response with a signature counter that did not grow suspended the passkey. The change `signCount` holds the stored and the new counter |

A
refusal of the step-up check writes an entry for the action
`caller:manage-sign-in` with the outcome `failure`. No entry holds a challenge,
a key or a response.
