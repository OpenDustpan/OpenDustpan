## 0. Decision and contract

- [ ] 0.1 Stop until the owner accepts the changes to ADRs 136 and 133, the independent review is complete and the proposal says "Open questions: none". Check the decision links and the reviewed contract.
- [ ] 0.2 Use the intent from kubernetes-step-jobs. Retain the launcher-helper-socket and launcher-helper-socket-part2 gates. A job proxy session cannot act as a step session. Check the named dependencies against main and record the cross-repository test revisions before rollout.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Two pods start maps to `TestStepSessionDuplicate`. When two pod UIDs request authority for the same step, verify only one binding commits and the server audits the rejected request. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.2 SECURITY. Request outside the grant maps to `TestStepSessionScope`. When a step asks for another step’s credentials or phase completion, verify the server denies and audits the request and the phase does not advance. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.3 SECURITY. Claim lost maps to `TestStepSessionExpiry`. When the claim expires during a step, verify the server rejects subsequent log, credential and result calls and the coordinator cannot obtain a tool credential. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.

## 2. Implementation and release

- [ ] 2.1 Bind one pod UID and launcher public key to the active step under the namespace fence. Verify the audience, TokenReview, owner Job and live claim. Consume the handoff once. Limit the session to logs, step credentials and one result. Keep phase completion and renewal outside the pod. Expire credentials at the earlier of claim end and timeout plus grace. Check the port conformance suite before wiring adapters and run all rows above against the real cluster adapter.
- [ ] 2.2 Verify the authorized job read and denial tests. Run a Restricted kind phase with the real Pulumi CLI and OpenTofu. Record the step outcomes and cleanup after cancellation.
- [ ] 2.3 Update the runner guide and test its commands. Have a runner operator follow it and record delays and failures. Require zero findings from `make check`.
