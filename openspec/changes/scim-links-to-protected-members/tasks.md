SECURITY: this change is security code. ADR 491 requires independent approval and escalation.

- [x] 1.1 Record the answer of the owner in an ADR, and correct this change to it. Check: `make docs-lint`, and "Open questions" reads none.
- [ ] 1.1a After the archive of `scim`, change the requirement "A user is paired by the subject of the sign-in provider" and its three scenarios of a refusal in a `MODIFIED` section. Check: `make openspec-validate`.
- [ ] 1.2 Add the state of the link to the port, its suite and both adapters. Check: `go test ./internal/store/... -run SCIM -timeout 60m`. Removal: a write over a pending link. Denial: its audit entry.
- [ ] 1.3 Add the confirmation and the refusal with the check of the reach in the service and in the store. Check: NEW tests `TestConfirmNeedsTheReachOfThePerson` and `TestConfirmRefusesAChangedLink`. Removal: both. Denial: both.
- [ ] 1.4 Add the routes, the docs section in `docs/guides/scim.md` and the e2e step. Check: `make e2e` and `make docs-lint`. `TestPendingLinkPages` checks order, total and no ETag. `TestPendingLinkInput` sends bad paging and repeated IDs directly to the handler and fails without each guard. `TestPendingLinkDenied` reads the denied audit entry for each refusal.

- [ ] SECURITY. Test self-approval, a changed identity, loss of reach, an independent disable, escalation across restart and restore, connector retries and a late enable. Verify that pending approval grants no access. Check the critical notification, actual token refusal and audit history after approval.
