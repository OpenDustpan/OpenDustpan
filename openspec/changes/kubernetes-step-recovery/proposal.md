# Reconcile step results and termination

Related to #4843 and #4867. On hold with RFC 144. RFC 145 proposes one environment per operation.

## Why

A runner operator wants to cancel a running step and determine whether an interrupted apply can run again.
Foreground deletion took 4.1 seconds for one running step Job. That trial did not cover a node partition. RFC 144 records the experiment and its limits.

## What changes

Record the fenced start before permission for a changing command. Reconcile the bound result, masked log closure, exit status and pod termination. Revoke grants on cancel. Allow the interrupt and grace period before bounded foreground deletion by UID. Block on unknown execution. Preserve the final finish record across retries.

The operator follows the runner guide, starts a job through the API and reads
the step outcome in the console or the job API. If the phase stalls, inspect
the pod status with `kubectl get pods -n "$RUNNER_NAMESPACE"`. The job read
must also give the refusal or cleanup reason after the pod is gone.

## Impact

Use kubernetes-step-session and kubernetes-step-workspace. Keep launcher-namespace-sweep and launcher-no-step-user-capability-drop checks in force. Test the coordinator and server together.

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

- The owner must define acceptable proof of termination after node loss and the operator recovery path.
- The lead must define durable reconciliation states, time bounds and operator-visible reasons for missing evidence.
- The lead must arrange the independent review from another provider and
  resolve its findings before the implementation gate opens.
