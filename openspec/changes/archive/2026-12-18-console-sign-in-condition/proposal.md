Issues: #3681, #3625.

## Problem

The server has no console sign-in for four causes: the store keeps no sign-in providers, the store keeps no console sessions (or no session policy), the server has no public URL, or the public URL is not https and not http on a loopback host. The code reduced the four causes to one boolean, `NoPublicURL`. So for a store cause with a valid https public URL, the local-user policy shows `enabledSource: "public-url"`, the password routes answer `local-user.public-url-required` with "start the server with --public-url", and the audit reason names the public URL. The operator follows the instruction and nothing changes (#3681).

No API shows whether the installation has a console sign-in, or why. A change of a setting that reduces security needs no fresh step without a console sign-in, and the audit entry of that change does not say that the server skipped the step (#3625). Both break the "No magic" rules of CLAUDE.md: each default shows its effective value in the API, and each automatic action writes a record of why.

## Evidence

`pkg/dustpan/localusers.go` sets `NoPublicURL: signIn == nil`. `pkg/dustpan/signin.go` returns a nil sign-in for each of the four causes. `internal/api/server/settings.go` `requireFreshStep` returns nil when `h.signIn` is nil and writes nothing.

## Fix boundary

- A new package `internal/consolesignin` names the condition: `provider`, `dev` and `stored` turn the sign-in on; `store-keeps-no-providers`, `store-keeps-no-sessions`, `no-public-url` and `public-url-not-usable` are the causes of none. The server checks the causes in that order and keeps the first that applies.
- The local-user service takes the condition in place of the boolean and refuses an empty or unknown value at start. The policy shows the cause as `enabledSource`. The value `public-url` becomes `no-public-url`; no tag shipped the old value, so no alias stays (CLAUDE.md, "Do not write compatibility code ... for a shape that no tag shipped").
- Each cause has its own sentinel, error code, message and audit reason: `local-user.public-url-required`, `local-user.public-url-not-usable`, `local-user.store-keeps-no-sessions`, `local-user.store-keeps-no-providers`.
- The HTTP handler refuses at start a condition that does not match the sign-in.
- The capabilities document shows a signed-in caller `consoleSignIn: {configured, condition}`. The capabilities document is the place for installation facts that a client reads (it already holds `installationKind` and `stateWriteGates`).
- The audit entry of a settings change that needed a fresh step, on an installation with no console sign-in, holds the change `freshStep` with the value `not asked: the installation has no console sign-in: <condition>`.

## Check

`go test ./internal/consolesignin/ ./internal/localusersvc/ ./internal/api/server/ ./pkg/dustpan/ -run 'Condition|PublicURL|ConsoleSignIn|Capabilities|SkippedFreshStep|LocalUsersPolicy'`, the e2e step of the server with no public URL, and a mutation of each guard that fails its test.

## ADR check

ADR 285 (local users) and ADR 211 (the capabilities document) are extended, not changed: the password sign-in stays off without a console sign-in, and the capabilities document gets one field for a signed-in caller. The fresh-step rule of the catalog of code rules stays; it now shows its effective value and writes its record. No owner-tagged ADR conflicts.

## Open questions

none
