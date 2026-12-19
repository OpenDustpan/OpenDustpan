Issue: #2983.

## Problem

The check against login CSRF runs on the password routes of the console sign-in. Three other public sign-in routes do not run it: `POST /api/dustpan/v1/sign-in/dev-code`, `POST /api/dustpan/v1/sign-in/passkey/begin` and `POST /api/dustpan/v1/sign-in/passkey/finish`. Each one is safe today for its own reason (the dev route is mounted only on a dev installation and needs the one-time code; the passkey end checks the origin in the response of the authenticator). The routes differ, so a later change to one of those reasons can open a gap.

## Evidence

`internal/api/server/devsignin.go` and `internal/api/server/passkeysignin.go` on main call no origin check. `internal/api/server/localusers.go` and `internal/api/server/passwordsignin.go` call `SignInFromBody`. The e2e client and the command test of the dev sign-in send no `Content-Type`.

## Fix boundary

- `POST sign-in/dev-code` and `POST sign-in/passkey/finish` run `SignInFromBody` before the budget, the body and any store call. A refusal spends nothing, does not spend the code or end the ceremony, writes one denied audit entry with a fixed route subject, and answers the text of a failed sign-in of the route.
- `POST sign-in/passkey/begin` takes no body (the passkeys API reference says so, and the guide shows a curl call with no media type). It runs a new `SignInFromOrigin`, the origin and `Sec-Fetch-Site` part of the same check, with no media type rule. Only this way keeps the documented call working, so it is recorded here and not asked.
- The e2e client and the command test of the dev sign-in send `Content-Type: application/json`.

## Check

`go test ./internal/sessionauth/ ./internal/api/server/ -run 'SignInFrom|RefusesAnotherSite|DevCode|PasskeySignIn'`, and a mutation of each guard that fails its test.

## ADR check

ADR 285 and ADR 237 are not changed: the routes keep their answers for a request of the console and of a client that is not a browser. No owner-tagged ADR conflicts.

## Open questions

none
