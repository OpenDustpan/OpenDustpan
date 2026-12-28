## Context

Break-glass sign-in is the last-resort path when the identity provider is lost. The change makes misuse visible and short-lived.

## Decisions

Main keeps stored sessions (`pkg/session/store.go`), not the sealed cookies of ADR 297. Decisions 1, 3, 7, 8 and 9 follow main: the stored session holds the reason, and the session read of each request reads it. Decisions 2, 4 and 6 are on main. Decision 5 uses the column `principals.last_sign_in_at_ms`, which the session create writes. The test period follows ADR 70 decision 26: 30 days by default, a setting of at most 45 days.

1. **One method reads the stored reason.** `Session.BreakGlassReason` gives the reason only when the audit log accepts it. It rejects an empty reason, an over-long reason, any control character, DEL and a line or paragraph separator. The limit of the session comes from the setting at each request, so no stored expiry exists that a client or a row could lengthen.
2. **Limit is a setting.** The session limit is a key of the generic settings API. It follows the range, default and shorter-of rule of the temporary administrator session limit.
3. **Reason with the stored session.** The stored session holds the reason of the sign-in. A client never sends it again after the sign-in, so a client cannot change it.
4. **Generation read at each request.** The session check reads the session generation of the principal and denies an older cookie. 
5. **Last test in the sign-in transaction.** The last test is the last sign-in, which the session create writes in the same transaction as the alert entry. The list of the break-glass accounts derives the flag from the injected clock and the setting `principal.breakGlassTestPeriod`, and from the creation time when no test exists.
6. **Assertion first.** The passkey assertion is checked before the reason. A failed assertion writes nothing.
7. **Fail closed per request, with one exempt route.** A failed per-request audit write fails the request with 503 and the code `break-glass.request-unrecorded`. Only the sign-out is exempt. It writes its own entry, with the reason, in the transaction that ends the session.
8. **One place for every adapter.** `sessionauth.Checker` is the only code that turns a session cookie into a principal, for the server, Pulumi, TFE, inventory, jobs, context and every other adapter. `Sessions.Authenticate` takes the facts of the request as an argument and writes the entry before it answers, so an adapter cannot get a principal of a break-glass session with no entry. A new adapter gets the audit with no code of its own. The exemption is a scope of the route table of the server adapter, `ScopeSignOut`, so the default of a new route is the audit.
9. **A refused session leaves a bounded entry.** A request of a break-glass session that is past its limit, ended, of an old generation, disabled or without a reason answers 401 and leaves an entry with the outcome `denied`. The holder of an ended secret can repeat such a request for ever, so the first one of a 1-minute window for each account writes an entry, and the next entry carries the count of the others. An accepted request always writes its own entry. An unread session limit keeps its own entry, `session:break-glass-limit-unread`.

What each kind of route does:

| Route | Behavior |
| --- | --- |
| Each route that takes the session cookie | One entry before the work. A failed write answers 503. |
| `POST /api/server/sign-out` | No entry of the request. The end of the session writes `session:sign-out` with the reason. |
| `GET /api/dustpan/v1/capabilities` (public) | It reads a session when the request has one. That request has an entry, or 503. |
| The two sign-in requests | No session exists yet. The sign-in writes its own entry and the alert. |
| The refresh route | Main serves none. A refresh that authenticates through the checker gets the entry. |
| Streaming routes: the log of a job and the export of the audit log | The entry comes before the first byte, and one entry stands for the whole stream. A stream that is open at the end of the session can go on until its own limit: 10 minutes for the log of a job, 30 minutes for the export. The log of a job checks the grants of the account at each poll, but not the session. The export checks neither again, and sends only the entries up to the last sequence at its start. |
| Pollers | Each poll is a request and writes an entry. The session limit bounds the time, not the count. |
| Routes with another credential (runner protocol, HTTP state backend, webhooks) | They do not read the session cookie. |

A request that fails the check of the site or the CSRF value stops before the server reads the session, so it has no entry: the server does not know yet whose session it is.

## Structure

`pkg/session/breakglassrequest.go` holds the check of the reason, the entry and the refusal. `pkg/dustpan/breakglassrequests.go` writes the entries to the audit log and bounds the refused ones. `Match.RequestRecorded` tells the checker that the entry exists.

## Risks

- A crash after the commit can lose the WARN line, and the audit entry stays.
- Clock skew between server processes can end a session early or late. The expiry bound limits the error.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | `Session.Validate` refuses a hostile reason before a store keeps it, and the column has a length check. | Store a session with a 501-character reason, a DEL, U+2028, CR LF and bytes that are not UTF-8. Each gives `ErrInvalid` and no session. |
| service | `Sessions.Authenticate` writes the entry before it gives a principal. It denies a session with no valid reason, and an expired, ended or old-generation session. | Fail the audit write, remove the recorder, give a hostile method and route, and store no reason. Each gives no session and no recorded use. |
| HTTP handler | `sessionauth.Checker` refuses a break-glass session that the service did not mark as recorded. | Give the checker a match with no mark and confirm no principal. Send a request to each route with a failed audit write and confirm 503. |

