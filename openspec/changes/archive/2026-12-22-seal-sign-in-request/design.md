## Context

`session.StateSealer` exists with its conformance suite. The sign-in handler does not use it.

## Decisions

1. `Sessions.NewRequest` makes and validates the request and gives the claims of the cookie. `Sessions.MatchRequest` checks opened claims against the state and the provider of a callback. The handler joins them with the sealer.
2. The cookie holds the digest of the state, never the state. The comparison takes constant time.
3. An error of the key ring gives no cookie at the start, and refuses the callback.
4. The return path has at most 1024 bytes. Bytes that the encoding makes longer can still pass the limit of the cookie. The start then answers the same 400.
5. The old store deleted the request before the exchange, so one start gave one token request. The sealed cookie has no such limit. So a callback takes its unit of the sign-in budget before the exchange, with `Gate.Take`, and gives it back when the sign-in works. Over the budget, the gate lets at most 4 requests of an address wait 1 second each, as for token lookups, so about 4 token requests each second can continue. While all units of an address are in use, its other requests wait for one with no limit on their number. Each server counts the units in use by itself, and all servers share the count of failures.
6. `PendingRedirect` carries the digest of the sealed request, so a sign-in method checks the state without the help of the handler.
7. Each server keeps the digest of each used state in memory until the sign-in request expires or a little longer, at most 100,000 of them. A second callback with the state gets no token request. No table holds a state, so two servers do not share this: there, the identity provider refuses the used code. When the memory is full, the oldest entry goes, because a refusal would let many addresses stop each sign-in.
8. Each server has at most 64 token requests open for each identity provider, so nobody can make a server send any number of requests to it. A callback over the limit waits up to 3 seconds, in the order of arrival, and then gets a 503 with `Retry-After`. It sent no token request, so it costs no budget. A place comes free when the token request ends, and each request to the provider has a timeout. Known limit: an attacker with many addresses can keep the places in use and stop sign-ins through this provider on this server. The metric `dustpan_signin_exchange_limit_total` shows it. A callback that waits keeps the unit of its address for up to 3 seconds more. A browser that goes away while it waits pays its unit, so nobody can wait and leave for free. Local users and break-glass accounts sign in on another path.
9. A browser holds one sign-in cookie, so one state. A new start gives a new state. Only the budget of the address limits the starts that end in a token request. A cookie for a count of each browser would add nothing, because an attacker can drop it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| sealer | A changed value, a value of another cookie and an expired value do not open. | `RunStateSealer` |
| service | `MatchRequest` refuses another state, another provider, an expired or too long life, and a return path to another host, for claims that a sealer opened. | `TestMatchRequestRefusesHostileClaims` |
| HTTP handler | It refuses hostile claims and a failed ring, and never calls the method for them. | `TestCallbackRefusesWithoutHelpOfTheSealer`, `TestSignInCallbackRefusals` |
| sign-in method | It compares the state of the callback with the digest of the sealed request. | the case `AnotherStateDigestIsErrRequestBinding` of the method suite |
| budget | An address holds at most its budget of token requests at once. | `TestCallbacksAtOnceStayInTheBudget` |
| exchange | A state gives one token request, and a provider gets at most 64 at once. | `TestOneStartGivesOneTokenRequest`, `TestAStateGivesOneTokenRequest`, `TestABusyProviderRefusesAfterTheWait`, `TestATokenRequestKeepsItsPlaceUntilItEnds` |
| provider | It accepts a code once. | none: it is a requirement on the provider, and the guide says so |

## Risks

- `session:retire-all` or a restore ends each sign-in in progress. The person starts again.
