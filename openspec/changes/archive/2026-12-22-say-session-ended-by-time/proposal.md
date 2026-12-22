Issue: #5859.

## Why

Persona: a developer who works in the console with a form open.

The server answers one same 401 after a sign-out, after the maximum length of a session and after a time with no use. The console keeps the text that a person typed when a session ends by time, and removes it after a sign-out. It cannot tell the two apart when nobody used the session, so it removes the text.

The path of the person:

1. The person types in a form and leaves for longer than the idle limit.
2. The console sends a request. The server answers 401 with `errorCode` `session.ended-by-time`.
3. The console keeps the text and asks for a new sign-in.

Errors the person may hit:

| Error | What the answer says | What helps |
| --- | --- | --- |
| The session ended only because of its idle limit or its maximum length | 401 `unauthenticated`, code `session.ended-by-time` | sign in again; the console keeps the text |
| Any other cause, for example a sign-out | 401 `unauthenticated`, code `auth.unauthenticated` | sign in again |

## What changes

- A 401 for a session that ended only by time has the code `session.ended-by-time`, on each API that takes the session cookie. The status and the message stay.
- Each other cause keeps the code `auth.unauthenticated` and one same body, also when the session is past its time too.

Out of scope: the change of the console.

## What main already does

- The session service finds the cause and drops it. (`pkg/session/service.go (Authenticate)`) Proof: `rg -n 'ended-by-time' internal pkg` gives no line on main.
- The console can prove the maximum length from `expiresAt`. (`GET /api/server/session`)

## ADR check

- **ADR 276** (owner, decisions 1 to 6, 9 and 10; changed by none): each error answer has a code of the catalog. This change adds one code.
- **ADR 297** decision 2 (owner direction; changed by ADR 301, 333 and 420, and none of them changes this line): "The request fails closed with `401`". It names no code and no text. The request still fails closed with 401.
- **ADR 69** decision 4 (changed by ADR 297): the idle limit and the maximum length stay as they are.
- **ADR 250**: each layer has its own hostile test. See the design.

## Open questions

Open questions: none.

Considered and answered:

- Does the code tell an attacker something? Only a caller with the secret of the session gets it. It says that the session was good, that nobody revoked it, that the owner is active and that the credentials of the owner did not change. A person who holds an old secret can ask again and see when one of these changes. The secret still authenticates nothing.
- What about a session that a restore brings back? The server knows the last use from the backup only, so an old row can read as ended by time. The restore applies each revocation again, so a revoked session keeps the plain answer. The lead accepted this on 2026-12-22.
- Why no other status? The clients of each API read 401 as "sign in again".
