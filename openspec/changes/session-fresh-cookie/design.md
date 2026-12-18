## Decisions

- The stored session answers who. The cookie answers how fresh. Neither can answer the other question.
- One function builds the claims from the sign-in result, so six handlers cannot build them in six ways.

## Decisions made during the implementation

1. **The cookie binds to the stored session by its ID.** `Sessions.Start`
   returns the session with the generation 0 when the store takes the stored
   generation, so a sign-in does not know the generation it seals.
   `ClaimsOf` puts the ID of the stored session in `SignInID`, and
   `BindFact` requires the same session ID, the same principal and the same
   sign-in time, and the same generation when the claims name one. The
   stored session authenticates only while its generation is the stored one,
   so a bump ends the fact with the session.
2. **`SignInMethod` is a closed set of constants**: `passkey` (with user
   verification), `password-mfa`, `password` (local or at a directory),
   `sso` (only when the provider proved the time) and `none` (dev, renewal,
   SSO with no time, a passkey with no user verification). An unknown method
   gives no fact.
3. **The SSO time comes from the provider only.** `signinsvc.Result` gets
   `AuthTimeKnown`, copied from the Assertion. The callback passes `sso` only
   when it is true. `ClaimsOf` gives no fact for a time that is zero, after
   now, or older than `MaxTokenFreshness`.
4. **`sessionauth.Caller` gets `Access` too.** The re-issue needs the claims
   that `BindFact` accepted, so `Caller` holds them next to `Fresh`; both are
   zero for a cookie that does not bind. `sessionauth.WithSealer` gives the
   checker its sealer.
5. **The fact is readable.** `GET /api/server/session` answers `freshKind`
   and `freshAt` (null for no fact), so a person, the console and the e2e
   step can see it.
6. **The re-issue** runs in the wrapper of each authorized route, for a
   request that the session cookie authenticated, when the cookie expires
   within 1 minute. It copies the claims and sets a new expiry.
7. **The ring loads at the start.** `pkg/dustpan` builds the ring before the
   sign-in and gives `ring.Sealer()` to `SignIn.Sealer`; a store with no
   ring refuses a console sign-in at the start.
8. **Task 0.0 follows the direction of the work.** The two changes go as
   stacked pull requests: `session-key-ring` is on the base branch of this
   change, not archived on main yet.
9. **The fact is in `internal/sessionauth`.** CI refuses a new line in the
   SDK baseline, and a new exported type of `pkg/session` that `pkg/dustpan`
   cannot reach adds one. So `FreshFact`, `SignInMethod`, `ClaimsOf` and
   `BindFact` are in `internal/sessionauth/freshfact.go`, next to the reader
   of the cookie. The claim types stay in `pkg/session`.

## Contract

```go
// internal/sessionauth/freshfact.go (NEW)

// FreshFact is the fresh authentication that a request carries. The zero
// FreshFact is no fact.
type FreshFact struct {
	Kind FreshKind
	MFAAt time.Time
	At   time.Time
}

// ClaimsOf builds the claims of an access cookie from a started session and
// the way the person authenticated. It sets a kind and a time only for a
// step that happened in this sign-in.
func ClaimsOf(s Session, how SignInMethod, now time.Time) Claims

// BindFact returns the fact of c when c belongs to the stored session m, and
// the zero FreshFact otherwise.
func BindFact(c AccessClaims, m Match, now time.Time) FreshFact
```

`sessionauth.Caller` gets the field `Fresh sessionauth.FreshFact`. The handler keeps the sealed value in memory only for the response.

## Layers

| Layer | Check | Hostile case |
|---|---|---|
| `ClaimsOf` | allowlist of methods, no time for a method that gives no step | dev sign-in, password alone |
| `BindFact` | principal, generation, sign-in time, expiry | cookie of another person, of an older generation, of another sign-in, expired |
| `sessionauth` | cookie opens with the ring, stored session first | forged value, value of another kind, cookie without a stored session |
| Handler | no cookie for a token, an agent or a failed sign-in | failed sign-in, agent |
| Renewal | `renewSession` passes empty claims | password change with a fact in the old cookie |
| SSO time | zero, future or older than the window gives an empty fact | `auth_time` far in the future |
| Re-issue | re-seals only a cookie that `BindFact` accepted, copies claims, never advances a time | request that tries to move `freshAt` |

## Risks

- Two credentials on the console until the later change moves the authority. The cookie alone authenticates nothing: the stored session must match.
