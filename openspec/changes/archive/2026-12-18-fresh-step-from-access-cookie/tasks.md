## 1. Failing tests first

- [x] 1.1 SECURITY. Add `TestCheckStep`, `TestCheckStepHostile` and `TestStepMethodOf` in `internal/sessionauth/stepcheck_test.go`: a password alone with a factor, with an SSO provider and with MFA required; plain OAuth 2.0 and the trusted header with no factor and with a factor; an SSO fact of a local user; a password of an SSO person; an agent, a service and an unknown method; no fact, an unknown kind, an old fact, a fact after now and a window of 0. Check: `go test ./internal/sessionauth -run 'TestCheckStep|TestStepMethodOf'` fails on main: `CheckStep` is not defined.
- [x] 1.2 SECURITY. Add `TestFreshStepFromTheAccessCookie`, `TestFreshStepFromTheAccessCookieHostile`, `TestFreshStepAccessCookieHostile`, `TestFreshStepOfAnAgent`, `TestFreshStepLookupFailsClosed` and `TestFreshStepWindowZeroLimitsAPass` in `internal/api/server/stepfresh_test.go`: forged, changed, expired and missing access cookies, the cookie of another person and of another session, an unknown provider and a failed factor lookup. The audit entry of each refusal is the failure entry of the route, which `TestPasskeyNeedsAFreshSignIn` and `TestFreshAuthRoutes` read. Check: `go test ./internal/api/server -run TestFreshStep` fails on main: the sessions of the cases have a recent sign-in time, so main passes each hostile case.

## 2. Fix

- [x] 2.1 Add `CheckStep` and `StepMethodOf` in `internal/sessionauth/stepcheck.go`. Check: task 1.1 passes.
- [x] 2.2 Read `Caller.Fresh` in `checkSignInFreshness` (`internal/api/server/freshness.go`) through `stepVerdict` in `internal/api/server/stepfacts.go`. Check: task 1.2 passes.
- [x] 2.3 Give the test handler a jar of access cookies and seal the fact of each test session (`internal/api/server/checked_test.go`, `internal/api/server/fresh_session_test.go`), and the provider "corp" to the fixtures that name it. Remove the site `Handler.checkSignInFreshness` from the list in `pkg/freshstep/freshstep_test.go`. Check: `go test -race ./internal/api/server ./pkg/freshstep` passes.
- [x] 2.4 Mutation check of each guard: remove it, run its test, restore from a saved copy. Check: the table in the pull request body.

## 3. Docs and side effects

- [x] 3.1 Document which sign-in gives a fresh step and the refusal of a person with no factor in `docs/guides/console-sign-in.md` and `docs/guides/trusted-header-sign-in.md`. Check: `make docs-lint` passes.
- [x] 3.2 Not applicable: no route and no schema change, so `internal/api/apidesc/openapi.json`, the clients and the migrations do not change. Check: `make clients-check` is clean.
- [x] 3.3 E2E: in `e2e/passkeys_test.go`, after the enrollment the password session gets 403 with the passkey sign-in path for the removal; a passkey sign-in then removes the passkey. Check: `make e2e E2E_FOCUS=TestPasskeyEnrollment` passes.
- [x] 3.4 A stale session key ring reads the store again at the next seal or open (`internal/sessionkeysvc/keyring.go`), with `TestStaleRingReloadsOnDemand` and `TestStaleRingThatCannotReloadRefuses` in `internal/sessionkeysvc/stale_reload_test.go`. Check: `go test ./internal/sessionkeysvc` passes, and `TestSignIn` of the e2e suite passes on the shared clock.
