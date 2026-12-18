Issue: #3700.

## Problem

An access token can set `signIn.localPassword.enabled` to `"false"`. Setting it back needs a fresh authentication, which an access token never gives. With no identity provider and no console session, nobody can sign in. The install stays locked until a restart with the setting removed from every layer.

## Evidence

The issue reports the sequence: PATCH to `"false"` answers 200, then PATCH to `"true"`, `""` or `null` answers 403 `mfa.fresh-step-required`. `docs/guides/settings.md` describes the lock-out and offers no way out.

## Fix boundary

The settings PATCH of the installation refuses a change that leaves `signIn.localPassword.enabled` at `"false"` while the installation has no identity provider (no provider of the configuration, no password provider of the configuration, and no enabled stored provider). The answer is 400 with the code `local-user.no-sign-in-path`. The refusal writes an audit entry with the outcome denied and the code as reason. It fails closed: when the server cannot list the providers, the change answers 503 and writes nothing. The other order is refused too: while the setting is `"false"`, a disable or a delete of the last enabled identity provider answers 409 with the same code, writes a denied audit entry and changes nothing; a read error answers 503. The fresh-step rule stays as it is. This follows the lock-out check of the IP allowlists.

## Check

`go test ./internal/api/server/ ./internal/errcode/...`, and a mutation of the check that fails the test.

## ADR check

No ADR is touched. The fresh-step rule for an access token stays.

## Open questions

none
