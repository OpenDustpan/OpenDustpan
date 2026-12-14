## 0. Decision and contract

- [ ] 0.1 Stop until the owner accepts the changes to ADRs 136 and 133, the independent review is complete and the proposal says "Open questions: none". Check the decision links and the reviewed contract.
- [ ] 0.2 The mode stays disabled until kubernetes-step-workspace, kubernetes-step-session and kubernetes-step-recovery pass their checks. Coordinate the cluster adapter in OpenDustpan/dustpan-runner. Keep the existing launcher-coordinator-step-user flags out of Kubernetes. Check the named dependencies against main and record the cross-repository test revisions before rollout.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Two ordered steps maps to `TestStepJobOrder`. When a claim has two steps and the first pod is running, verify only the first Job exists and the second Job starts only after the first result and termination are confirmed. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.2 SECURITY. Lost create response maps to `TestStepJobCreateLost`. When the API loses the create response and a different Job has the same name, verify the coordinator refuses adoption and records the UID mismatch and the replacement gets no handoff. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.
- [ ] 1.3 SECURITY. Changed pod template maps to `TestStepJobRestricted`. When admission adds a capability or changes the service account, verify the coordinator refuses the pod and records the field and the launcher gets no session. Show failure on main. Remove the guard at each enforcing layer and show the test fails. Check the audit outcome and reason for each refusal.

## 2. Implementation and release

- [ ] 2.1 Keep the phase operation and claim. Store one creation intent per step before the cluster call. Only a verified Job UID and pod UID can enter the active state. A name resolves a lost create response but cannot authorize a replacement. Give a sweep its existing path. Check the port conformance suite before wiring adapters and run all rows above against the real cluster adapter.
- [ ] 2.2 Verify the authorized job read and denial tests. Run a Restricted kind phase with the real Pulumi CLI and OpenTofu. Record the step outcomes and cleanup after cancellation.
- [ ] 2.3 Update the runner guide and test its commands. Have a runner operator follow it and record delays and failures. Require zero findings from `make check`.
