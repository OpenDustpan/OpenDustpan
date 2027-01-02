SECURITY: this change is security code (ADR 250). Each layer of the design has its own hostile test. Each guard has a test that fails when the guard is removed, and a test of its audit entry. Each part below is one pull request with its own security review. Each part carries its own API description, clients, error codes and docs text.

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main. Check: the pull request body lists the differences, or says that there are none.

Each guard task names its removal test and its denial test. "Removal" is the test that fails when the guard is removed. "Denial" is the test that reads the denied audit entry. The pull request body maps each scenario of the spec to its test.

## 1. The disable record and the applier

- [ ] 1.1 Write the conformance cases of the disable record: one row for each source, an enable that removes one row, an enable by an administrator, and a second disable by an administrator. Check: they fail on main.
- [ ] 1.2 Add the table `principal_disables` to each dialect, with its backup rows, and write the row in each path that disables a principal (design decision 9), and add it to the access tables of a backup. Check: `go test ./internal/store/... -run Disable -timeout 60m`
- [ ] 1.3 Show who disabled a person in `GET /api/server/principals/{id}`. Check: NEW test `TestPrincipalShowsDisables`.
- [ ] 1.4 Give the applier of the group values the transaction of its caller, and add the operation that ends each membership of a source. Check: the conformance suite of the applier, with no mapping, with a disabled person, and with a break-glass member that it must skip. Removal: the break-glass case. Denial: the same case reads the audit entry of the skip.

## 2. Connections and tokens

- [ ] 2.0 SECURITY. Add the expired denial table and test both stores. Removal test `TestSCIMExpiredTokenFlood` sends 1,000 expired requests across replicas and a restart. It fails without the expiry check or unique key. `TestSCIMExpiredTokenDenied` reads one denied audit entry per token ID and expiry, checks that the bearer value is absent and retries after a failed audit write.

ADR 491 governs this part. It mounts no route, because no SCIM route exists yet: part 3 mounts them all.

- [ ] 2.1 Write the conformance suite of the connections in the NEW package `pkg/scim/scimtest`: the create in one transaction, one connection for each provider, two live tokens, and the delete. Check: it does not compile on main.
- [ ] 2.2 Add the types and the port to the NEW package `pkg/scim`, the tables to each dialect, both adapters, the rows of the backup, the place in its access tables, and the steps of a restore that replaces them: the live rows of the disable, the revoke of each token and the state `suspended`. Check: `go test ./internal/store/... -run SCIM -timeout 60m`
- [ ] 2.3 Add the grant object kind of a connection to its parser, the access review and the reach rules. Add the actions `scim:read` and `scim:write` and the role `scim-provisioner`. Check: NEW test `TestSCIMConnectionGrant`. Removal and denial: its row of a revoked grant.
- [ ] 2.4 Add the token kind `scim`. Each other route refuses it, and the check of the maker covers it. Check: NEW tests `TestSCIMTokenOnOtherRoutes`, `TestSCIMTokenEndsWithItsMaker`, `TestSCIMTokenAllowlist` and `TestSCIMTokenLife` (366 days). Removal: `TestSCIMTokenOnOtherRoutes`. Denial: `TestSCIMTokenAllowlist`.
- [ ] 2.4a Check the reach of the caller over the mapped groups at the create of a token, the resume and the delete of a connection, in the service and in the store. Check: NEW test `TestConnectionNeedsTheReachOfItsGroups`, one row for each of the three and one for the revoke, which stays free. Removal: this test at each layer. Denial: the same test reads the entry.
- [ ] 2.5 Refuse other tokens, grants and groups for the service principal of a connection. Also refuse a trust rule. Check: NEW test `TestSCIMPrincipalIsReserved`. Removal and denial: its rows.
- [ ] 2.6 Write the handlers of the management routes with their actions, fresh steps and error codes. Refuse Entra ID, and the delete of a provider that a connection names. The tests call them through a test mux. Check: NEW tests `TestSCIMConnectionRoutes`, `TestSCIMConnectionCreateIsAtomic` (the audit entry fails) and `TestDeleteProviderOfSCIMConnection`. Removal: `TestDeleteProviderOfSCIMConnection`. Denial: `TestSCIMConnectionRoutes`.
- [ ] 2.7 Add the expiry warnings and the alert of a stopped sync. Check: NEW test `TestSCIMTokenExpiryWarning`, with a restart between two scans, and with a token near the end of its inactivity.
- [ ] 2.8 Add the terms "SCIM connection" and "SCIM group" to `GLOSSARY.md`, and the code rules to their catalog. Check: `make docs-lint`

