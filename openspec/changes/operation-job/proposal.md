# Run the operation in a disposable Job

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

A platform operator wants to serve existing projects on a Restricted cluster without persistent storage.

## What changes

Construct the pod from a private validated template. Keep the session in the helper. Give the workload a PID 1 supervisor, its own temporary home and a shared emptyDir checkout. Pin images and verify the admitted identity, mounts and security settings before handoff. Reuse runner.ServiceAccountFor. No user command runs in the helper.

## Impact

Use operation-settings and the separate dustpan-runner adapter. Keep dispatch off until operation-preview and operation-lifecycle pass. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 416 (owner), “One invocation” and “One trust domain for user code”, changes ADR 136 with 139 and 305, ADR 134 with 199, 330 and 414, and ADR 414 decision 2. Retain “One Job for each claim” (ADR 136 decision 1, owner).

## Open questions

The runner owner must specify the private signalling and handoff protocol and its independent evidence of termination.
