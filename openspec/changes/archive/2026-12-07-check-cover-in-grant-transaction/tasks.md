## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 Done on main in commit f321f4162: a direct grant and a group grant, each with a covering and a non-covering caller and each with a change of reach between the check before the write and the write. The tests are TestGrantCoverRefusesDirect, TestGrantCoverChangeBetweenChecksDirect, TestGrantCoverRefusesGroup and TestGrantCoverChangeBetweenChecksGroup in pkg/access/cover_grant_test.go.
- [x] 1.2 Done on main in commit f321f4162: the check inside the write transaction reads no pool port. The tests are TestGrantCoverReadsNoPoolPortInWriteTransaction and TestGrantCoverRefusesWhenReadsLackReach in pkg/access/cover_grant_test.go.
- [x] 1.3 Write failing tests of the cover proof in the NEW file pkg/access/cover_proof_test.go (package access_test), through NEW test helpers in pkg/access/export_internal_test.go that call `newCoverProof`. Cover these cases, in one table: a holder that covers the target returns a proof and no missing actions, and the proof gives the sorted action and object pairs of the target; a holder that lacks one action returns no proof and that action; an empty target returns a proof with an empty set; a compare that fails returns no proof and an error. Check: `go test ./pkg/access/ -run 'TestCoverProof'` fails on main, because main has no `newCoverProof`.
- [x] 1.4 SECURITY. Write a failing hostile test, TestCoverProofOnlyFromCompare in pkg/access/cover_proof_test.go, that shows that no code path gets a proof without the compare: the zero value of the proof that the test helper gives is refused as no proof by the check, and a holder that covers all but one action of the target never gets a proof. Check: `go test ./pkg/access/ -run 'TestCoverProofOnlyFromCompare'` fails on main.

## 2. Implementation

- [x] 2.1a Done on main in commit f321f4162: `Service.checkPrincipalReach` and its call before the transaction stay, with a comment that names it a defense-in-depth layer (pkg/access/service.go:1723), and the grant check inside the transaction calls it on the copy of the service (pkg/access/check.go:308).
- [x] 2.1 Add the unexported type `coverProof` and the constructor `newCoverProof(ctx context.Context, holder, target Reach) (*coverProof, []HeldAction, error)` in the NEW file pkg/access/cover.go, as the design gives in section Structure. The constructor is the only place in the code of pkg/access that is not a test that calls `Reach.Missing`. Change `Service.missingReachActions` (pkg/access/service.go:1755) so that it gets its result from `newCoverProof`, and so that `Service.checkPrincipalReach` refuses the grant when it gets no proof. Do not remove a line of `Service.checkPrincipalReach` or of its three calls (pkg/access/service.go:380, pkg/access/service.go:1009, pkg/access/check.go:308), and do not change the refusal text. Change no store file, no query, no schema, no route and no other package. Check: `go test ./pkg/access/...` passes, `grep -rn '\.Missing(' pkg/access --include=*.go | grep -v _test.go` prints one line, in pkg/access/cover.go, and these existing tests pass without change: TestGrantOnAServicePrincipalNeedsTheReachOfTheGranter, TestServiceGrantReachDropsPlantedNamespacePrincipalRows and every test of pkg/access/cover_grant_test.go.
- [x] 2.2 Done on main in commit f321f4162: the interface ReachReads in pkg/access/check.go:21.
- [x] 2.3 Done on main in commit f321f4162: Service.within gives the copy of the service a directory and a reach config that read only through the reads of the transaction, and that refuse when the reads do not implement ReachReads (pkg/access/check.go:218).
- [x] 2.4 Done on main in commit f321f4162: grantReads implements ReachReads in internal/store/postgres/access.go and internal/store/sqlite/access.go, each with a compile-time assertion.
- [x] 2.5 Done on main in commit f321f4162: the fakes of the grant reads in the tests of pkg/access implement the methods of ReachReads only where a test needs them.

## 3. Definition of done

- [x] 3.1 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only) Evidence: #4891 merged as 38b5ad311; CI on that merge commit: 78 check runs success, 1 skipped, 0 failed.
