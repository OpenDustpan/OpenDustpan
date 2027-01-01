## 1. Tests

- [x] 1.1 Add `pkg/access/gate_breaker_test.go`: the holders, the grant, the revoke, the refusals and the mark of a self-grant. Check: `go test ./pkg/access`.
- [x] 1.2 Add an e2e step: a site administrator grants, reads the review and revokes. Check: `go test -tags e2e -run TestSiteAdministratorGivesTheBreakGlass ./e2e`.

## 2. Code

- [x] 2.1 Add the action, the two roles and the exception of the shared check. Check: 1.1.
- [x] 2.2 Add `selfGrant` to the audit entry and `selfGranted` to the access review. Check: 1.1 and 1.2.

## 3. Docs

- [x] 3.1 Update the guides `gate-break-glass.md`, `roles-and-grants.md`, `principals-and-groups.md` and `access-review.md`. Check: `make docs-lint`.
