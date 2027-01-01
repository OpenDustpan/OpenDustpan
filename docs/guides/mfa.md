# Ask for a second factor after a password

This guide shows how to turn on built-in MFA, how a person signs in with a
password and a passkey, and what to check before you require MFA for everyone.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

Built-in MFA applies to each password sign-in: a local user, and a person of an
LDAP directory. A sign-in through an OpenID, OAuth 2.0 or trusted header
provider does not change. The provider asks for its own factors. A sign-in with
a passkey alone does not change either, because a passkey has two factors.

## What you need

- A server with a public URL, so that a person can add a passkey. See
  [Add and remove a passkey](passkeys.md).
- The action `server:manage-settings`. The `site-administrator` role holds it.
- The bootstrap admin token or another token of an administrator, in `$TOKEN`.

A person can add a [passkey](passkeys.md) or an authenticator app. See the
[TOTP factor API](../reference/totp-factor-api.md). The sign-in also takes a
recovery code, but no route makes the recovery codes yet.

## When the server asks

| Setting | Default | Effect |
| --- | --- | --- |
| `mfa.enabled` | `false` | Turns built-in MFA on or off. |
| `mfa.requireForAll` | `false` | Each password sign-in needs a second factor. This version refuses `true`. |
| `mfa.enrollmentGraceDays` | `0` | No effect in this version. It is for the days in which a person can add a first factor. |
| `mfa.enrollmentCodeLife` | `1h0m0s` | The life of a new enrollment code. See [Enrollment codes API](../reference/enrollment-codes-api.md). |

While `mfa.enabled` is `true`, a password sign-in needs a second factor in each
of these cases:

