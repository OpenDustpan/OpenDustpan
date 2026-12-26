SECURITY: this change is security code. It waits for the answers to the open questions. Do not start a task before that.

- [ ] 1.1 Record the answers of the owner in an ADR, and correct this change to them. Check: `make docs-lint`, and "Open questions" reads none.
- [ ] 1.2 SECURITY. Add the matchers to `internal/serviceclass`. Check: `TestMatcherHostile`. Removal: the same test.
- [ ] 1.3 SECURITY. Add `confirm`, `apply`, the digest and the limit to the port, the suite and both adapters. Check: `serviceclasstest.RunClassification`. Removal: the digest, the limit and each guard. Denial: the same suite.
- [ ] 1.4 SECURITY. Evaluate the rules at the sign-in. Check: `TestSignInClassifiesByClaims`. Removal and denial: the same test.
- [ ] 1.5 Add the two error codes, the routes, the docs section and the e2e step. Check: `make e2e` and `make docs-lint`.
- [ ] 1.6 Full check. Check: `make check` has zero findings.
