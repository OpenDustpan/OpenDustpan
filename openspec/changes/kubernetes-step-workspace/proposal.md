# Keep a checkout across step pods

Related to #4843 and #4867. On hold with RFC 144. RFC 145 proposes one environment per operation.

## Why

A runner operator wants to use the same checkout in consecutive tool steps without carrying a home directory into the next pod.
A 64 MiB ReadWriteOnce PVC preserved an owner-only file across two pods as UID 3000. That trial used one node. RFC 144 records the experiment and its limits.

## What changes

Allocate one PVC per claim with a stable UID. Mount the checkout only. Use fresh memory and temporary volumes for credentials and home. Treat files as input from an earlier step. Restrict the storage class and require deletion of the backing volume. ReadWriteOnce permits two pods on one node. Use the start fence even with ReadWriteOncePod.

The operator follows the runner guide, starts a job through the API and reads
the step outcome in the console or the job API. If the phase stalls, inspect
the pod status with `kubectl get pods -n "$RUNNER_NAMESPACE"`. The job read
must also give the refusal or cleanup reason after the pod is gone.

## Impact

Use the claim and step identity in kubernetes-step-jobs. Verify deletion with kubernetes-step-recovery. Keep approved artifacts on the existing transfer path across phases.

## ADR check

- ADR 136 with 139 and 305, decision 1 (owner), says “One Job for each claim”.
  RFC 144 conflicts with it. Decision 2 (untagged) keeps “all capabilities
  dropped” and the RuntimeDefault profile.
- ADR 133 with 204, 350 and 386, decision 11 (owner), says “The session lives
  as long as the claim.” A shorter step session needs an owner decision.
  ADR 386 decision 1 (owner) keeps “the job token at the launcher request”.
- ADR 134 with 199, 330 and 414 keeps “Credentials go to the tool step only”
  (decision 7, owner). ADR 414 decision 2 (owner, unchanged) requires that
  “the launcher is process 1 of its PID namespace”. Keep both rules.
- ADR 100 decision 9 (untagged) says “A takeover never repeats a change.”
  Its current rule includes 110, 125, 128, 130, 135, 139, 144, 145, 148,
  190, 213, 258, 263, 286, 299, 304, 314, 353 and 386. Keep the start fence.
- ADR 250 with 382 and 396, decision 3 (untagged), requires “Fail closed and
  record”. Apply it at the cluster adapter, service and HTTP boundary.

## Open questions

- The owner must choose allowed storage classes, capacity limits and the trust boundary for files left by earlier tools.
- The operator needs the PVC UID, capacity, storage class and cleanup outcome. The lead must define the storage policy and status fields.
- The lead must arrange the independent review from another provider and
  resolve its findings before the implementation gate opens.
