## Confirmed by the driver
- Ladder round 1: step 1, implementer opencode opencode/mimo-v2.6-flash-free, reviewer claude haiku (start)
- 1.2: confirmed by the driver: go test ./pkg/mfa -run TestPendingValidate -count=1
- 2.1: confirmed by the driver: go test ./pkg/mfa/mfatest -count=1
- 2.2: confirmed by the driver: go test ./internal/stepup/stepuptest -count=1
- 3.4: confirmed by the driver: go test ./internal/store/sqlite -run TestMFA -timeout 60m
- 3.5: confirmed by the driver: go test ./internal/store/postgres -run TestMFA -timeout 60m
- 3.6: confirmed by the driver: go test ./pkg/backup ./internal/store/devstrip -count=1
- 3.6: confirmed by the driver: go test ./internal/store/sqlite -run 'TestRestoreConformance|TestBackupRecoversAfterCrash' -timeout 60m
- 3.6: confirmed by the driver: go test ./internal/store/postgres -run TestRestoreConformance -timeout 60m
- 3.6b: confirmed by the driver: go test ./internal/store/sqlite -run TestRestoreConformance -timeout 60m
- 3.6b: confirmed by the driver: go test ./internal/store/postgres -run TestRestoreConformance -timeout 60m
- 5.1: confirmed by the driver: the notes hold the section for the pull request body
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (gates: gates failed (golangci-lint (touched packages and their importers)))
- Ladder round 2: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (gates: gates failed (go build, go vet (touched packages and their importers), golangci-lint (touched packages and their importers), unit tests (short, no database)))
- Ladder round 1: step 1, implementer opencode opencode/nemotron-3.5-super-vl-free, reviewer claude haiku (start)

## Confirmed against the code
- pkg/mfa/mfa.go:315 (main): CompletePending has six parameters (ctx, d, at, s, sd, e), one over the revive limit of 5. `git grep 'CompletePending(' main -- '*.go'` finds only the declaration, so no Go file on main calls it.
- pkg/mfa/mfatest/suite.go:110 (main): Run skips each pending and recovery case.
- internal/stepup/stepup.go:680 (main): TOTPStore has six methods: EnrollTOTP (685), ConfirmTOTP (691), TOTP (694), BeginTOTPAttempt (705), AcceptStep (728), ResetTOTP (731).
- internal/stepup/stepup.go:686 and :729 (main): the comments of ConfirmTOTP and ResetTOTP promise a revoke that no credential table implements; `git grep -i step_up_cred main -- internal/store` finds nothing.
- internal/stepup/stepup.go:667 (main): type Attempt; :705 BeginTOTPAttempt; :728 AcceptStep holds the single-use rule with ErrUsed and TOTP.LastStep.
- internal/stepup/stepuptest/suite.go:122-150 (main): caseNames holds the TOTPStore group from "an enrolled factor is pending..." to "an accept after a reset...". :168 Run skips each case; the Store interface (22-29) embeds each step-up port and audit.Store.
- pkg/mfa/mfa.go:75 (main): PendingMaxFailures = 5 bounds the wrong factors of one pending sign-in only.
- No differences found versus "What main already does" in proposal.md.

## Differences from main
none

## For the pull request description
- This change adds no route, gate or setting; no person can reach it yet (reached by the change `mfa`).
- Task 3.8 recorded: ConfirmTOTP and ResetTOTP revoke nothing; the change that adds the step-up credential table implements the revoke.
- Task 3.11 recorded: no service of these ports exists on main; the person-only service guard belongs to change `mfa`.
- Task 4.1 recorded: no ADR, docs/adr/INDEX.md does not change.

## Guard removal proofs
- Task 1.1, zero session ID removed from NewCompletion (pkg/mfa/completion.go): `--- FAIL: TestNewCompletion/zero_session_ID` / `completion_test.go:35: zero session ID: err = <nil>, want ErrInvalid`. Guard is back in the code.
- Task 1.1, zero digest removed from NewCompletion (pkg/mfa/completion.go): `--- FAIL: TestNewCompletion/zero_digest` / `completion_test.go:43: zero digest: err = <nil>, want ErrInvalid`. Guard is back in the code.
- Task 1.1, no-action entry removed from NewCompletion (pkg/mfa/completion.go): `--- FAIL: TestNewCompletion/entry_with_no_action` / `completion_test.go:54: entry with no action: err = <nil>, want ErrInvalid`. Guard is back in the code.
- After all three proofs: `go build ./...` and `go test ./pkg/mfa -run TestNewCompletion -count=1` pass with every guard in place.