## 3. The protocol, the users and the terminations

No route accepts a user before the server can end the user, so one pull request adds both. It also mounts the management routes of part 2. `/ResourceTypes` and `/Schemas` do not name `Group` before part 4. The bug fix of the count of site administrators is on main first.

- [ ] 3.1 Record the requests of Okta as fixtures from its public documentation, with the date. Check: NEW test `TestProviderFixtures`.
- [ ] 3.2 Write the hostile tables of the filter, the path and the body. Check: NEW tests `TestFilterHostile` and `TestDecodeHostile`, with two keys that differ in case, a full URN path, and `password` that no row, log or audit entry holds.
- [ ] 3.3 Add the decode, the error form with its code, and the three discovery routes in the NEW package `internal/api/scim`. Check: NEW test `TestDiscovery`.
- [ ] 3.4 Add the request limit of a connection, and one audit entry for a series of refusals (like `internal/denylimit`). Check: NEW tests `TestSCIMRequestLimit` and `TestAStrangerDoesNotUseTheLimitOfTheConnection`. Removal: both. Denial: the entry of the series.
- [ ] 3.5 Write the hostile table of the persons that SCIM cannot write. Check: NEW test `TestSCIMRefusesProtectedPersons`, with a linked person who became a break-glass account. Removal: each row. Denial: each row reads the entry.
- [ ] 3.6 Add read, create, replace and `PATCH` of a user, with the pairing. Check: NEW tests `TestPairing`, `TestPutWithNoExternalID`, `TestCreateLocation`, `TestADeletedUserIsNotFound` and `TestPatchUserIsAtomic`.
- [ ] 3.7 Refuse a link to a person with protected rights, with the lists `refusedUsers` and `protectedUsers` and the notification. Check: NEW tests `TestRefuseProtectedPerson` (a group, a direct grant, an act-as path, a reach that fails, a new right during the request), `TestRefusedUserNotifiesOnce` and `TestProtectedUsersAreListed`. It waits for the change of #2924, and a row has a group with a data role on the whole installation. Removal: `TestRefuseProtectedPerson` at the service and at the store. Denial: the same test.
- [ ] 3.8 Add the termination and the enable. Check: NEW tests `TestTermination`, `TestTerminationKeepsTheLastAdministrator` (a break-glass account with no passkey, a temporary administrator, a person of a disabled provider, no lasting one before the change), `TestApplyAStoredTermination`, `TestDismissAStoredTermination` (less reach, the own termination, a termination after it), `TestARefusedTerminationNotifiesOnce`, `TestSignInDuringATermination`, `TestNoActiveNeverEnables`, `TestMassTerminationKeepsBreakGlass`, `TestEnableOnlyByTheSameConnection` and `TestEnableRefusesProtectedRights`. Removal: `TestTerminationKeepsTheLastAdministrator` and `TestEnableRefusesProtectedRights` at the store. Denial: both read the entry.
- [ ] 3.9 Count each termination for the removal alert, also with no mapping, and rename the source kind. Check: NEW tests `TestTerminationsRaiseTheAlert` and `TestATerminationCountsOnce`.
- [ ] 3.10 Refuse the sign-in of a subject with no principal and an inactive SCIM user. Check: NEW test `TestSignInOfAnInactiveSCIMUser`, with a row for a person that an administrator enabled, and one for a deleted connection. Removal and denial: this test.
- [ ] 3.11 Add the journal kind `scim-termination` with its column and its replay. Check: the restore suite, with a termination in maintenance mode, a connection that the backup does not have, the guard of the last site administrator, a person with another principal ID, a live read that fails, and a person that became a break-glass account. Removal: the row of the only administrator. Denial: the entry of the skipped row. Journal the revoke of a token and the delete of a connection too.
- [ ] 3.12 Add the state `reconciling` and its two routes. Check: NEW test `TestReconcileAfterARestore`, with a read that does not confirm a user, and a person who keeps the own user. Removal and denial: that row.
- [ ] 3.13 Add the setting `identity.revokeTokensOnRemoval`, for SCIM and for a directory that reports a disabled person. Show its effective value. Check: NEW test `TestRevokeTokensOnRemoval`.

