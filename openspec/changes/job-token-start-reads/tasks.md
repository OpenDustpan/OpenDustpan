# Tasks

## 1. The start-up read

- [x] 1.1 SECURITY. The rule of job tokens decides the read. Check: `TestJobTokenStartupRead`, `TestJobTokenStartupReadClearsElevation`, `TestJobTokenStartupReadWithoutNamedGrants`, `TestDiscoveryGrantThroughTheRules`.
- [x] 1.2 SECURITY. The IP allowlist gate checks the address of a discovery grant. Check: `TestGateDiscoveryGrantChecksTheAddress`.
- [x] 1.3 SECURITY. The handler answers a job token on the entitlement set only, and writes a denied audit entry for each refusal. Check: `TestJobTokenDiscovery`.
- [x] 1.4 OpenTofu initializes and plans with a job token, for each version of the matrix and on each store. Check: `TestJobTokenRunsOpenTofu`.
- [x] 1.5 The user documentation lists the read. Check: `make docs-lint`.

## 2. The limit in the API

- [ ] 2.1 The API of a job shows the actions and the start-up read of its token. Check: a handler test for a job before and after the apply decision, the API description and an e2e step.
- [ ] 2.2 The answer of the start-up read names the item of the token limit next to the grant. Check: `TestJobTokenDiscovery`.
