## 1. Failing tests

- [x] 1.1 Conformance, on each store: one row for each data action, one for each built-in data role on the installation and on one namespace, and one for a group that can act as a service principal. `testGroupProtected` in `pkg/access/accesstest/reach.go` fails on main.
- [x] 1.2 A data action with no decision fails `checkDataActionsDecided`.
- [x] 1.3 The guard of tokens and trust rules: `TestDataRoleMemberCheckReach`.

## 2. Implementation

- [x] 2.1 `protectsGroup` and `readOnlyData` in `pkg/access/access.go`, used by `Reach.protected`. Removal test: 1.1. The denial entry of a refused add is `group-claim:refuse-member`, checked by `TestLDAPGroupClaims`.
- [x] 2.2 The cause names a sensitive action before a data action.

## 3. Docs and e2e

- [x] 3.1 `docs/guides/principals-and-groups.md`, `docs/guides/group-trust-identity-provider.md`, `docs/reference/code-rules.md`, `GLOSSARY.md` (the term "Protected group") and ADR 470. Check: `TestDocsNameEachReadOnlyDataAction` and `make docs-lint`.
- [x] 3.2 `TestLDAPGroupClaims`: the directory cannot fill a group with `writer` on the installation, it can fill a group with `viewer`, and a group that it already fills keeps its member. A suspended member gets the rights back after a delete and an add, as the guide says.
