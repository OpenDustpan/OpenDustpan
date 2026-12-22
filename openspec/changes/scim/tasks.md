SECURITY: this change is security code (ADR 250). Each layer of the design has its own hostile test, and each guard has a mutation test. Each part below is one pull request with its own security review.

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main. Check: the pull request body lists the differences, or says that there are none.

## 1. Connections and tokens

- [ ] 1.1 Write the conformance suite of the connections in the NEW package `pkg/scim/scimtest`: create with its principal, grant, token, audit entry and alert in one transaction, the limit of two live tokens, and the delete. Check: `go test ./pkg/scim/...` does not compile on main.
- [ ] 1.2 Add the types and the port to the NEW package `pkg/scim`, the tables to the baseline of each dialect, both adapters, and the rows of the backup. Check: `go test ./internal/store/... -run SCIM -timeout 60m`
- [ ] 1.3 Add the token kind `scim`, the actions `scim:read` and `scim:write`, and the built-in role `scim-provisioner`. Each other route refuses the kind. Check: NEW test `TestSCIMTokenOnOtherRoutes`.
- [ ] 1.4 Add the management routes with their actions, fresh steps and error codes. Check: NEW test `TestSCIMConnectionRoutes`.
- [ ] 1.5 Refuse the delete of a sign-in provider that a connection names. Check: NEW test `TestDeleteProviderOfSCIMConnection`.

## 2. The protocol and the read routes

- [ ] 2.1 Write the hostile tables of the filter, the path and the body. Check: NEW tests `TestFilterHostile` and `TestDecodeHostile`.
- [ ] 2.2 Add the decode, the error form and the three discovery routes in the NEW package `internal/api/scim`. Check: NEW test `TestDiscovery`.
- [ ] 2.3 Add the `GET` routes of users, with pages and filters. Check: NEW test `TestListUsers`.
- [ ] 2.4 Add the request limit of a connection, and one audit entry for a series of refusals (like `internal/denylimit`). Check: NEW test `TestSCIMRequestLimit`.

## 3. User writes and terminations

- [ ] 3.1 Write the hostile table of the persons that SCIM cannot write. Check: NEW test `TestSCIMRefusesProtectedPersons`.
- [ ] 3.2 Add create, replace and `PATCH` of a user, with the pairing. Check: NEW tests `TestPairing` and `TestPatchUserIsAtomic`.
- [ ] 3.3 Add the termination and the enable. Check: NEW tests `TestTermination` and `TestEnableOnlyByTheSameConnection`.
- [ ] 3.4 Add the setting `identity.revokeTokensOnRemoval`, and show its effective value. Check: NEW test `TestRevokeTokensOnRemoval`.
- [ ] 3.5 Add the terminations to the journal of revocations. Check: the restore suite, with a termination after the backup.

## 4. Groups

- [ ] 4.1 Add the SCIM groups and their members. Check: NEW test `TestPatchMembers`, with `remove` with no filter and 1001 members.
- [ ] 4.2 Add the mapping routes, and apply a new mapping to the current members. Check: NEW test `TestSCIMGroupMapping`.
- [ ] 4.3 Call the applier in the transaction of the change, and the removal alert after it (#2895). Check: NEW test `TestSCIMRemovalsRaiseTheAlert`.

## 5. Make it reachable

- [ ] 5.1 Add the expiry warnings of a SCIM token. Check: NEW test `TestSCIMTokenExpiryWarning`, with a restart between two scans.
- [ ] 5.2 Record the requests of Entra ID and Okta as fixtures from their public documentation, with the date. Check: NEW test `TestProviderFixtures`.
- [ ] 5.3 Add the e2e step in the NEW file `e2e/scim_test.go`: a connection, a user, a group, a mapping, a sign-in of the same person, `pulumi up`, `tofu apply`, a termination and a 401 (#632). Check: `make e2e`.
- [ ] 5.4 Write `docs/guides/scim.md`, and link it from `docs/guides/principals-and-groups.md`. Check: `make docs-lint` and the test of the docs commands.
- [ ] 5.5 Regenerate the API description and the clients. Check: `make generate` and `make clients-generate` change nothing more.
- [ ] 5.6 Do the usability check from the docs page alone. Check: the pull request body holds the transcript.
- [ ] 5.7 Run the full check. Check: `make check` with zero findings. Confirmed by: CI
