## Context

The storage half of built-in MFA: the adapters of the pending sign-in, the recovery codes and the TOTP factor, with their backup rules.

## Decisions

1. **The stores come first.** The SQLite and PostgreSQL adapters of `mfa.PendingStore`, `mfa.RecoveryCodeStore` and `stepup.TOTPStore` land here, with the conformance suites first. The change `mfa` starts when they are on main.
2. **The sign-in counts apart from the step-up, and has its own limit.** The new method `AcceptSignInStep` of `stepup.TOTPStore` accepts a time step with the single-use rule of `AcceptStep` and touches no step-up counter, so a step-up LOCK (temporary) never blocks a sign-in. A factor that the step-up failures disabled fails closed (the step-up counts wrong codes with the NEW exported constants `stepup.TOTPLockLimit` (10) and `stepup.TOTPDisableLimit` (100); main has neither, and no rule of main gives these values. 10 is the count at which RFC 102, decision D3, locks the factor for the step-up for 15 minutes, so that a person who mistypes a few codes is not locked and parallel challenges never get more than 10 guesses before the lock. 100 is the count at which the same RFC disables the factor, the upper limit of NIST SP 800-63B-4 for consecutive failed attempts on one authenticator): `AcceptSignInStep` returns `stepup.ErrDisabled` for any code until a reset, and appends one audit entry for the refusal. It gets conformance tests before any adapter implements it. Main has no bound on wrong TOTP codes at the sign-in across pending sign-ins: `mfa.PendingMaxFailures` (pkg/mfa/mfa.go:75) bounds the wrong factors of one pending sign-in only, and `sign_in_failures` and the authgate rules count by source address, not by person or factor. A password holder could start a new pending sign-in after each sign-in and get five guesses for each one. So the factor gets its own sign-in failure count, with the NEW constants `stepup.TOTPSignInMaxFailures` (5) and `stepup.TOTPLockDuration` (15 minutes, provisional: no such constant exists on main, and the owner may change it). The NEW method `FailSignInStep` of `stepup.TOTPStore` counts one failed sign-in TOTP check in the transaction that reads the count, and sets the sign-in lock at the fifth. While the sign-in lock holds, `AcceptSignInStep` returns `stepup.ErrLocked` for any code, also a good one, and appends one audit entry for the refusal. A success sets the count to 0. One rule gives the writer of each refusal entry: the layer that detects the refusal appends its denial entry, in the same transaction as the detection. The store detects five refusals of the TOTP sign-in and appends the entry of each: `AcceptSignInStep` for `stepup.ErrLocked`, `stepup.ErrDisabled`, `stepup.ErrUsed` (a replayed time step) and `stepup.ErrNotFound` (the factor is not active), and `FailSignInStep` for `stepup.ErrLocked` and `stepup.ErrNotFound`. A wrong sign-in code is a refusal that the calling service detects and the store only counts with `FailSignInStep`, so the calling service appends its denial entry in its own write (change `mfa`, task 2.3a), as it does for a wrong recovery code. The entry that `FailSignInStep` appends at the fifth wrong code records the lock, a different event, and the service entry of that wrong code stays. The sign-in count and lock are separate from the step-up count and lock: neither one changes the other. A restore carries the stricter value of the new columns (task 3.6).
3. **Each new table has one backup rule, each after an existing rule.** The pending sign-in table is an emptied table: its rows live for minutes and a restore cancels the pending sign-ins. The lock is on the factor row, so a restore that replaces access copies the live lock state of each factor into each restored factor row of the same person (matched by person, not by factor ID; if no match can be made, the lock carries over) and takes the stricter value of each field, so that a restore cannot end a lock while the restored data holds a factor of the person; the attempts table is a control table (a backup leaves it out and a restore keeps its live rows), and the same step deletes the live attempts rows of a person who has no factor in the restored data and writes one audit entry with the count. A restore that loses the disable of a factor writes one audit entry for it, and the ConfirmTOTP, EnrollTOTP, ResetTOTP and AcceptStep refusals write their denial entry in the same transaction, with no exception. The factor table is an access table, as `passkeys` is. The recovery code table is an emptied table: a restore that replaces access writes one audit entry that gives the count only when it removes at least one code, and writes none for zero codes or in an ordinary swap, because no action took place; the count lives only in the replace-access path. The dev strip gets one class, for the factor table: it runs only on a staged file, and a staged file holds a table for every table of the schema, but rows only for the tables that a backup carries, so the attempts, recovery code and pending sign-in tables never hold a row there.

