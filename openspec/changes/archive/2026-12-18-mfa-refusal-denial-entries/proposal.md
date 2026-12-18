Issue: #4374.

## Why

**Persona: site administrator.** An administrator reads the audit log to see
which second-factor calls the server refused. The issue says that four store
methods refuse a call and write no denial entry in the same transaction:
`ReplaceRecoveryCodes`, `UseRecoveryCode`, `CreatePending` and
`CompletePending`.

The code on main already does the work, so this change records it. The spec
names the refusals of the TOTP port and of `AcceptStep` only. This change
adds the recovery code and pending sign-in refusals to the spec, so the spec
matches the code.

## What Changes

- The spec states that the refusals of `ReplaceRecoveryCodes`,
  `UseRecoveryCode`, `CreatePending`, `FailPending` and `CompletePending` write
  their denial entry in the same transaction as the refusal.
- No code changes.

## Evidence

- `rg -n 'denial audit.Entry' pkg/mfa/mfa.go` shows the denial argument on
  `ReplaceRecoveryCodes`, `UseRecoveryCode`, `CreatePending` and
  `CompletePending`.
- `rg -n 'denial' internal/store/sqlite/mfa_recovery.go internal/store/sqlite/mfa_pending.go`
  and the same for `internal/store/postgres` show that each adapter appends
  the entry in the transaction of the refusal.
- The conformance cases are in `pkg/mfa/mfatest/pending.go`: "a replace or a
  use for a principal that is not a person ... appends one denial entry",
  "a created pending sign-in of a principal that is not a person ... appends
  one denial entry" and "a fail of a pending sign-in appends one denial
  entry, counted or refused". `testPendingComplete`-family cases call
  `wantOneDenial`.

## ADR check

ADR 250 decision 5 ("Fail closed. On an error or an unknown value, deny.
Write the denial to the audit log.") applies. It is not owner-tagged for this
point. The change adds no behavior.

## Open questions

none
