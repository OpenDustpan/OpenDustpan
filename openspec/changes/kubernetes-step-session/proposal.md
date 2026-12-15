# Limit launcher authority to one step

Related to #4843 and #4867. On hold with RFC 144. RFC 145 proposes one environment per operation.

## Why

A runner operator wants to give a tool its own credentials while keeping claim renewal outside its pod.
The two-container trial separated mounts. It did not establish isolation within a single UID. RFC 144 records the experiment and its limits.

## What changes

Bind one pod UID and launcher public key to the active step under the namespace fence. Verify the audience, TokenReview, owner Job and live claim. Consume the handoff once. Limit the session to logs, step credentials and one result. Keep phase completion and renewal outside the pod. Expire credentials at the earlier of claim end and timeout plus grace.

The operator follows the runner guide, starts a job through the API and reads
the step outcome in the console or the job API. If the phase stalls, inspect
the pod status with `kubectl get pods -n "$RUNNER_NAMESPACE"`. The job read
must also give the refusal or cleanup reason after the pod is gone.

## Impact

Use the intent from kubernetes-step-jobs. Retain the launcher-helper-socket and launcher-helper-socket-part2 gates. A job proxy session cannot act as a step session.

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

- The owner must decide who renews the claim between pods and what independent proof a result requires.
- The lead must specify session requests, proof scope, denials, audit fields and durable keys before any protocol edit. Treat the pod as one trust domain.
- The lead must arrange the independent review from another provider and
  resolve its findings before the implementation gate opens.