4. **No revoke yet, and the promise stays.** No step-up credential type, table or issuer exists, so `ConfirmTOTP` and `ResetTOTP` revoke nothing in this change, and their port comments say so. The change that adds the step-up credential table must implement the revoke in `ConfirmTOTP` and `ResetTOTP` in the same transaction as the delete of the factor, in that same change, and must move the two revoke cases into `stepuptest.RunTOTP`. No route may issue a step-up credential before then.
5. **The TOTP cases run in their own runner.** `stepuptest.Run` needs one store with each step-up port. The NEW runner `stepuptest.RunTOTP` runs the TOTPStore cases and the `AcceptSignInStep` cases against a harness of the TOTP store, `audit.Store` and `principal.RecordStore`. `stepuptest.Run` stays unwired until the adapters of `KeyStore`, `ChallengeStore` and `ResetStore` exist. Each case creates its persons first.
6. **One value for the completion.** `CompletePending` has six parameters and the linter allows 5, with no linter suppression comment and no change of the lint configuration. The value `mfa.Completion` holds the session, the digest of its secret and the audit entry with unexported fields, and `mfa.NewCompletion` is the only way to build it, so a zero session ID, a zero digest or an entry with no action never reaches an adapter. The adapter still checks its input (the layers below).

Non-goal: the denial entry for the other refusals of `mfa.RecoveryCodeStore` and `mfa.PendingStore` (`CompletePending` included) is not in this change. Issue #4374 tracks it. The person-only refusal of decision 7 is in this change.
7. **Only a person holds a second factor.** Each write that takes a principal ID refuses a principal that is not a person, in the transaction that locks the principal row, as the passkey store does. The foreign key `person_id` to `principals (id)` takes any kind, so the adapter is the place of the check. The service layer of the person-only rule belongs to the change `mfa`: no service of these ports exists on main (task 3.11).
8. **The waiver on `Pending.Validate` stands.** `Pending.Validate` refuses a pending sign-in that a store must not hold, and the adapter writes no denial entry for that refusal. This is correct in this change: no route and no service on main calls `CreatePending`, so no call reaches the server on this path yet, and the owner's rule audits each call that reaches the server. The change `mfa` writes the denial entry in its service when the first caller lands (task 3.11 of that change, with its test). `Validate` stays as a defense-in-depth check, with its hostile tests (task 1.2).

## Structure

The pending sign-in is `mfa.Pending`, kept in `mfa.PendingStore`. This change adds no second pending type.

## Risks

- A restore of an older backup could make a used recovery code valid again. The backup rules and their hostile tests prevent it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Store adapter | Keep digests and the sealed secret, never a plain code. | Read each row; no plain code. |
| Store adapter | Accept a time step once. | Reuse a step; the second call fails. |
| Store adapter | Lock the sign-in of a factor after 5 failed checks across pending sign-ins. | Fail 5 times with 5 pending sign-ins; a good code then fails with `stepup.ErrLocked`. |
| Store adapter | Delete the earlier factor in the transaction of a confirm or a reset. | Confirm a new factor or reset, and an accept with the earlier factor fails with `stepup.ErrNotFound`. |
| Restore | Keep the live lock and the used recovery codes. | Restore an older backup; the lock and the used codes stay. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| correctness | 0 used recovery codes valid again after a restore | codes | restore |

## Contract

**stepup.TOTPStore**

- `AcceptSignInStep`: pre: none. Post: Each refusal appends exactly one refusal entry in the same transaction and changes nothing else: `stepup.ErrNotFound` when the factor is not active, `stepup.ErrDisabled` when the step-up failures disabled the factor, `stepup.ErrLocked` while the sign-in lock holds, and `stepup.ErrUsed` for an equal or lower time step. Otherwise a higher time step is stored and the sign-in count is 0; no step-up counter changes.
- `FailSignInStep`: pre: none. Post: A factor that is not active returns `stepup.ErrNotFound`, appends one refusal entry in the same transaction and changes nothing else. Otherwise the sign-in count is one higher; at `stepup.TOTPSignInMaxFailures` the sign-in lock is set until `stepup.TOTPLockDuration` after the call, and one entry is appended. While the lock holds, it counts nothing, appends one refusal audit entry in the same transaction, and returns `stepup.ErrLocked`. No step-up counter changes.
- `ResetTOTP`: pre: none. Post: A person ID that is not valid returns `stepup.ErrInvalid` with the same rule as `BeginTOTPAttempt`, appends one entry in the same transaction and changes nothing else. The case list of the TOTP runner is in task 2.2 by name; the count follows from that list.

