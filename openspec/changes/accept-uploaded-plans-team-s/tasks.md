## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing tests for the constructor and hash scenarios in `pkg/job/uploaded_plan_test.go` (NEW, package job). Check: `go test ./pkg/job/ -run TestUploadedPlan -count=1` fails on main.

- [x] 1.2 SECURITY. Build the SHA-256 check of each plan part in NEW file `pkg/job/uploaded_plan.go` (package job), in the constructor NEW `checkUploadedPlan`. It refuses a part whose bytes do not match the claimed hash. Check: `go build ./pkg/job/` passes and the constructor refuses a wrong hash.
- [ ] 1.2a Add the unexported type `uploadedPlan` of the design, or change the design. Today `checkUploadedPlan` returns the public struct `PlanCommitPart`, so the type of a value does not prove the check. Check: only `checkUploadedPlan` makes a value of the type.
- [x] 1.3 SECURITY. Write the hostile test for the part hash check in `pkg/job/uploaded_plan_internal_test.go` (NEW, package job), test name `TestUploadedPlanPartHashMismatch`. It sends a wrong claimed hash straight to `checkUploadedPlan`. Check: `go test ./pkg/job/ -run TestUploadedPlanPartHashMismatch -count=1` passes and the call is refused.
- [ ] 1.4 SECURITY. Build the hash comparison at apply claim open in NEW file `pkg/job/uploaded_plan_claim.go` (package job), in the function NEW `checkApplyClaimHash`. It refuses to open the claim when the presented hash is missing or is not the approved plan hash. Check: `go build ./pkg/job/` passes and the function refuses an old hash and an empty hash.
- [ ] 1.5 SECURITY. Write the hostile test for the apply claim hash comparison in `pkg/job/uploaded_plan_test.go` (NEW, package job), test name `TestUploadedPlanClaimHashMismatch`. It sends an old hash and no hash straight to `checkApplyClaimHash`. Check: `go test ./pkg/job/ -run TestUploadedPlanClaimHashMismatch -count=1` passes and both calls are refused.

## 2. Side effects (computed from main)

- [ ] 2.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`); `docs/adr/INDEX.md` (`make adr-index`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 3. Definition of done

- [ ] 3.1 Keep the upload route disabled until 3.1.1 through 3.1.6 pass. Then wire the route and test the documented call and refusals with the real OpenTofu CLI. Check the user guide and usability with `opendustpan status`. CI runs `make check` and `make e2e`.

For each task below, first show the named test failing on main. Exercise each guard directly and through the real handler with all other conditions valid. Remove each guard separately and show its test fails. Check exact status, headers and body, one audit with the expected outcome, scope and reason, and no unintended reads, durable effects, dispatch or success metadata. Use canaries in every input field and inspect responses, logs and audit fields. Use deterministic clocks and run store cases on SQLite and PostgreSQL.

- [ ] 3.1.1 Access precedes protected reads. Add the route declaration, credential eligibility and current actor and unit checks. `TestUploadAccess` removes each grant, rejects agents, job credentials, missing actors, foreign or restored owners and failed reads. Use lookup spies and an unreadable body. Check identical hidden-target answers. `TestUploadAccessDenied` reads each denial.
- [ ] 3.1.2 Reject each invalid part. Describe a binary stream in apidesc and regenerate through task 2.1. Add bounded framing, plaintext measurement and sealed readback. `TestUploadParts` covers short, extra, malformed, overflowing and chunked inputs, exact limits, swapped parts, each digest and altered stored bytes. `TestUploadPartsDenied` reads each denial.
- [ ] 3.1.3 Verify mode independently. Build a bounded saved-plan verifier and isolated display check. `TestUploadMode` refuses empty and nonempty destroy plans, forged normal hints, unsupported versions, duplicate keys, mismatched renders and verifier failures. `TestUploadModeDenied` checks each denial or failure.
- [ ] 3.1.4 Retry after a lost response. Add streaming fingerprint and reservation support without changing buffered routes. `TestUploadRetry` checks key syntax, simultaneous starts, changed bytes, scope separation, expiry, lost ownership, revoked replay and replaced targets. `TestUploadRetryDenied` checks each denial and counts creation events.
- [ ] 3.1.5 Upload makes a marked change order. State changes during upload. Return the size and the digest of the sealed bytes of each part from the readback, and store them with the binding: without them, a backup does not copy the objects, and the publication cannot see a replaced object. Add both store contracts and migrations for the immutable binding, write generation, authority fence and atomic publication. `TestUploadCommit` races each check against commit, including restore, grant loss, limits and deletion. Reject restored rows with foreign namespace, owner or claim. Verify source and uploader survive reload and cannot authorize self-approval. `TestUploadCommitDenied` checks each denial.
- [ ] 3.1.6 Publication fails. Add one audit owner, durable attempt tracking and fenced reclamation. `TestUploadRecovery` injects failure at every write, audit and completion, lost commit answers, expired attempts, late writes and deletion retries. Race collection against commit. `TestUploadRecoveryDenied` checks denials and failure recovery without duplicate events. Verify ordinary orders and manual, scheduled, background and retried jobs keep their existing paths.