- The person has a factor.
- The installation has an identity provider or an LDAP provider, and
  `signIn.localPassword.enabled` is `"true"`. This version refuses that value
  while `mfa.enabled` is `true`. See
  [Before you use MFA next to an identity provider](#before-you-use-mfa-next-to-an-identity-provider).

In each other case, the password gives a session. While `mfa.enabled` is
`false`, a local password next to an identity provider answers `403` with
`local-user.second-factor-required`.

## Turn built-in MFA on

Read the settings, and note the `ETag` header:

```sh
curl -si -H "Authorization: Bearer $TOKEN" \
  https://dustpan.example.com/api/dustpan/v1/settings
```

Put the `ETag` value in `If-Match`. Send a new random `Idempotency-Key` with
each change:

```sh
curl -si -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/merge-patch+json" \
  -H 'If-Match: "3"' -H "Idempotency-Key: $(uuidgen)" \
  -d '{"mfa.enabled":true}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

The change applies at once, with no restart. A change back to `false` can make
the installation less secure. With `freshAuthEnabled` on, it needs a fresh
sign-in.

## Before you use MFA next to an identity provider

Next to an identity provider, each local password needs a second factor. A
person with no factor could not sign in, and could not add a first factor
either, because that needs a session. So this version refuses `mfa.enabled` at
`true` together with `signIn.localPassword.enabled` at `"true"`:

- The settings API answers `400` with the reason, for each order of the changes.
- The server does not start when a static value makes the two values `true`.
- When the two values are in the database, for example after a restore, the
  server starts and writes a warning to the log. Next to an identity provider, a
  person with a local or LDAP password and no factor cannot sign in until you
  change one of the two values.

The rule applies also with no identity provider, because you can add one later.
Without a value of its own, `signIn.localPassword.enabled` is on when the
installation has no identity provider, and off when it has one. So with
`mfa.enabled` on, local users sign in with a password until you add an identity
provider. Ask each local user to add a passkey before you add it: the passkey
sign-in stays on.

A person adds an authenticator app only while `mfa.enabled` is `true`. So turn
built-in MFA on first, let each person add a factor, and then add the identity
provider.

The setting `mfa.requireForAll` gives the same condition to each person with a
password. This version refuses the value `true`, in the settings API and at the
start, because a person with no factor cannot enroll one at the sign-in yet.

## Sign in with a password and a passkey

The browser gives the password:

```sh
curl -si -c pending.txt -X POST -H "Content-Type: application/json" \
  -d '{"userName":"alice","password":"<password>"}' \
  https://dustpan.example.com/api/dustpan/v1/sign-in/password
```

The answer is `202` with the cookie `__Host-dustpan_pending` and no session
cookie. A `204` means that the sign-in needs no second factor. The pending
sign-in lives 5 minutes and gives no access.

Start the passkey ceremony with the pending cookie:

```sh
curl -s -b pending.txt -X POST \
  https://dustpan.example.com/api/dustpan/v1/sign-in/second-factor/passkey-options
```

The browser gives the options to `navigator.credentials.get`. Then it sends the
response of the authenticator to `POST /api/dustpan/v1/sign-in/second-factor`:

```json
{ "method": "passkey", "response": { "id": "...", "type": "public-key" } }
```

The answer is `204` with the session cookie. It also removes the pending cookie.
The [Passkeys API](../reference/passkeys-api.md#give-the-second-factor) lists
the methods and the answers.

A passkey or a TOTP code after the password gives a fresh step. A recovery code
signs the person in, but gives no fresh step.

While built-in MFA and `freshAuthEnabled` are on, a new access token and the
reveal of a secret need this fresh step. For a person with a second factor, a
session that started with a password alone gets 403 with
`mfa.fresh-step-required` and the path of a new sign-in. The step lasts for the
window of the session policy. The browser holds its proof in a cookie of 5
minutes. Only a request to `/api/server/` or `/api/dustpan/v1/` in the last
minute of the cookie renews it. So a reveal can ask for a new sign-in before the
window ends.

## Limits

- 10 wrong factors in a row lock every factor of the person for 30 minutes. The
  count holds for each kind of factor and for every pending sign-in, and only a
  session clears it. A sign-in with a passkey alone still works.
- The lock sends the notification `sign-in.locked` to the administrators. The
  notification also names the person as a recipient, but the server cannot
  deliver a notification to one person yet. Each attempt comes after a correct
  password, so another person can know the password. Change it. An administrator
  can end the lock of a local user
  ([Lockout by user name](local-users.md#lockout-by-user-name)).
- A change of the sign-in settings does not end a pending sign-in, so a person
  who gave the password before the change can finish it for up to 5 minutes. To
  end it at once, end the sessions of the person.
- Each refusal also counts for the source address, in the same budget as a
  wrong password.
- The server clears the failed passwords of a person only after the second
  factor. So after 10 passwords in a row with no second factor, the server
  locks the user name for that source, also when the passwords are correct.

## Read the audit log

| Action | Meaning |
| --- | --- |
| `sign-in.second-factor-asked` | A correct password waits for its second factor. |
| `sign-in.second-factor-refused` | A second factor gave no session. The entry names the cause. |
| `passkey.ceremony-refused` | A passkey gave no session. The entry names the passkey and the cause, and not always the person. |
| `sign-in.name-locked` with the scope `factor` | 10 wrong factors locked the factors of the person. |
| `session:sign-in` | The session started. The change `secondFactor` names the factor. |

An entry `sign-in.second-factor-asked` with no `session:sign-in` after it can
mean that another person knows the password. Reset the password
([Local users](local-users.md)).

## After a restore

A backup does not hold the recovery codes. A restore
that replaces the access tables removes the recovery codes, and each person then
makes new codes. It also replaces the passkeys and the settings with the ones of
the backup.

After the restore, read the setting `mfa.enabled` and set it again if it
changed. A backup from before you turned built-in MFA on
turns it off, and a password alone then gives a session. See
[Backup, restore and upgrade](backup-restore-upgrade.md).

## If a sign-in fails

| Answer | Cause | What to do |
| --- | --- | --- |
| `401` `mfa.second-factor-failed` | The factor is wrong, the pending sign-in is over, or the factors are locked. The audit log has the cause. | Sign in again with the password. |
| `403` `sign-in.other-site` | The request comes from another site. | Open the server at its public URL. |
| `415` `request.content-type-unsupported` | The request has the wrong media type. | Send the second factor as `application/json`. |
| `403` `local-user.second-factor-required` | An identity provider exists, and `mfa.enabled` is `false`. | Set `mfa.enabled` to `true`. |
| `429` | The source address used its budget. | Wait for the time in `Retry-After`. |
| `503` `mfa.unavailable` | The server cannot read a policy, a factor or a store. It gives no session. | Read the server log, then try again. |
