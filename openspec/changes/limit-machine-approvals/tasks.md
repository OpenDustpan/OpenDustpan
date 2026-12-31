## 1. Before implementation

- [ ] 1.1 Resolve the questions in proposal.md and record each decision. Complete the contract in design.md with the exact request and response examples, errors, permissions, revision and retry rules, Go ports and both store layouts that change. Check each against openspec/project.md and run `make openspec-validate`.
- [ ] 1.2 Add the named tests below before the implementation. Record the failing assertion for each scenario on main in the pull request.

## 2. Implementation and checks

- [ ] 2.1 Implement rule save, read and matching for the first three scenarios. Run TestMachineLimitsAbsent, TestMachineLimitsScope and TestMachineLimitsPlan with each dimension changed alone, including missing facts and stale bindings. Remove each check in turn and show that a direct service or store call fails its test. TestMachineLimitsDeniedAudit must verify the denied entry for each refusal.
- [ ] 2.2 Cover the token scenario with TestApproverTokenLifetime. Verify existing controls first. TestApproverTokenStepBypass and TestApproverTokenExpiryBypass must fail if the corresponding check is removed. TestApproverTokenDeniedAudit must check both refusals.
- [ ] 2.3 Expose the limits and denial reasons in the Console. Update docs/guides/approval-rules.md and docs/guides/access-tokens.md. TestMachineLimitsWorkflow must exercise a permitted update and a refused delete.
- [ ] 2.9 Run the examples against a real server. Record the API answers and the Console checks in the pull request. Run `make check`, `make e2e`, `make docs-lint` and `make openspec-validate`.
