## 1. Failing tests

- [x] 1.1 `TestCompleteLDAPGroupsUseTheLDAPSource` (`internal/signinsvc/service_test.go`): the claims of an LDAP sign-in name the source `ldap`, and the removals the kind `identity-provider` and the provider ID.
- [x] 1.2 `TestMembershipSourceOf` and `TestApplyGroupsRefusesAKindWithNoSource` (`internal/signinsvc/membership_source_internal_test.go`): hostile kinds give no source, and `applyGroups` refuses them without a call of the applier.

## 2. Implementation

- [x] 2.1 `membershipSourceOf` in `internal/signinsvc/service.go`, used by `applyGroups`.
- [x] 2.2 The group mappings of the LDAP provider in the e2e seed (`e2e/group_claims.go`) and in the sign-in tests of `pkg/dustpan` use the source `ldap`.
- [x] 2.3 The guide `docs/guides/ldap-sign-in.md`.
- [x] 2.4 The removal scenario of `manage-ldap-sign-in-providers` names the kind `identity-provider`.

## 3. Check

- [x] 3.1 Each new check fails a test when removed.
- [x] 3.2 `make test-changed` passes.
