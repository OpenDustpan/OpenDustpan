# Schedule one Kubernetes Job per step

Related to #4843 and #4867. On hold with RFC 144. RFC 145 proposes one environment per operation.

## Why

A runner operator wants to run a phase on a Restricted cluster and see which pod ran each step.
The phase sidecar restarted after exit 42 and Kubernetes reported Complete. RFC 144 records the experiment and its limits.

## What changes

Keep the phase operation and claim. Store one creation intent per step before the cluster call. Only a verified Job UID and pod UID can enter the active state. A name resolves a lost create response but cannot authorize a replacement. Give a sweep its existing path.

The operator follows the runner guide, starts a job through the API and reads
the step outcome in the console or the job API. If the phase stalls, inspect
the pod status with `kubectl get pods -n "$RUNNER_NAMESPACE"`. The job read
must also give the refusal or cleanup reason after the pod is gone.

## Impact

The mode stays disabled until kubernetes-step-workspace, kubernetes-step-session and kubernetes-step-recovery pass their checks. Coordinate the cluster adapter in OpenDustpan/dustpan-runner. Keep the existing launcher-coordinator-step-user flags out of Kubernetes.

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

- The owner must decide if a pod per step meets the required isolation boundary.
- A job read must show the effective mode, step index, Job UID, pod UID and start delay. The owner must decide the pool setting and API representation.
- The lead must arrange the independent review from another provider and
  resolve its findings before the implementation gate opens.