## 4. Groups

This part waits for `let-group-trust-identity-provider`, for `refuse-protecting-grant-without-trust-decision` and for the change of #2924.

- [ ] 4.1 Add the SCIM groups and their members. Check: NEW test `TestPatchMembers`, with a `remove` with and without an array, a `PUT` with no `members`, 1001 members and a member of another connection. NEW test `TestDeleteOfAMappedSCIMGroup`.
- [ ] 4.2 Add the mapping routes, the check of the reach of the caller in the transaction, the refusal of a protected group, the state `blocked` with its alert, and the durable apply. Check: NEW tests `TestSCIMGroupMapping`, `TestMappingNeedsTheReachOfTheGroup` (with a row for the maker of an older token), `TestTokensWithLessReach` (with a maker who loses the role, and a token of the bootstrap admin token), `TestMappingDeleteKeepsTheLastAdministrator`, `TestSCIMBlockedMapping` and `TestMappingApplyContinuesAfterARestart`. Removal: `TestMappingNeedsTheReachOfTheGroup` at the service and at the store. Denial: the same test.
- [ ] 4.3 Call the applier in the transaction of the change, and the removal alert after it (#2895). Store the member of a disabled person, and skip the applier for it. Check: NEW tests `TestSCIMRemovalsRaiseTheAlert` and `TestADisabledMemberDoesNotStopTheRequest`.
- [ ] 4.4 Apply the groups again at an enable, and skip a blocked mapping. Check: NEW test `TestEnableAppliesTheGroups`.

## 5. Make it reachable

- [ ] 5.1 Add the e2e step in the NEW file `e2e/scim_test.go`: a connection, a user, a group, a mapping, a sign-in of the same person, `pulumi up`, `tofu apply`, a termination, a 401 and the audit export (#632). Check: `make e2e`
- [ ] 5.2 Complete `docs/guides/scim.md`: the check of the pairing, "not verified" for Okta until a real test, Entra ID, the second maker, the restore, a second principal of the same person at another provider, custom attributes of an unknown schema, and the persons with protected rights that a person must disable by hand. Link it from `docs/guides/principals-and-groups.md`. Check: `make docs-lint` and the test of the docs commands.
- [ ] 5.3 Do the usability check from the docs page alone. Check: the pull request body holds the transcript.
- [ ] 5.4 Run the full check. Check: `make check` with zero findings. Confirmed by: CI

## Release evidence for ADR 491

- [ ] SECURITY. Verify identity pairing with the actual sign-in app and a real Okta tenant. Test PUT, PATCH, DELETE, suspension with no event, renames, recreated IDs and reused email. Prove refusal before verification.
- [ ] SECURITY. Test concurrent last-administrator changes, reattempt after replacement, loss of approver reach, mass disable and termination of the token maker. Test immediate CLI and API refusal, session invalidation and service-token consequences.
- [ ] SECURITY. Test conversion to a recovery account, independent recovery, durable escalation and the old credential after rotation. Exercise live read failure, missing connection, missed termination, full reconciliation and isolated disaster recovery. Verify actual access and audit records in both stores.
