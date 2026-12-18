## Context

`checkSignInFreshness` (internal/api/server/freshness.go) compared the sign-in
time of the stored session with the window. The access cookie, on main, holds
the sealed fresh fact of the sign-in: its kind and its time, bound to the
session and to the person by `BindFact`.

## Decision

1. A pure function `sessionauth.CheckStep(fact, facts, now, window)` holds the
   rule. It knows no HTTP and no store, so each case is a table row.
2. The handler collects the facts (`stepVerdict` in
   internal/api/server/stepfacts.go): the method group of the provider of the
   session, the kind of the owner, whether the person has a passkey, whether
   the installation has an SSO provider, and `mfa.requireForAll`.
3. The handler reads the passkeys and the providers only when the fact does not
   pass with "has a factor" and "an SSO provider exists" both true. With both
   true a password never counts, so a pass there is a pass for each value.

## Contract

```go
package sessionauth

type StepMethod int // StepMethodUnknown, StepMethodLocal, StepMethodDirectory, StepMethodSSO, StepMethodOwnFactor
func StepMethodOf(k session.MethodKind) StepMethod

type StepFacts struct {
    Owner             principal.Kind
    Method            StepMethod
    HasFactor         bool
    SSOProviderExists bool
    RequireForAll     bool
}

type StepVerdict int // StepRefused (zero), StepPassed, StepStale, StepNoFactor
func CheckStep(f FreshFact, s StepFacts, now time.Time, window time.Duration) StepVerdict
```

Answers of the handler: `StepPassed` gives nil. `StepStale` gives the existing
403 `mfa.fresh-step-required` with `reauthenticate`. `StepNoFactor` gives 403
`mfa.fresh-step-required` with the enrollment route. `StepRefused` gives the
403 of a missing step. A lookup error gives an error (500), and no step.

## Layers and their hostile tests

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Checker (on main) | `BindFact` and the session and principal check of `freshFact` | `TestCallerFreshHostile`, `TestBindFactHostile` |
| Rule | owner is a person; method known; kind counts for the method; the three conditions of a password | `TestCheckStepHostile`, `TestStepMethodOf` |
| Key ring | a reload that fails keeps the stale refusal | `TestStaleRingThatCannotReloadRefuses` |
| Handler | fact from the cookie; unknown provider; factor lookup fails closed; SSO provider lookup; window 0 | `TestFreshStepFromTheAccessCookieHostile`, `TestFreshStepAccessCookieHostile`, `TestFreshStepOfAnAgent`, `TestFreshStepLookupFailsClosed`, `TestFreshStepWindowZeroLimitsAPass` |
| Setting | `freshAuthEnabled` off asks nothing | `TestFreshStepPolicyGatesEachHandlerSite` (on main) |

No structure removes the need for the check: the kind and the method come from
two sources (the cookie and the provider configuration), so the rule is a
guard with a mutation test for each condition.

## Risks

- A dev sign-in and a renewal after a password change give no fact, so they
  give no step for the changes that always need one (a passkey change, a
  local-user reset). This is the rule of the fresh-cookie change.
