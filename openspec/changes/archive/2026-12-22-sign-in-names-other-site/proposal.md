Issue: #5956.

## Problem

An operator signs in with the right password at an address that is not the public URL, for example `https://127.0.0.1:8443` for `--public-url https://localhost:8443`. The server answers `401` with "The user name or the password is wrong." The operator then looks for the fault in the password. This costs the most time in a recovery, when nobody can sign in. A client that sends no JSON media type gets the same wrong cause.

## Evidence

The check against login CSRF refuses the request before the server reads the body. `passwordSignIn` in `internal/api/server/localusers.go` then answers `localuser.ErrSignInFailed`, the error of a wrong password. The LDAP route answers `401 sign-in.failed`, both passkey routes answer `401 mfa.sign-in-failed`, and the dev route answers `403` with the text of a bad code. `rg -n "SignInFrom(Body|Origin)\(" internal/api/server` on main lists these five routes and no other one.

## Fix boundary

- All five routes answer `403 sign-in.other-site` for a foreign `Origin` or a cross-site request. The text says "Open the server at its public URL."
- All routes that read a body answer `415 request.content-type-unsupported` for another media type. A request with both faults gets the answer of another site.
- The answer does not name the public URL, because the caller is not signed in. The audit entry and the log of the server name it. The log has at most one line each minute.
- The order of the checks does not change: a refusal comes before the budget, the body and any store call. It spends nothing and sets no cookie.
- `passwordSignIn` ran the same check two times in a row, with the same comment. The second one read the same headers with the same function, so it could never refuse, and its comment did not call it a layer of its own. It goes away.

The answer tells nothing about a user, a password, a provider or a code. It depends only on the headers of the request and on the allowed origins.

## Check

`go test ./internal/sessionauth/ ./internal/api/server/ -run 'SignInFrom|RefusesAnotherSite|AnotherSite|OtherSite|PublicOrigin'`, the e2e step `TestLocalPasswordSignIn`, and a mutation of each guard that fails its test.

## ADR check

- ADR 285 decision 13 (a PM decision, not owner-tagged) says: "A password sign-in answers `401` with one code and one text, [...] for an unknown user name, a wrong password, a locked name, a disabled principal and a user with no password." A request of another site is not in this list, and each case of the list keeps its answer. Its current rule in `docs/adr/INDEX.md` names ADR 297, 301, 312, 320, 333 and 372. None of them changes decision 13.
- ADR 237 is not touched: the dev sign-in still answers 403 for a bad code.

No conflict with an owner-tagged ADR.

## Open questions

none. The project lead answered the three questions that were considered: the change is for each sign-in route, the answer does not name the public URL, and the second check goes away.
