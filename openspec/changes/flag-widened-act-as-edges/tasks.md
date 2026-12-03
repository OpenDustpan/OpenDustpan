## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" on the current main and record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Tests first

- [ ] 1.1 Write failing hostile-case tests for each layer in the NEW file pkg/access/flag_widened_act_as_edges_test.go. Check: go test ./pkg/access/... fails on main

## 2. Implementation

- [ ] 2.1 Implement the change in pkg/access/service.go. Check: go test ./pkg/access/... passes

## 3. Definition of done

- [ ] 3.1 Add the e2e steps in the NEW file e2e/flag_widened_act_as_edges_test.go with a site administrator access token, through the existing route POST /api/server/grants (to widen the reach), and then the NEW flag routes, and a section in docs/guides/principals-and-groups.md. Check: make e2e and make docs-lint pass
- [ ] 3.2 Run the full check. Check: make check with zero findings. Confirmed by: CI