**mfa.PendingStore**

- `CompletePending(ctx, d, at, c)`: pre: `c` comes from `mfa.NewCompletion`, which returns `mfa.ErrInvalid` for a zero session ID, a zero digest or an entry with no action. Post: as before, with the session, its digest and the entry taken from `c`.

## Files of the change (internal tests and helpers)

Each internal test file below has package name of the package under test. Each sends a hostile value straight to an unexported guard that the public API cannot reach, because the other layer refuses first. A black-box test cannot show that the guard alone stops the value, so no task moves these files.

- internal/store/postgres/totp_accept_internal_test.go and internal/store/sqlite/totp_accept_internal_test.go: the check of the refusal entry at the start of `AcceptStep` (before the first write) and `checkReservation` / `sameReservation`. With a valid call only the first check can refuse the entry, and the public API takes the reservation from the caller, so a changed copy of a stored reservation needs the helper that seeds the stored row.
- internal/store/postgres/totp_enroll_internal_test.go and internal/store/sqlite/totp_enroll_internal_test.go: `insertTOTPFactor` alone and `enrollTOTP` with `errFactorIDTaken`. `EnrollTOTP` checks the ID first, so the public call cannot reach the insert with an ID that another writer added.
- internal/store/postgres/totp_queries_internal_test.go and internal/store/sqlite/totp_queries_internal_test.go: the guards in the SQL of the TOTP queries. The test puts a hostile stored row in place and runs the generated query on it, as if the Go checks failed; the port never sends such a row.
- internal/store/sqlite/mfa_pending_internal_test.go: `validStoredPending`, the read-path check of a stored pending sign-in, as if the CHECK clause of the table had failed. The table refuses a negative count, so no raw row reaches it through the store.
- pkg/backup/portable_mfa_internal_test.go: `checkMFAFactorValue` and its helpers, with hostile values straight to the check of the table of TOTP factors, as if the schema did not refuse them; and a pin of the unexported failure limit to the step-up limit.

Other files of the change, with no new behavior: pkg/mfa/mfatest/check.go (NEW: `CheckCase` runs one suite case against a store, so that a test proves that a case fails against a broken store), pkg/mfa/mfatest/passkeys.go (helper signatures only), pkg/mfa/mfatest/fake_test.go, pkg/mfa/mfatest/suite_test.go, internal/stepup/stepuptest/fake_test.go (the fake stores of the new suites), internal/store/sqlite/backup_mfa_refusal_test.go (the SQLite test of a refused restore of a hostile factor row), pkg/store/storetest/devdata.go and pkg/store/storetest/devdata_rows.go (the TOTP dev strip case, and the split of an existing function for the length limit of the linter, a refactor of existing rows), and the sqlc output in internal/store/sqlite/internal/db and internal/store/postgres/internal/db (generated, task 4.2).

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Accept a time step | Two calls with one step | The loser uses a new code. | One call wins. |
| Sign in with a factor | 5 failed checks across pending sign-ins | Wait for `stepup.TOTPLockDuration`. | The sign-in of the factor is locked; the step-up is not. |
| Restore | Older backup | None. | Locks and used codes stay. |

**Touches added for the restore and the boundary check.** pkg/store/storetest/restore_mfa_refusal_cases.go (NEW) and pkg/store/storetest/restore_worker_cases.go hold the shared restore case of a TOTP factor with a last step above the cap (task 3.6). `Pending.Validate` in NEW file pkg/mfa/pending.go is the boundary check of a pending sign-in, with its hostile test in pkg/mfa/pending_test.go (task 1.2). `pkg/backup/portable_mfa.go` (NEW) holds the portable check of the factor row, and the restore-level table test of its refusals is task 3.6b. The audit question of `ErrDisabled` is not part of this change. Open item: `AcceptStep` returns `ErrDisabled` with no audit entry. This waits for the owner's decision and the current behavior is kept in this change.
