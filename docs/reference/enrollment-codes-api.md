# Enrollment codes API

An enrollment code lets a person with no factor add the first one. An
administrator issues it and gives it to the person. The server shows the code
one time, and keeps only its hash.

The person uses the code to [enroll a TOTP factor](totp-factor-api.md#enroll)
or [register a first passkey](passkeys-api.md#the-first-factor).

The paths of the API start with `/api/dustpan/v1`.

## Paths

| Method and path | Fresh sign-in | Answer |
| --- | --- | --- |
| `POST /principals/{principal}/enrollment-codes` | Yes | 201 with the code |
| `GET /principals/{principal}/enrollment-codes` | No | 200 with the open code, without its text |
| `DELETE /principals/{principal}/enrollment-codes/{code}` | No | 204 with no body |

Each route needs the action `principal:issue-enrollment-code` on the
installation. The roles `site-administrator` and `account-administrator` hold
it. The issue needs a console session with a fresh step, so an access token gets
403 with `mfa.fresh-step-required`. An access token can show and revoke a code. The setting `freshAuthEnabled` does not
change this rule.

The routes are present only when the server has a console sign-in, settings and
a store that keeps the codes.

## Issue a code

The body has one field, `reason`: 1 to 500 characters of printable text. The audit
log keeps it.

```json
{ "reason": "new laptop" }
```

The answer holds the code:

```json
{
  "code": "ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YA",
  "id": "enc-...",
  "principal": "prn-...",
  "createdAt": "2026-12-22T09:00:00Z",
  "expiresAt": "2026-12-22T10:00:00Z",
  "createdBy": "prn-...",
  "reason": "new laptop"
}
```

- A code works one time, and only for this person.
- A person has at most one open code. A new code ends the old one.
- You cannot issue a code for your own account. Another administrator must do
  it.
- A disabled person, a break-glass account and the demo person of
  `opendustpan dev --demo` get no code. If you disable a
  person who has an open code, revoke the code. Else the code works again when
  you enable the person before the code ends.
- Your grants must cover each grant of the person.

The setting `mfa.enrollmentCodeLife` gives the life of a new code. The default
is `1h0m0s`. The value is a duration from `10m` to `168h`. A change does not
change a code that is open.

## Errors

| Status | Error code | Cause |
| --- | --- | --- |
| 400 | `mfa.enrollment-code-invalid` | The body has no valid reason, the ID names no person, or the person is disabled, is a break-glass account or is the demo person. |
| 403 | `mfa.fresh-step-required` | The issue has no fresh step. |
| 403 | `local-user.outside-reach` | Your grants do not cover each grant of the person. |
| 404 | `mfa.enrollment-code-not-found` | The principal ID has the wrong format or the person has no open code with this ID. |
| 503 | `mfa.unavailable` | A store cannot answer. |

A caller without the action, and a caller who names their own account, get 403.

## Audit entries

| Action | When |
| --- | --- |
| `enrollment-code.issued` | An administrator issued a code. The entry has the reason and the end of the life. |
| `enrollment-code.used` | The person used a code to enroll a factor. |
| `enrollment-code.revoked` | An administrator revoked a code, a new code replaced it, or a change of factor ended it. |
| `enrollment-code.expired` | The server deleted a code whose life ended. |
| `enrollment-code.refused` | The server refused a request. |

No entry holds the code.
