Issue: #4069.

## Why

Persona: a developer who signs in to the console through an identity provider.

A sign-in takes two requests: the start and the callback. On main the server keeps the request between them in the table `sign_in_requests`. The owner decided that no table holds the state of a sign-in (ADR 297, "The short state of a sign-in is in sealed cookies"). The SAML sign-in (issue 4069) needs the sealed cookie first, because its request ID goes into it.

The path of the person does not change:

1. The console opens `GET /api/server/sign-in/{provider}?return=/console`. The server seals the request into `__Host-dustpan_signin` and redirects.
2. The identity provider sends the browser to the callback. The server opens the cookie, checks it and signs the person in.

Errors the person may hit:

| Error | What the answer says | What helps |
| --- | --- | --- |
| The cookie is missing, changed or expired, or the state does not match | 400 `sign-in failed: start the sign-in again` | start the sign-in again from the console |
| Too many sign-ins wait for the identity provider on this server | 503 `too many sign-ins wait for the identity provider: start the sign-in again in 5 seconds` | start the sign-in again |
| The return path is too long | 400 `return path is not a path of this server of at most 1024 bytes` | a shorter `return` |

## What changes

- The start seals the request with `session.StateSealer`, and the callback opens it. `SignIn` gets the required field `StateSealer`.
- The table `sign_in_requests`, its three store methods, and its backup and dev-data code go away. The schedule `signin-prune` stays. It now deletes the ended records of used sign-in responses (`used_tickets`), which had no prune.
- A return path has at most 1024 bytes. The limit was 2048, and a sealed value that long does not fit in a cookie.

Out of scope: the refresh key of ADR 297 decision 3. The field `RefreshKey` of the cookie stays empty until the refresh route exists.

## What main already does

- `RingStateSealer` seals and opens a `session.RequestClaims`, with its conformance suite, and has no caller outside of tests. (`internal/sessionkeysvc/sealer.go (SealRequest)`) Proof: `rg -n 'StateSealer\(\)' internal pkg --glob '!*_test.go' --glob '!internal/sessionkeysvc/**'` gives no line.
- The callback compares the state with the cookie, then takes the stored request once. (`internal/api/server/signin.go (parseCallback)`)

## ADR check

- **ADR 297** (owner direction; changed by ADR 301, 333 and 420, and none of them changes these lines). "**Decision of the owner: (b).** The sign-in request cookie is `__Host-dustpan_signin` with `SameSite=Lax`." "The callback compares the digest of the `state` query parameter with it in constant time, and refuses a difference." "No table holds the state of a sign-in." This change does these three things.
- ADR 297 states the cost: "a copy of the sign-in request cookie can start a callback again inside its 10 minutes (the identity provider still gives each code once)". This change makes the cost smaller: each server remembers the used states in memory and sends no second token request. On another server, or after a restart, the cost stays as ADR 297 states it.
- ADR 297 decision "No replica keeps a cache of proof IDs" is about the `jti` of a proof at the refresh. The memory of used states is another value on another route, so it does not conflict.
- **ADR 250**: each layer has its own hostile test. See the design.

## Open questions

Open questions: none.

Considered and answered:

- Is a copy of the cookie and of the callback URL a way in? No. The same server refuses the state, and the provider accepts a code once. CAS records each used ticket, and SAML gets a record of used assertions.
- Does a row of the old table need a conversion? No. No tag shipped the table.
- What replaces the prune of the requests? Nothing, because no request is stored. The schedule keeps its name and prunes the used sign-in responses.