## Diagrams

Today: `POST /api/dustpan/v1/sign-in/passkey/finish` on main (from the route table and the handler body, route row internal/api/server/passkeysignin.go:122, handler internal/api/server/passkeysignin.go:231).

```mermaid
sequenceDiagram
participant C as Client
participant R as POST route
participant H as finishPasskeySignIn
participant AZ as Authorizer
participant FpasskeyFai as passkeyFailures
participant FpasskeySig as passkeySignIn
C->>R: POST /api/dustpan/v1/sign-in/passkey/finish
R->>AZ: no action (ScopePublic)
R->>H: finishPasskeySignIn
H->>FpasskeyFai: Fail
H->>FpasskeySig: FinishSignIn
H-->>C: answer
```

Today: `POST /api/dustpan/v1/sign-in/passkey/begin` on main (from the route table and the handler body, route row internal/api/server/passkeysignin.go:118, handler internal/api/server/passkeysignin.go:191).

```mermaid
sequenceDiagram
participant C as Client
participant R as POST route
participant H as beginPasskeySignIn
participant AZ as Authorizer
participant FpasskeyBeg as passkeyBegins
participant FpasskeySig as passkeySignIn
C->>R: POST /api/dustpan/v1/sign-in/passkey/begin
R->>AZ: no action (ScopePublic)
R->>H: beginPasskeySignIn
H->>FpasskeyBeg: Fail
H->>FpasskeySig: BeginAssertion
H-->>C: answer
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/session]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Added latency of the per-request audit write | 50 | ms at the 99th percentile | each request of a break-glass session |
| Reason length | 500 | characters at most | one break-glass sign-in |
| Test period | 30 by default, 45 at most | days | each break-glass account |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Client[Untrusted client]
 B[Browser or API client]
 end
 subgraph Server[Server process]
 H[HTTP handler]
 S[Sign-in service]
 C[Session checker]
 end
 subgraph Data[Stores]
 DB[(SQL store with audit log)]
 end
 B -->|passkey assertion and reason| H
 H --> S
 S -->|alert entry, last test| DB
 B -->|cookie on each request| C
 C -->|audit entry| DB
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Untrusted client to server process | S | An attacker replays or forges a passkey assertion to get a break-glass session. | boundary check | The handler checks the passkey assertion before it reads the reason. | Send a bad assertion with a valid reason and confirm refusal, no alert and no cookie. |
| Untrusted client to server process | S | An attacker replays or forges a passkey assertion to get a break-glass session. | encode or contain | The assertion challenge is bound to one pending sign-in cookie and is used once. | Replay a used assertion against a new pending sign-in and confirm refusal. |
| Untrusted client to server process | S | An attacker replays or forges a passkey assertion to get a break-glass session. | limit | The sign-in routes keep their rate limits by client address. | Send repeated bad assertions from one address and confirm the limit refuses further tries. |
| Untrusted client to server process | S | An attacker replays or forges a passkey assertion to get a break-glass session. | authorize at point of use | The service issues a session only for a principal that is a break-glass account with a valid credential. | Present a valid passkey of an ordinary person on the break-glass path and confirm no break-glass session. |
| Untrusted client to server process | S | An attacker replays or forges a passkey assertion to get a break-glass session. | fail closed | An unknown or failed assertion gives refusal and no session. | Replay a used assertion and confirm refusal. |
| Untrusted client to server process | T | An attacker changes the cookie to lengthen the session or change the reason. | boundary check | The cookie must have the form of a session secret, and a stored session must have its digest. | Flip one byte of the cookie and confirm 401. |
| Untrusted client to server process | T | An attacker changes the cookie to lengthen the session or change the reason. | encode or contain | The times and the reason live only in the stored session, never in a cookie or header. | Send a plain cookie with an expiry and a reason and confirm 401. |
| Untrusted client to server process | T | An attacker changes the cookie to lengthen the session or change the reason. | limit | The server computes the end from the stored start and the setting at each request. | Send a request after the limit and confirm 401 with an audit entry. |
| Untrusted client to server process | T | An attacker changes the cookie to lengthen the session or change the reason. | authorize at point of use | Each request checks the session generation of the principal, so a copy of an old cookie gives no access. | Replay an old-generation cookie and confirm 401. |
| Untrusted client to server process | T | An attacker changes the cookie to lengthen the session or change the reason. | fail closed | A stored session with no valid reason is denied. | Store a session with an empty reason and confirm 401. |
| Untrusted client to server process | T | A reason with CR, LF or a control character forges a log or audit line. | boundary check | The adapter refuses a reason with a control character, DEL or a line separator before any write. | Sign in with CR LF and U+2028 in the reason and confirm refusal. |
| Untrusted client to server process | T | A reason with CR, LF or a control character forges a log or audit line. | encode or contain | The WARN line removes CR and LF, and audit values are stored as data, not as lines. | Call the log writer with CR LF in the reason and confirm one log line. |
| Untrusted client to server process | T | A reason with CR, LF or a control character forges a log or audit line. | limit | The reason has at most 500 characters. | Send 501 characters and confirm refusal. |
| Untrusted client to server process | T | A reason with CR, LF or a control character forges a log or audit line. | authorize at point of use | Only the sign-in service writes the reason, after the assertion passes. | Send a reason with no assertion and confirm no audit entry. |
| Untrusted client to server process | T | A reason with CR, LF or a control character forges a log or audit line. | fail closed | `Session.Validate` returns an error for any hostile reason, and the sign-in then ends with no session. | Store a session with each hostile value and confirm an error. |
| Server process to SQL store | R | A break-glass session acts with no record. | boundary check | The session check rejects a cookie with no stored session before it runs any handler. | Send a cookie of an unknown session and confirm 401. |
| Server process to SQL store | R | A break-glass session acts with no record. | encode or contain | The audit store writes values with placeholders only. | Use a reason with a SQL quote and confirm it is stored as plain text. |
| Server process to SQL store | R | A break-glass session acts with no record. | limit | Each entry has a bounded size from the reason limit. | Confirm the largest entry is below the store limit. |
| Server process to SQL store | R | A break-glass session acts with no record. | fail closed | A failed audit write fails the request with 503 and the sign-in with no session. | Fail the audit store and confirm 503 on a request and no session at sign-in. |
| Server process to SQL store | R | A break-glass session acts with no record. | authorize at point of use | Each request writes an entry with the session ID and the reason. | Send a request and read the entry with the session ID. |
| Server process to SQL store | I | The reason or the cookie leaks in a log. | boundary check | The log field list is fixed, so the cookie is not a log field. | Sign in and confirm no log line has the cookie value. |
| Server process to SQL store | I | The reason or the cookie leaks in a log. | encode or contain | Log values have CR and LF removed. | Log a reason with CR LF and confirm one line. |
| Server process to SQL store | I | The reason or the cookie leaks in a log. | limit | Logs hold the session ID and the reason of the audit entry only, never the cookie. | Sign in and confirm the log has no cookie value. |
| Server process to SQL store | I | The reason or the cookie leaks in a log. | authorize at point of use | Only a holder of the audit read action reads the reason through the audit API. | Read the entry with a token that has no audit read action and confirm 403. |
| Server process to SQL store | I | The reason or the cookie leaks in a log. | fail closed | If the log writer fails, it drops the line and the session stays governed by the audit entry. | Fail the log writer and confirm no cookie value is written elsewhere. |
| Untrusted client to server process | D | A client floods the sign-in route with long reasons. | boundary check | The handler refuses an invalid reason before any store write. | Send an invalid reason and confirm no store write. |
| Untrusted client to server process | D | A client floods the sign-in route with long reasons. | encode or contain | The handler reads a request body of bounded size only. | Send a body over the size limit and confirm refusal. |
| Untrusted client to server process | D | A client floods the sign-in route with long reasons. | limit | The reason has at most 500 characters and the sign-in routes keep their rate limits. | Send a 501-character reason and confirm refusal before any write. |
| Untrusted client to server process | D | A client floods the sign-in route with long reasons. | authorize at point of use | The reason is read only after a valid assertion, so an unauthenticated flood does no store write. | Send many long reasons with bad assertions and confirm no audit entry. |
| Untrusted client to server process | D | A client floods the sign-in route with long reasons. | fail closed | Over the rate limit the server refuses the request. | Exceed the limit and confirm refusal. |
| Untrusted client to server process | E | A session outlives its limit or its revocation and keeps administrator rights. | boundary check | The cookie must name a stored session that is active. | Present the cookie of an expired session and confirm 401. |
| Untrusted client to server process | E | A session outlives its limit or its revocation and keeps administrator rights. | encode or contain | The end is computed from the stored start only. | Send an expiry in a header and confirm it has no effect. |
| Untrusted client to server process | E | A session outlives its limit or its revocation and keeps administrator rights. | limit | The setting bounds the length of each session. | Set a short limit and confirm that the session ends within it. |
| Untrusted client to server process | E | A session outlives its limit or its revocation and keeps administrator rights. | authorize at point of use | Each request checks the expiry and the session generation. | Replay an expired cookie and an old-generation cookie and confirm 401. |
| Untrusted client to server process | E | A session outlives its limit or its revocation and keeps administrator rights. | fail closed | If the generation read fails, the server denies the request. | Fail the generation read and confirm 401 or 503, never access. |
