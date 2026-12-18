## Order of work

This change starts after `session-fresh-cookie` (the source of the proof) and task 2.4 of `fresh-auth-enabled-setting` are on main.

## 0. Confirm against main

- [x] 0.0 Check the archived session-fresh-cookie change and the freshstep gate in internal/api/jobs/approve.go. Both passed on 32803add and on the updated base 7452efd4f.
- [x] 0.1 Record the differences from the proposal in the draft body. The session checker already returns Caller.Fresh and Caller.Access. The setting already controls the destroy approval refusal. The store also applies the destroy MFA rule to confirmations.

## 1. Tests

- [x] 1.1 Test the mapping from the bound cookie through the jobs routes. Reuse TestBindFactHostile and TestCallerFreshHostile for the cookie checks.
- [x] 1.2 Cover a valid step, a hostile or missing step, token precedence, body fields, the session window and namespace denial before the job lookup.
- [x] 1.2a Check the service credential, the grant at the write, the store clock, the approver kind and requester confirmations. Run the existing job conformance suite for both SQL stores.
- [x] 1.2b Check the approval audit kind and time and the refusal reason.
- [x] 1.3 Check the setting on and off, including a person with a token.

## 2. Fix

- [x] 2.1 Map the authenticated FreshFact once in the jobs adapter. Do not add a second cookie reader or a public proof type.
- [x] 2.2 Use the existing checker and require a matching owner and generation for the step.
- [x] 2.3 Supply the step to Approve and Confirm. Keep the destroy approval MFA requirement separate from the requester confirmation.
- [x] 2.3a Use the existing fresh step policy for destroy approvals. Keep the service and transaction checks.
- [x] 2.3b Bind a confirmation to the stable starter ID at the handler, service and transaction. A missing ID cannot establish the requester.
- [x] 2.4 Document the checks that each layer repeats.

## 3. Side effects

- [x] 3.1 The conformance fixture uses job.PrincipalIDs. Regenerate the SDK snapshot and run make sdk-surface and make clients-check. No HTTP shape changed.
- [x] 3.2 No new ADR.

## 4. Verification and limits

- [ ] 4.1 Exercise a real CLI destroy with a fresh and a stale session. The composed runner path refuses destroy starts. Do not add a start path here.
- [x] 4.2 Update docs/guides/approval-rules.md and run make docs-lint.
- [ ] 4.3 Complete the usability check and make check.
- [ ] 4.4 Support one use at window zero when a consumable step is available. The current cookie has no one-use claim. Zero fails closed.
- [ ] 4.5 Recheck a shorter session window and session revocation in the write transaction. The current job ports carry the kind and time only. The handler checks the session policy. The service and store enforce the 15-minute ceiling for a destroy.
