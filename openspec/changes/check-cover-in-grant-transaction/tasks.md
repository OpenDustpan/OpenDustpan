## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing tests for a direct grant and a group grant, each with a covering and a non-covering caller and each with a revoke that commits between the read and the write, in the NEW file pkg/access/cover_grant_test.go, as the two tests TestGrantCoverCheckedInWriteTransactionDirect and TestGrantCoverCheckedInWriteTransactionGroup. The member add test of this file is in the change check-reach-when-grant-membership. Check: go test ./pkg/access/ -run 'TestGrantCoverCheckedInWriteTransaction' fails on main, because the cover check of `Service.checkPrincipalReach` (`pkg/access/service.go:1722`) runs before the write, so a revoke that commits between the read and the write does not stop the write

## 2. Implementation

- [ ] 2.1 Keep `Service.checkPrincipalReach` and its call before the transaction, with a comment that names it a defense-in-depth layer. In Service.Grant (pkg/access/service.go), the call s.checkPrincipalReach(ctx, granter, in.Object, role) stays as it is on main. Eight existing tests guard it and must pass without change: the 7 cases of TestGrantOnAServicePrincipalNeedsTheReachOfTheGranter and TestServiceGrantReachDropsPlantedNamespacePrincipalRows. Do not change the check before the write. The store method CreateGrant keeps its signature, with the grant as a value parameter (design, section Structure). Add the cover proof and the check inside the write transaction of the grant next to them in pkg/access/service.go and pkg/access/check.go. Do not change pkg/principal, the store method of a member add or any store file. Check: go test ./pkg/access/... passes, the diff removes no line of `Service.checkPrincipalReach` or its call, and go test ./pkg/access/... -run 'TestGrantOnAServicePrincipalNeedsTheReachOfTheGranter|TestServiceGrantReachDropsPlantedNamespacePrincipalRows|TestGrantCoverCheckedInWriteTransaction' passes

## 3. Definition of done

- [ ] 3.1 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only)
