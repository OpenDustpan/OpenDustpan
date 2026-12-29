# Add and remove a passkey

A passkey is a key pair that a device of a person holds. The server keeps the
public key and never the private key. A person adds a passkey to the own
account, and removes it again. This guide shows how to do both with
the API.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A local user or a break-glass account can also sign in with a passkey. See
[Sign in with a passkey](#sign-in-with-a-passkey). With built-in MFA on, the
server asks for a passkey after a password. See
[Ask for a second factor after a password](mfa.md). The page
[Passkeys API](../reference/passkeys-api.md) lists the routes.

## What you need

- A person account with a console session. An access token never adds, lists
  or removes a passkey. A service principal has no passkeys.
- The public URL of the server (`--public-url`, `DUSTPAN_PUBLIC_URL`). Its
  host name is the relying party ID of the passkeys. It must be a host name,
  never an IP address. The scheme is `https`, or `http` on `localhost` only,
  because a browser runs a passkey ceremony only in a secure context.
- A console that the browser opens at the origin of the public URL: the same
  scheme, host name and port. A passkey works only at the origin where the
  browser made it. A server with a public URL that cannot give a relying party
  starts with no passkey routes, and its log has a line that starts with
  `passkeys are off`.
- A SQLite or PostgreSQL store. Both keep passkeys.
- A fresh sign-in. The routes that add or remove a passkey need a console
  session that signed in less than 15 minutes ago. The fresh-authentication window
  of the session policy sets this limit. When the sign-in is older, the
  answer is 401 with the error code `mfa.fresh-step-required`. Sign in again
  and repeat the request.

## Add a passkey

A person adds a passkey in two requests. The first request starts a register
ceremony. The second request ends it.

1. `POST /api/dustpan/v1/me/passkeys/register/begin` answers 200 with the
   creation options. The options hold a random challenge that is valid for 5
   minutes and works once.
2. The browser gives the options to `navigator.credentials.create`. The device
   asks the person to unlock it, for example with a fingerprint or a PIN. The
   server requires this user verification.
3. `POST /api/dustpan/v1/me/passkeys/register/finish` takes the credential that
   the browser made and a name for the passkey. It answers 201 with the new
   passkey.

```sh
curl -X POST "$SERVER/api/dustpan/v1/me/passkeys/register/begin" \
  -H "Cookie: $SESSION_COOKIE" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Sec-Fetch-Site: same-origin"
```

```sh
curl -X POST "$SERVER/api/dustpan/v1/me/passkeys/register/finish" \
  -H "Cookie: $SESSION_COOKIE" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Sec-Fetch-Site: same-origin" \
  -H "Content-Type: application/json" \
  -d '{"name": "laptop", "response": { ... the credential ... }}'
```

```json
{
  "id": "pky-7f3a9c1e2b4d",
  "name": "laptop",
  "transports": ["internal", "hybrid"],
  "backupEligible": false,
  "createdAt": "2026-11-06T09:30:00Z",
  "lastUsedAt": "",
  "suspendedAt": ""
}
```

### The name

The name has 1 to 100 characters. The characters are ASCII letters, digits,
`-`, `_` and `.`. The name does not start with `-` or `.`. A name with a
space, with an accent, with an emoji or with a character that a person cannot
see answers 400 with the error code `mfa.passkey-invalid`. The server checks
the name before the ceremony ends, so a refused name does not use the
challenge.

### Limits

- One person holds at most 20 passkeys. The 21st add answers 409 with the error
  code `mfa.passkey-limit`.
- A person can start 10 register ceremonies in 5 minutes. The next start
  answers 429 with the error code `mfa.rate-limited` and the header
  `Retry-After`. The server writes one audit entry for the refusals of a
  person in one window. Each server process counts for itself, so a database with
  several instances gives a person that many budgets.
- The body of the second request has at most 68 KiB. A larger body answers 413
  with the error code `request.body-too-large`.
- A credential can be added once. The same credential in a second account, or
  twice in one account, answers 409 with the error code `mfa.passkey-exists`.

### What makes the ceremony fail

The ceremony belongs to the person and to the console session that started it.
The second request must come from the same session. The challenge works once:
a second request with the same response answers 400 with the error code
`mfa.ceremony-not-open`, also when the first request failed a check. A response
that fails a check of the passkey protocol answers 400 with the error code
`mfa.ceremony-failed`. The checks include the origin, the relying party ID,
the signature and the user verification. Start the ceremony again after a
failure.

## Sign in with a passkey

A local user signs in with a passkey and does not type a user name or a
password. A local user with no password can sign in only in this way. A
break-glass account signs in only in this way.

1. `POST /api/dustpan/v1/sign-in/passkey/begin` answers 200 with the request
   options. The options name no person.
2. The browser gives the options to `navigator.credentials.get`. The device
   shows the passkeys that it holds for this server. The person chooses one and
   unlocks the device. The server requires this user verification.
3. `POST /api/dustpan/v1/sign-in/passkey/finish` takes the credential that the
   browser made. It answers 204 and sets the session cookie.

```sh
curl -i -X POST "$SERVER/api/dustpan/v1/sign-in/passkey/begin"
```

```sh
curl -i -X POST "$SERVER/api/dustpan/v1/sign-in/passkey/finish" \
  -H "Content-Type: application/json" \
  -d '{"response": { ... the credential ... }}'
```

Both routes are public. The server records the sign-in as a sign-in with two
factors: the passkey, and the user verification on the device. A session of
this sign-in is a fresh session, so the person can make an access token or add
a passkey at once.

### A break-glass account

The body of the second request also holds a `reason`. The person types it, for
example `the identity provider is down`. Without a reason the server answers
400 with the error code `mfa.break-glass-reason-required` and starts no
session. Start again from the first request.

A break-glass sign-in does three things in one database transaction: it starts
the session, it writes the audit entry of the sign-in with the reason, and it
raises the alert `break-glass.used` with the severity `critical` to the
administrators. If one write fails, the person gets no session. The page
[Keep a break-glass account](break-glass-accounts.md) has the rest.

### Why a sign-in fails

The server first looks at the headers of the request. These answers name their
cause:

- `403` with the error code `sign-in.other-site`: the request comes from another
  site. Open the server at its public URL.
- `415` with the error code `request.content-type-unsupported`: the second
  request does not have the media type `application/json`.

When the server refuses the response of the passkey or the person, it answers
401 with the error code `mfa.sign-in-failed` and one text, whatever the cause.
The audit log has the real cause. These causes fail the sign-in:

- The challenge expired, or its response was used before.
- The browser did not send the cookie of the start, or the cookie is from another
  start.
- The response came from another origin or for another relying party ID.
- The device did not check the user (no user verification).
- The passkey belongs to another person than the user handle names.
- The signature counter of the passkey did not grow. The server suspends the
  passkey.
- The passkey is suspended.
- The person is disabled, or is not a local user and not a break-glass
  account.

### Limits

Other people can share your source address, and a caller needs no account to
send a bad request. So bad requests from an address do not stop a sign-in from
the same address, a break-glass sign-in included. The sign-in can take some
seconds more:

- After 30 starts of one address, with one more each 2 seconds, each start of the
  address waits 1 second.
- After 20 failed responses of one address in 15 minutes, a request with no valid
  challenge gets 429 with the error code `auth.rate-limited`. A person who starts
  the sign-in again always gets a check of the passkey.
- The checks of the passkeys take turns between the addresses. Break-glass
  accounts have a place of their own. After a wait of 5 seconds the answer is 503
  with the error code `mfa.sign-in-busy`: try again. When very many requests wait
  already, this answer comes at once.
- The passkey of a break-glass account has a queue of its own, so its check does
  not wait behind the requests of other people. It still shares the database with
  them. With more than one server process, this is true 1 minute after you add
  the passkey.

The address is the client address that the server resolves: a forwarding header
counts only when a trusted proxy sent it. An IPv6 source is its /64 range. When
your reverse proxy is not a trusted proxy, the server sees all people as one
address. The server warns about this: see
[A reverse proxy that is not trusted](#a-reverse-proxy-that-is-not-trusted).

These limits do not stop a flood that uses all of the network or all of the CPU
time of the server. Set a limit in front of the server for that, for example a
limit of the requests of each address in your reverse proxy. A flood from very many
addresses can also make each sign-in slow, a break-glass sign-in included, because
each address has limits of its own.

No limit counts the starts of all addresses together. A start needs no
account, so the server stores no challenge for it: the challenge goes to the
browser in the sealed cookie `__Host-dustpan_passkey`, and it ends after 5 minutes. A
flood of starts from many addresses fills no table.

After a good response the server stores a record of its use, so a copy of the
response gives no second session. A browser holds one open sign-in: a start in
a second tab replaces the challenge of the first tab.

The failures count by source address and never by credential, so a person who knows a credential ID cannot lock the owner out.
During a flood, the passkey of a break-glass account gets its answer sooner than another one. So a person who already has its credential ID can find out that the account is a break-glass account. The ID alone gives no sign-in.

The server counts the failed sign-ins of a break-glass account about one second after the answer. At a stop, the server writes the counts that wait after its last answer, in 10 seconds at most. A crash can lose the counts of the last second. A failed write also loses its counts, and the log has a line for it.
The sign-in with a passkey reads no lock of a user name. A lock of the password
sign-in does not stop it.

### A reverse proxy that is not trusted

Read the settings of the installation:

```console
curl -H "Authorization: Bearer $DUSTPAN_TOKEN" \
  https://dustpan.example.com/api/dustpan/v1/settings
```

The field `clientAddress.untrustedForwarder` holds the time and the address of
the last peer that sent a forwarding header and is not a trusted proxy. The log
has a warning for it, at most one in an hour. If the address is your reverse
proxy, add it to `--trusted-proxies` and start the server again. If you do not
know the address, do not add it: each client can send such a header. For the same
reason, the last peer can be another client that hides your proxy. Read the field
more than one time.

## List the passkeys

`GET /api/dustpan/v1/me/passkeys` answers the passkeys of the person in the
order of the add. It does not need a fresh sign-in. The list never holds a
credential ID or a key.

```json
{
  "passkeys": [
    {
      "id": "pky-7f3a9c1e2b4d",
      "name": "laptop",
      "transports": ["internal", "hybrid"],
      "backupEligible": false,
      "createdAt": "2026-11-06T09:30:00Z",
      "lastUsedAt": "",
      "suspendedAt": ""
    }
  ]
}
```

`backupEligible` is `true` for a passkey that the device can sync to other
devices. A passkey with a `suspendedAt` time is suspended because its
signature counter went back. A suspended passkey is a sign of a copied key.
Remove it and add a new one.

A restore of a backup brings back the signature counter of each passkey as it
was at the backup. A use with a counter that is not higher than the restored
counter suspends the passkey.

## Remove a passkey

`DELETE /api/dustpan/v1/me/passkeys/{id}` removes one passkey of the person and
answers 204. It needs a fresh sign-in.

```sh
curl -X DELETE "$SERVER/api/dustpan/v1/me/passkeys/pky-7f3a9c1e2b4d" \
  -H "Cookie: $SESSION_COOKIE" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Sec-Fetch-Site: same-origin"
```

The server refuses a removal in these cases:

- The passkey belongs to another person, or does not exist. Both answer 404
  with the error code `mfa.passkey-not-found`, so the answer tells nothing about
  another person.
- The passkey is the last sign-in credential of a local user that has no
  password, or of a break-glass account. The answer is 409 with the error code
  `local-user.last-credential`. Set a password or add a second passkey first.
- After the removal, no site administrator could sign in. This is so when an
  identity provider exists, because the password of a local user then does not
  work. The answer is 409 with the error code
  `access.last-site-administrator`. Add a second passkey first.
- The person is the demo user of a dev installation. The answer is 409 with
  the error code `local-user.demo-fixed`. A default `dev` has no passkey
  routes (see [Passkeys and dev](#passkeys-and-dev)), so this answer does not
  occur there.

## Rename a passkey

This version has no route to rename a passkey. Add a new passkey with the new
name and remove the old one.

## Audit entries

Every add, every removal and every refusal writes an entry in the audit log of
the installation (the scope `@server`). When one address sends many refused
requests, one entry can count more than one refusal. The entries have these actions:

| Action | When |
| --- | --- |
| `passkey.added` | A passkey was added |
| `passkey.removed` | A passkey was removed |
| `passkey.add-refused` | A start or an end of a register ceremony was refused |
| `passkey.remove-refused` | A removal was refused |
| `passkey.list-refused` | A list was refused, for example for an access token |
| `passkey.ceremony-refused` | A start or an end of a sign-in ceremony was refused. Examples: the response of another start, a response that was used before, a suspended passkey. The change `cause` holds the cause |
| `passkey.sign-in-refused` | The sign-in route refused a finish before the check of the response. Examples: a body, a reason or a challenge cookie that is not valid. The change `cause` or the reason of the entry holds the cause |
| `session:sign-in` | A sign-in with a passkey, or its refusal, for example for a disabled person or an address over its budget |
| `passkey.suspended` | A response with a signature counter that did not grow suspended the passkey |

A refusal of the step-up check writes an entry for the action
`caller:manage-sign-in` with the outcome `failure`. A refusal of the policy
check, for example for a person without the action, writes the entry of any
other refused request. No entry holds a challenge, a key or a response.

## Passkeys and dev

The command `opendustpan dev` sets its public URL to the address that it
listens on. This is an IP address, also when you give `--listen localhost:8080`
or set `--tls`. An IP address cannot be a relying party ID, so `dev` starts
with no passkey routes. The routes `/me/passkeys/...` and
`/sign-in/passkey/...` answer 404 with the error code `server.route-not-found`,
and the log has the line `passkeys are off: the public URL gives no relying
party`. To use passkeys, run `serve` with a public URL that has a host name.
