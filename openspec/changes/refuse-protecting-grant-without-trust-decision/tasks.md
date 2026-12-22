## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" on the current main and record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Tests first

- [x] 1.1 Write failing hostile-case tests for each layer in the NEW file pkg/access/refuse_protecting_grant_without_trust_decision_test.go. Check: go test ./pkg/access/... fails on main

## 2. Implementation

- [x] 2.1 Implement the change in pkg/access/trust_decision.go, in the grant port of both stores and in the two grant routes. Check: go test ./pkg/access/... passes

## 3. Definition of done

- [x] 3.1 Add the e2e steps in the NEW file e2e/refuse_protecting_grant_without_trust_decision_test.go with a site administrator access token, through the existing route POST /api/server/grants, and a section in docs/guides/roles-and-grants.md. Check: make e2e and make docs-lint pass
- [ ] 3.2 Run the full check. Check: make check with zero findings. Confirmed by: CI
