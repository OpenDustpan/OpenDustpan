## 0. Before the code

- [ ] 0.1 The project owner answers open question 1, and an ADR records the answer with a change link to ADR 70. Check: the proposal says "Open questions: none".
- [ ] 0.2 Read each fact of the design again on the current main. Check: the pull request body lists each difference.

## 1. The check of the add

- [ ] 1.1 Write failing conformance cases for an approval rule, an approval default, a gate and an access limit, each with and without the trust, on SQLite and PostgreSQL. Check: the cases fail on main.
- [ ] 1.2 Add the reader to the constructor of `internal/store/groupclaims/groupclaims.go` and the check to the add. Check: the cases of 1.1 pass. The removal test fails with no check, and the denial entry test reads the entry `group-claim:refuse-member` with the outcome denied and the rule.
- [ ] 1.3 Refuse the add when the reader fails. Check: the removal test fails when the error is ignored, and the denial entry test reads the reason.
- [ ] 1.4 Test a save of a rule and an add at the same time on PostgreSQL. Check: the add is refused, or the count of the save includes the member.

## 2. The removal

- [ ] 2.1 Name the limit in the entry of a removal by a claim. Check: one test for a limit, one for a failed read. The removal runs in both.

## 3. The answers

- [ ] 3.1 Add `namedBy` to the answer of the trust and to the read of a group in `internal/api/server/grouptrust.go` and `internal/api/server/principals.go`. Check: a test with a rule that the caller cannot read finds no ID in the answer.
- [ ] 3.2 Add `identityProviderGroups` to the four saves in `internal/api/server/gate_config.go` and `internal/api/server/gate_objects.go`. Check: a test for each save with a group that is trusted, not trusted and not from the provider.
- [ ] 3.3 Regenerate the API description and the clients. Check: `make clients-check`.

## 4. Definition of done

- [ ] 4.1 Add the user path of the proposal to `e2e/ldap_group_claims_test.go`. Check: `make e2e E2E_FOCUS=TestLDAPGroupClaims`.
- [ ] 4.2 Update `docs/guides/group-trust-identity-provider.md`, `docs/guides/approval-rules.md`, `docs/guides/ldap-sign-in.md` and `docs/reference/code-rules.md`. Check: `make docs-lint`, and a person completes the user path from the guide alone.
- [ ] 4.3 Run all checks. Check: `make check` with zero findings.
