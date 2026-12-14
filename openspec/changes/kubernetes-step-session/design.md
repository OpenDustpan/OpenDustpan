# Limit launcher authority to one step

## Boundary

Bind one pod UID and launcher public key to the active step under the namespace fence. Verify the audience, TokenReview, owner Job and live claim. Consume the handoff once. Limit the session to logs, step credentials and one result. Keep phase completion and renewal outside the pod. Expire credentials at the earlier of claim end and timeout plus grace.

Use the intent from kubernetes-step-jobs. Retain the launcher-helper-socket and launcher-helper-socket-part2 gates. A job proxy session cannot act as a step session.

## Contract

The lead must specify session requests, proof scope, denials, audit fields and durable keys before any protocol edit. Treat the pod as one trust domain.

The contract is open. Before implementation, list the exact port signatures,
sentinels, wire fields, authorization, error responses and both database
schemas for each interface that changes. The common job read is
`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}`.

## Failure handling

Only the constructor of the private type `sessionBinding` can bind the
claim generation and step index to verified object UIDs. Keep names for
display. A constructor cannot prove that a claim stays live across an
external call. Check the fence again on each write. Use the existing
depguard rules for package boundaries.

- When two pod UIDs request authority for the same step, only one binding commits.
- When a step asks for another step’s credentials or phase completion, the server denies and audits the request.
- When the claim expires during a step, the server rejects subsequent log, credential and result calls.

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
