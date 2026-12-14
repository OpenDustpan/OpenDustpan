## 0. Decision and contract

- [ ] 0.1 Stop until the owner accepts the changes to ADRs 136 and 133, the independent review is complete and the proposal says "Open questions: none". Check the decision links and the reviewed contract.
- [ ] 0.2 Use the claim and step identity in kubernetes-step-jobs. Verify deletion with kubernetes-step-recovery. Keep approved artifacts on the existing transfer path across phases. Check the named dependencies against main and record the cross-repository test revisions before rollout.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Checkout continuity maps to `TestStepWorkspaceTools`. When the next pod opens the checkout as the same non-root user, verify it can read the prior tool output and its home and credential directory are fresh. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.2 SECURITY. Fresh checkout on takeover maps to `TestStepWorkspaceTakeover`. When a new claim can restart the phase, verify the coordinator assigns a new PVC UID and the former checkout is absent. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.3 SECURITY. Volume deletion fails maps to `TestStepWorkspaceCleanup`. When the storage provider refuses deletion, verify the operator sees the retained UID and reason and cleanup retries by UID without deleting a replacement. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.

## 2. Implementation and release

- [ ] 2.1 Allocate one PVC per claim with a stable UID. Mount the checkout only. Use fresh memory and temporary volumes for credentials and home. Treat files as input from an earlier step. Restrict the storage class and require deletion of the backing volume. ReadWriteOnce permits two pods on one node. Use the start fence even with ReadWriteOncePod. Check the port conformance suite before wiring adapters and run all rows above against the real cluster adapter.
- [ ] 2.2 Verify the authorized job read and denial tests. Run a Restricted kind phase with the real Pulumi CLI and OpenTofu. Record the step outcomes and cleanup after cancellation.
- [ ] 2.3 Update the runner guide and test its commands. Have a runner operator follow it and record delays and failures. Require zero findings from `make check`.
