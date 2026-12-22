## Context

`session.StateSealer` exists with its conformance suite. The sign-in handler does not use it.

## Decisions

1. `Sessions.NewRequest` makes and validates the request and gives the claims of the cookie. `Sessions.MatchRequest` checks opened claims against the state and the provider of a callback. The handler joins them with the sealer.
2. The cookie holds the digest of the state, never the state. The comparison takes constant time.
3. An error of the key ring gives no cookie at the start, and refuses the callback.
4. The return path has at most 1024 bytes. Bytes that the encoding makes longer can still pass the limit of the cookie. The start then answers the same 400.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| sealer | A changed value, a value of another cookie and an expired value do not open. | `RunStateSealer` |
| service | `MatchRequest` refuses another state, another provider, an expired or too long life, and a return path to another host, for claims that a sealer opened. | `TestMatchRequestRefusesHostileClaims` |
| HTTP handler | It refuses hostile claims and a failed ring, and never calls the method for them. | `TestCallbackRefusesWithoutHelpOfTheSealer`, `TestSignInCallbackRefusals` |
| provider | It accepts a code once. | `TestSignInCallbackWorksOnce`, `TestSignInPlainOAuthCallbackWorksOnce` |

## Risks

- `session:retire-all` or a restore ends each sign-in in progress. The person starts again.
