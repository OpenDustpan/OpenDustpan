## 0. Decision and contract

- [ ] 0.1 Stop until the owner accepts the changes to ADRs 136 and 133, the independent review is complete and the proposal says "Open questions: none". Check the decision links and the reviewed contract.
- [ ] 0.2 Use kubernetes-step-session and kubernetes-step-workspace. Keep launcher-namespace-sweep and launcher-no-step-user-capability-drop checks in force. Test the coordinator and server together. Check the named dependencies against main and record the cross-repository test revisions before rollout.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Missing result maps to `TestStepJobMissingResult`. When Kubernetes reports Complete without a matching step end, verify the server refuses success and records the reason and the next step receives no grant. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.2 SECURITY. Cancel during node loss maps to `TestStepJobCancelPartition`. When the pod disappears from the API without termination evidence, verify the server records the uncertainty and blocks advancement and the coordinator retains the volume for reconciliation. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.3 SECURITY. Takeover after apply starts maps to `TestStepJobChangingTakeover`. When a prior claim recorded a changing step start, verify the phase fails even if the earlier step ended and no second apply starts. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.

## 2. Implementation and release

- [ ] 2.1 Record the fenced start before permission for a changing command. Reconcile the bound result, masked log closure, exit status and pod termination. Revoke grants on cancel. Allow the interrupt and grace period before bounded foreground deletion by UID. Block on unknown execution. Preserve the final finish record across retries. Check the port conformance suite before wiring adapters and run all rows above against the real cluster adapter.
- [ ] 2.2 Verify the authorized job read and denial tests. Run a Restricted kind phase with the real Pulumi CLI and OpenTofu. Record the step outcomes and cleanup after cancellation.
- [ ] 2.3 Update the runner guide and test its commands. Have a runner operator follow it and record delays and failures. Require zero findings from `make check`.
