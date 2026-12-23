SECURITY: this change is security code. It waits for the answers to the open questions. Do not start a task before that.

- [ ] 1.1 Record the answers of the owner in an ADR, and correct this change to them. Check: `make docs-lint`, and "Open questions" reads none.
- [ ] 1.2 SECURITY. Add the target of a trust rule and the limit. Check: `TestTrustRuleTargetHostile`. Removal: the same test.
- [ ] 1.3 SECURITY. Add the store of the external key with the limit in the transaction, on both dialects. Check: `serviceclasstest.RunExternalKey`. Removal: the namespace, the unique key and the limit. Denial: the same suite.
- [ ] 1.4 SECURITY. Add the read of the account to the exchange. Check: `TestExchangeInactiveAccount`. Removal and denial: the same test.
- [ ] 1.5 SECURITY. Add the check of the automated sources and its entry in the catalog of code rules. Check: `TestExchangeAutomatedNeverPerson`. Removal and denial: the same test.
- [ ] 1.6 Add the rules of a namespace, the routes, the docs section and the e2e step. Check: `make e2e` and `make docs-lint`.
- [ ] 1.7 Full check. Check: `make check` has zero findings.
