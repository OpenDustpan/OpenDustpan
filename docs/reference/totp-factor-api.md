# TOTP factor API

A person can add an authenticator app as a second factor. The app shows a new
code of 6 digits every 30 seconds. This page describes the routes that add,
list and remove the factor.

The paths of the API start with `/api/dustpan/v1`.

## Paths

| Method and path | Answer |
| --- | --- |
| `POST /me/factors/totp/enroll` | 201 with the secret of a pending factor |
| `POST /me/factors/totp/{id}/confirm` | 204, and the factor is active |
| `GET /me/factors` | 200 with the passkeys and the active TOTP factor of the caller |
| `DELETE /me/factors/totp/{id}` | 204, and the factor is gone |

The `GET` needs the action `caller:read`, and each other route needs
`caller:manage-sign-in`. Every person who signs in holds both with no grant. Each route needs the console session of a person.
A request with an access token gets 403 with `mfa.fresh-step-required` for
`DELETE` and `mfa.session-required` for the other routes.

The routes are present only when the server has a console sign-in, settings and
a store that keeps the factors.

## Before you start

The setting `mfa.enabled` must be `true`. While it is `false`, a code of the app
gives no fresh step. A person whose only factor is an app could then change no
factor again. So the server refuses each enroll and each confirm.

When an administrator sets `mfa.enabled` back to `false`, a person with only an
app keeps the factor, but gets no fresh step from it. To let the person change
the factor again, set `mfa.enabled` to `true`.

A break-glass account cannot have a TOTP factor. It signs in with its passkey
only. The demo person of `opendustpan dev --demo` cannot have one either.

## Enroll

The server needs one proof before it gives a secret:

- A fresh step of the session, as for a passkey. Send `{}`. A new password
  sign-in of a person with no factor is a fresh step only when
  `mfa.requireForAll` is `false` and the installation has no identity provider.
- An enrollment code, when the person has no factor yet:

```json
{ "enrollmentCode": "ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YA" }
```

An administrator issues the code: see the
[Enrollment codes API](enrollment-codes-api.md). A person who has a factor
cannot use a code instead of the fresh step.

The answer holds the secret. The server shows it one time:

```json
{
  "id": "tot-...",
  "secret": "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
  "uri": "otpauth://totp/OpenDustpan:Alice?issuer=OpenDustpan&secret=...",
  "expiresAt": "2026-12-22T09:10:00Z"
}
```

Give the `uri` to the app as a QR code, or type the `secret`. The factor is
pending for 10 minutes and does nothing before the confirm. A new enroll
replaces a pending factor. A new password, a change of another factor or a
sign-out of all sessions ends the pending factor. An active factor stays
until the confirm.

## Confirm

Send the code that the app shows now:

```json
{ "code": "123456" }
```

The confirm makes the factor active and replaces an earlier TOTP factor. It
ends an open enrollment code of the person. It ends every session of the
person. The browser that sent the request gets a new session
cookie. This session has no fresh step. The code of the confirm does not work
again at a sign-in, so wait for the next code.

## List

The list holds no secret. A pending factor is not in the list. `suspended` is
`true` for a factor that the server refuses:

```json
{
  "factors": [
    { "id": "pky-...", "kind": "passkey", "name": "Laptop", "suspended": false },
    { "id": "tot-...", "kind": "totp", "name": "", "suspended": false }
  ]
}
```

To remove a passkey, use `DELETE /me/passkeys/{id}`.

## Remove

The remove needs a fresh step of the session, also when `freshAuthEnabled` is
off. An enrollment code is not enough. The remove ends an open enrollment code
of the person. It also ends every session of the
person, and the browser that sent the request gets a new session cookie. This
session has no fresh step.

A person who removes the last factor needs a new enrollment code, or a sign-in
that gives a fresh step, to add the next one.

## Errors

| Status | Error code | Cause |
| --- | --- | --- |
| 400 | `mfa.factor-invalid` | The body is not valid, or the person is a break-glass account. |
| 403 | `mfa.fresh-step-required` | The request has no fresh step and no enrollment code, or the sign-in ended. |
| 403 | `mfa.second-factor-failed` | The code is wrong or expired, the ID names no pending factor of the person, or the factors are locked. |
| 403 | `mfa.session-required` | The request has no console session of a person. |
| 404 | `mfa.factor-not-found` | The ID names no active TOTP factor of the caller. |
| 409 | `local-user.demo-fixed` | The person is the demo person of `opendustpan dev --demo`. |
| 409 | `mfa.off` | The setting `mfa.enabled` is `false`. |
| 503 | `mfa.unavailable` | A store cannot answer. |

Each code counts as one attempt in the lock of the factors, also a correct one.
10 attempts with no full sign-in lock every factor of the person for 30 minutes.

## Audit entries

| Action | When |
| --- | --- |
| `totp.enrolled` | The server made a pending factor. |
| `totp.confirmed` | The first code made the factor active. |
| `totp.removed` | The person removed the factor. The entry names it. |
| `totp.refused` | The server refused a request. The entry has the reason. |

No entry holds a code or a secret.
