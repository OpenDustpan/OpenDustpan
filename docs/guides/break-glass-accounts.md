# Keep a break-glass account

A break-glass account is an account of one named person that does not
depend on the identity provider. It is the way in when the identity
provider is not available. Keep two enabled accounts, unless a self-hosted
operator sets the recovery mode `none`. The server enforces a lower bound
only: at least one enabled account stays.

## Sign in and the alert

A break-glass account has no password. It signs in with a passkey and a reason
that the person types. See
[Sign in with a passkey](passkeys.md#sign-in-with-a-passkey) for the two
requests.

Each break-glass sign-in does these things in one database transaction:

- It starts the session.
- It writes an audit entry in the scope `@server` with the action
  `session:sign-in`, the reason, and the change `breakGlass` set to `true`.
- It writes the notification `break-glass.used` to the outbox of the
  installation. The severity is `critical`, and the recipients are the
  administrators. The notification holds the ID of the session and the ID of
  the account.

After the transaction, the server writes one WARN log line with the ID of the
account, the ID of the session and the reason.

A sign-in without a valid reason, or with a response that fails a check, starts
no session and writes no notification. It writes an audit entry with the real
cause.

The review of the use after the fact is not part of this version. The
notification `break-glass.used` and the audit entry are the records that the
review reads.

The reason has 1 to 500 characters. The server refuses a reason with a
control character or a hidden format character, for example U+202E (right-to-left
override) or U+200B (zero-width space), because the administrators read the
reason in the alert and a hidden character could show other text than the
stored text.

## Add an account

A site administrator adds a break-glass account, its first passkey and its
grant in two requests. Each needs a recent sign-in.

1. Make the passkey with an authenticator, in a browser on the origin of the
   server. Call `navigator.credentials.create()` with a `publicKey` option
   whose `rp.id` is the host of the server. The answer is a
   `PublicKeyCredential` (see the WebAuthn specification of the W3C):

   - `credential` is the `rawId` of the answer.
   - `publicKey` is the COSE public key of the credential. Read it from
     `response.getAuthenticatorData()`: after 32 bytes of the RP ID hash,
     1 byte of flags, 4 bytes of the sign count, 16 bytes of the AAGUID,
     2 bytes of the credential ID length (big-endian) and the credential
     ID, the COSE key is the next CBOR item. Do not send the value of
     `response.getPublicKey()`: it is a DER key, not a COSE key.

   The route does not start a ceremony. The routes
   `/api/dustpan/v1/me/passkeys/register/begin` and `register/finish`
   enroll a passkey for the person who is signed in, not for a break-glass
   account. Send `POST /api/dustpan/v1/break-glass/accounts` with the person
   and the passkey. Do not start the subject with the ID of a sign-in
   provider, for example `corp:`. After the account signs in, the server
   refuses a new provider with that ID:

    ```json
    {
      "subject": "break-glass:recovery",
      "displayName": "Recovery",
      "name": "recovery-key",
      "credential": "<base64url>",
      "publicKey": "<base64url>",
      "transports": ["usb"],
      "signCount": 0,
      "backupEligible": false
    }
    ```

   The credential ID and the public key are base64url without padding. The
   server refuses a public key that is not a COSE key of a supported
   algorithm with `400`. The
   `displayName` value can be empty. It has a maximum of 255 bytes. It can
   contain letters, digits, single spaces and the characters
   `. , ' - _ ( ) & @ + : # /`. It cannot start or end with a space. The
   server refuses a different value with `400`. The answer is `201` with the account and its passkeys. The route accepts the
   add when no working account exists, and it does not lower any count.

2. Give the account the role `site-administrator` on the installation with
   `POST /api/server/grants` and the body
   `{"subject":"principal:<id>","role":"site-administrator"}`. A break-glass account with a passkey but no
   administration grant signs in, but it cannot change anything. The working
   count includes only an account with a grant.

The add route writes the account and its passkey in one transaction. If the
add fails, the server stores nothing: make the request again. If the
grant request fails, retry it: the account has a passkey but no grant, and the
count does not include it.

The action `server:manage-principals` allows the add and the rotation. The
action `server:read-principals` allows the list. Both actions apply to the
installation object.

## List the accounts and the count

`GET /api/dustpan/v1/break-glass/accounts` returns each break-glass account with
its passkeys, and the live count:

```json
{
  "accounts": [{
    "id": "prn-...",
    "subject": "break-glass:recovery",
    "enabled": true,
    "passkeys": [],
    "lastTestAt": "2026-12-01T09:00:00Z",
    "testDueAt": "2026-12-31T09:00:00Z",
    "testDue": false
  }],
  "working": 1,
  "missing": 1,
  "floor": 2,
  "testPeriod": "720h0m0s"
}
```

`working` is the count of the working break-glass accounts at the request
time. `missing` is the count that the installation needs to reach `floor`,
and `0` at or above it. The count reads the rows at the request time, so an
account that stops working, by a suspended passkey or a revoked grant, leaves
the count without a write.

## Test each account

Sign in with each break-glass account at a regular interval, so that you know
that its passkey and its grant work before you need them. A test is a real
sign-in of the account with a reason, as in [Sign in and the alert](#sign-in-and-the-alert).
A refused sign-in is not a test.

The list of the accounts shows the state of the test of each account:

- `lastTestAt` is the time of the last sign-in of the account, or `null` when
  the account never signed in.
- `testDueAt` is the time at which the next test is due: the last sign-in, or
  the creation of the account when it never signed in, plus the test period.
- `testDue` is `true` when the time of the request is at or after
  `testDueAt`.

`testPeriod` on the list is the effective test period. The setting
`principal.breakGlassTestPeriod` holds it. Its default is `720h0m0s`
(30 days). It takes 24 hours to 1080 hours (45 days), as a Go duration in whole
seconds. `GET /api/dustpan/v1/settings` shows its effective value and the layer
that gave it. A change to a longer period needs a fresh sign-in.

When the server cannot read the sign-ins or the test period, the list answers
an error and shows no account. It never shows an account as tested, or a
default period in place of the stored one, without the read. An add of an
account that cannot read the test period stores no account.

## Rotate a passkey

`POST /api/dustpan/v1/break-glass/accounts/{id}/rotate` replaces one passkey of
an account with a new one. The rotation needs a recent sign-in. Make the new
passkey as in step 1 of [Add an account](#add-an-account). The body names
the old passkey and the new one:

```json
{
  "oldPasskey": "pky-...",
  "name": "next-key",
  "credential": "<base64url>",
  "publicKey": "<base64url>",
  "transports": ["usb"],
  "signCount": 0,
  "backupEligible": false
}
```

The server writes the new passkey, deletes the old one and writes the audit
entry in one database transaction. A failed write keeps the old passkey. Two
rotations of one account run one after the other, and the second rotation
sees the new passkey. An account that is not a break-glass account, or a
passkey that the account does not hold, answers `404` with the error code
`break-glass.not-found`. The answer of a change is `204`.

The rotation ends every session of the account. A person who rotates the passkey
of the own account signs in again with the new passkey.

## The session limit

A session of a break-glass account ends 1 hour after the sign-in. The limit is
absolute: no use of the session moves it, and it is shorter than the maximum
length of the session policy. The cookie of the session ends at the same time.
The sessions of other people keep the limits of the session policy.

The setting `session.breakGlassMaxLength` holds the limit. Its default is
`1h0m0s`. It takes 5 minutes to 12 hours, as a Go duration in whole seconds.
`GET /api/dustpan/v1/settings` shows its effective value and the layer that
gave it. A change to a longer limit needs a fresh sign-in.

When the server cannot read a valid value of the setting, it fails closed:

- Each request of a break-glass session answers 401 until the server can
  read the value again.
- A break-glass sign-in answers 503 with the error code
  `break-glass.limit-unavailable` and sets no session cookie.
- Each failed read writes one ERROR log line with the error.
- The first failed read of a 1-minute window writes one audit entry in the
  scope of the installation with the action
  `session:break-glass-limit-unread`, the object
  `setting:session.breakGlassMaxLength`, the kind `security` and the outcome
  `failure`. The server counts the later failed reads of the window, and the
  next entry gives the count in its reason, for example
  `...; 12 further failed reads in the last window were not recorded one by one`.
  At shutdown the server writes the counts that no entry gives yet.

The server never uses the default of 1 hour in place of a value that it
cannot read. The sessions of other people do not read the setting, so they
are not refused. To find the cause, read the setting with
`GET /api/dustpan/v1/settings`.

## The audit of each request

The server writes one audit entry for each request that a break-glass session
makes, before the request does any work. The entry is in the scope `@server`:

- `action`: `session:break-glass-request`.
- `subject`: the subject of the account.
- `object`: the session, with the ID of the account and the ID of the session.
- `reason`: the reason that the person typed at the sign-in. The client does
  not send it again, so the client cannot change it.
- `changes`: `method`, and `route`, the pattern of the route, for example
  `GET /api/dustpan/v1/settings`. The entry holds no value of the path or the
  query.
- `outcome`: `success` when the server accepted the session. It does not say
  that the request changed something. An action that the request makes writes
  its own entry, as for every other person.

To read the entries of a session, read the installation log and look for the
ID of the session. The notification `break-glass.used` gives this ID:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/audit/entries?organization=@server"
```

When the server cannot write the entry, it fails closed. The request answers
503 with the error code `break-glass.request-unrecorded` and a `Retry-After`
header, and it does no work. The server writes one ERROR log line and, when the
write failed, counts the failure in `dustpan_audit_append_failures_total`. Send the request again after
the wait. If it fails again, find the cause in the log of the server.

`POST /api/server/sign-out` does not need this entry, so a person can sign out
while the server cannot write the entries of the requests. The end of the
session writes its own entry with the action `session:sign-out` and the reason.
The server stores that entry together with the end of the session.

A session with no stored reason answers 401. Sign out, then sign in again with
a reason.

The server also records a request that it refuses because the session is not
valid: the session is past its limit, it ended, it has an old session
generation, the account is disabled, or the session has no reason. The entry
has the outcome `denied`, and its change `cause` gives the cause. A client can
repeat such a request, so the server writes the first entry of a 1-minute
window for each account and counts the others. The next entry gives the count
in the change `furtherRefusedRequests`. At shutdown the server writes the
counts that no entry gives yet.

These requests write no such entry:

- A request with a token. It does not use the session.
- A download with a signed URL. It does not use the session, and it writes its
  own entry.
- A request that the server refuses before it reads the session, for example a
  request from another site.
- The two requests of the sign-in. The sign-in writes its own entry and the
  alert.
- A request that the server refuses because it cannot read the limit of the
  session. It writes the entry `session:break-glass-limit-unread`.

A stream writes one entry at its start. It can go on after the end of the
session:

- The log of a job goes on for at most 10 minutes after its start.
- An export of the audit log goes on for at most 30 minutes after its start.
  The export does not check the session or the grants again.

A page of the console that refreshes its data makes a request each time, and
each one writes an entry. Close the console when you do not use it.

## No access token

A break-glass account has no access token. A token lives longer than the console
session and has no typed reason, so the account gets none:

- `POST /api/dustpan/v1/me/tokens` and
  `POST /api/dustpan/v1/me/tokens/{id}/rotate` answer 403 with the error code
  `break-glass.no-access-token`.
- The server refuses each request with a token that the account already has. The
  answer is 401, and the
  [entry of the refused token](audit-log.md#refused-access-token-entries) has the
  reason `break-glass account`.
- The server also refuses the next request of an update of the Pulumi CLI that
  such a token started before. This refusal has no audit entry. Changes in
  progress can finish without a record in the state.

The account can still list its tokens and revoke them. The list can show such a
token as active, because only its expiry or a revoke ends it.

### Use a CLI in an emergency

The Pulumi CLI and the OpenTofu CLI sign in with an access token, so a person
cannot use them as a break-glass account. When the emergency needs a CLI, make a
service principal for it in the console session. Its access has its own grant,
its own end time and its own audit entries. The steps need a role on the
installation that holds `server:manage-principals`,
`principal:manage-tokens` and `namespace:manage-access`, for example
`site-administrator`. The account must also hold each action that it gives.
Steps 2 and 3 need a recent sign-in: after more than 15 minutes, sign in again.

1. Make the service principal with `POST /api/server/principals`. The answer
   holds its `id`:

    ```json
    {"subject": "recovery-cli", "kind": "service"}
    ```

2. Give it a role on the namespace that you must repair, with an end time. Send
   `POST /api/server/namespaces/{namespace}/grants`:

    ```json
    {"subject": "principal:<id>", "role": "maintainer", "expiresAt": "<RFC 3339 time>"}
    ```

3. Make a token with the same end time. Send
   `POST /api/server/principals/{id}/tokens`. The answer shows the secret one
   time:

    ```json
    {"name": "recovery", "expiresAt": "<RFC 3339 time>"}
    ```

4. Use the token in the CLI. See [Access tokens](access-tokens.md).
5. After the work, disable the service principal with
   `POST /api/server/principals/{id}/disable`. Its token stops at once.

The token does not end with the console session. It ends at its end time, when
you disable the service principal, or when the break-glass account
[loses `principal:manage-tokens`](access-tokens.md#a-service-token-ends-when-its-maker-loses-access).
Always send `expiresAt`: without it, the token gets the default end time and the
grant has none.

The audit entries of steps 1 to 3 name the break-glass account. The entries of
the CLI name the service principal and the ID of the token, and the token names
its maker. Read them after the emergency.

### What stays after the session

A session of a break-glass account can make changes that stay. This list is not
complete. Read the audit log for the time of the session.

| Change | Result |
| --- | --- |
| An access token of the account | Refused |
| A password for the account | Refused |
| A link from a Git host account to the account | Refused |
| A new passkey for the account | Stays. Each sign-in with it needs a reason, writes the alert and has the session limit |
| A grant to the account | Stays, until its end time or a revoke. A person can use it only after a new break-glass sign-in. The server also reads it for a job, a trigger or a service token that the account made |
| A token of a service principal, a trust rule | Stays. It acts as the service principal, and never as the account |
| A job that the session starts | Acts as the account until the job ends |
| A trigger | Stays. It can start jobs after the session while the account keeps its grants |
| A sign-in or access of another person: a local user, a reset code, a grant, a group member, a sign-in provider | Stays. A sign-in of that person has no break-glass reason, alert or session limit |
| Another break-glass account | Stays. It has the same rules as this one |
| A join token of a runner, and the runner | The token ends after 7 days at most. The runner stays |
| A setting, for example the session limit | Stays |

Undo each change that the repair does not need.

## The alert after failed assertions

Each failed passkey response for a credential of a break-glass account counts
for that account. At 10 failures the server writes an alert to the
administrators, with the severity `warning`. One account gets at most one alert
in each hour. The alert is not a lock: the owner can sign in at once, and the
count blocks no one. The count is by account and not by credential, so it
needs no credential ID from the person who sends the response.

## The rule

The guard keeps one enabled account. The server refuses to disable or delete
the last enabled break-glass account. This applies to two requests:

- `POST /api/server/principals/{id}/disable`
- `DELETE /api/server/principals/{id}`

Both answer 409 with the error code `principal.no-working-break-glass` and
this message:

```text
The change leaves too few working break-glass accounts. Add or enable a working break-glass account, then try again. See the break-glass accounts guide.
```

The request changes nothing. The account stays enabled. Before the answer,
the server writes one audit entry in the scope `@server` with the outcome
`denied` and the reason `principal.no-working-break-glass`. When the server
cannot write this entry, it still answers 409 and logs the failure. This
refusal is one of the [code rules](../reference/code-rules.md) that no grant,
setting or administrator can change.

A disabled account does not count as a second account, because it cannot
sign in. The server checks the count in the same database transaction as the
write. When two administrators disable the last two accounts at the same time,
one request succeeds and the other answers 409.

## Other writes that the guard checks

The guard also checks the write that ends the grant of a working account:

- `DELETE /api/server/grants/{id}`, for a grant without a condition of the
  site administrator role or the account administrator role on the
  installation, or of the admin role on a namespace.
- `DELETE /api/server/groups/{id}/members/{principalId}` and
  `DELETE /api/server/groups/{id}`, when the group holds such a grant and a
  break-glass person is a member of the group.

The server refuses the revoke when it lowers the count of working accounts of
the scope and leaves fewer than two. It answers 409 with the error code
`principal.no-working-break-glass`, changes nothing, and writes one audit
entry with the outcome `failure` and the reason
`principal.no-working-break-glass`. A revoke that does not lower the count
works, also when the installation has fewer than two working accounts, so you
can recover. The revoke of any other grant runs no count. The server counts in
the same database transaction as the write.

The two group writes follow the same rule, with the same 409 answer and the
same error code. Their audit entry has the outcome `denied` and the reason
`principal.no-working-break-glass`. A group write that does not lower the count
works. To keep a break-glass account working when you change a group, give each
break-glass account a direct grant: the account then works without the group,
and the group write does not lower the count. A person of a namespace cannot be
a member of a group, so a group write never lowers the count of a namespace.

The delete of a passkey keeps the floor without a count: the server refuses to
delete the last live passkey of a break-glass account, so a delete never
lowers the count. To replace a passkey, add the new passkey first, then delete
the old one.

The guard does not count network reach. An IP allowlist can leave every
break-glass person outside while the count stays as it is. The way out is host
recovery.

## Disable one of two accounts

You can disable one break-glass account at any time, also when you suspect a
compromise of its credential. Do this while a second enabled account exists.
The disable works in maintenance mode, as every other revocation does. The
server writes an audit entry for it.

A disable writes a warning named `break-glass.disabled` to the server
outbox for the installation administrators. For a namespace account, the
namespace administrators get a copy in the namespace outbox. The notice gives
the account ID, the actor ID and the remaining working account count for that
scope. An enabled account without a passkey or the required grant does not
count as working.

If the server cannot store the notice, the disable fails. The account stays
enabled. At startup the server logs a warning if the principal store cannot
write the notice in the transaction of the change. Such a store refuses each
disable and each delete of a break-glass account.

A restore that reapplies a disable can send the warning again. Its
actor is `restore-replay`. Check the delivery history of the configured
[notification destination](../reference/notification-destinations-api.md#deliveries).
If a temporary administrator record belongs to a break-glass account,
expiry sends the warning only when it disables the account. The actor is
the service principal for temporary administrator expiry. The audit entry
keeps the subject of the sweep or the host command. A failed notice write
rolls back the expiry transaction. The expired credential still cannot
sign in. The next use or sweep can retry the expiry.

The caller must hold every action that the grants of the account give, as
for every other principal. A caller that does not hold them gets 403.

## Delete one of two accounts

The delete of a break-glass account follows the same rule as the disable: the
server refuses it when it would take the last enabled account of its scope. Delete
an installation account with `DELETE /api/server/principals/{id}`. Delete a
namespace account with the same route, or with
`DELETE /api/server/namespaces/{namespace}/principals/{id}`. The namespace
route answers 404 for an account of another namespace.

A delete writes a warning named `break-glass.deleted` to the server outbox for
the installation administrators. For a namespace account, the namespace
administrators get a copy in the namespace outbox. The notice has the same
shape as the disable warning: the account ID, the actor ID, the time in the
attribute `deleted.at`, and the remaining working account count for that
scope. The server stores the delete, its audit entry and the warning together
or not at all. If the server cannot store the warning, the delete fails, the account
stays, and the answer is 500 with the code `principal.break-glass-notice-failed`.

Maintenance mode refuses the delete of a break-glass account with 503 and the
code `maintenance.in-maintenance`. The audit log records the refused delete.
To take a break-glass account out of use in maintenance mode, disable it with
`POST /api/server/principals/{id}/disable`. A restore never replays a delete.

## Replace the last account

This is the upgrade path for a break-glass account.

1. Make the second break-glass account before you disable the first.
2. Check that the second account can sign in.
3. Disable the first account.

The enable of a disabled account is not a revocation. It stays refused with
503 in maintenance mode.

## Other paths

The inactivity disable never disables a break-glass account. The sweep writes
one audit entry for each break-glass account that it skips in a run. A run
that skips none writes no entry. Each entry is in the scope `@server`, with
the reason `break-glass account is exempt`. The entry names the account, so the
audit log shows why the account stayed enabled. If a restored temporary
administrator record names the last enabled break-glass account in its
scope, expiry ends the temporary record and keeps the account enabled.
The server records the refusal and sends no disable warning.

A restore applies again the disables that you made in maintenance mode.
This can disable more accounts than the backup allows, for example when you
add a third account after the backup and then disable the first two. The
restore keeps the last enabled break-glass account of the restored data
enabled. It skips the disable that would leave none, and it writes an audit
entry in the scope `@server` with the action `maintenance:replay-revocation`,
the outcome `denied` and the reason `principal.no-working-break-glass`. Read
this entry after a restore, then disable the account again when a second
account exists.

A restore also counts the working break-glass accounts before and after it.
A working account is a local person of the installation that is enabled and
not deleted, has a passkey that is not suspended, and holds a current grant
without a condition of `site-administrator` or `account-administrator` on the
installation, directly or through a group. The restore stops with the code
`principal.no-working-break-glass` when it lowers this count and leaves fewer
than two working break-glass accounts. A restore that does not lower the count
continues, also when the count is below two.

A break-glass account has no password, and no request of the API can give
it one. A restore writes the rows of the backup, so it checks this rule too.
The restore stops with the code `principal.break-glass-password` and changes
nothing when the restored data holds a break-glass account with a local
password. The command `opendustpan restore` then asks for a backup that
holds no such account.
