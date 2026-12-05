# 412. A review unit is an ephemeral unit of a review request

Status: accepted · 2026-12-05. Records a decision of the project owner of 5 December 2026, relayed by the lead

Changed by:

- ADR 413 extends: closes the credential question of "Not decided here". A review unit runs with the preview entries of its source unit.
- ADR 413 extends decision 3: a review unit applies on each push with the flagged write entries of the sandbox profile that `reviewUnits` names. With no such entry, review units are plan-only.
- ADR 413 changes: "the preview entries of its source unit" now applies only in plan-only mode. In the mode `apply`, plans read the flagged read entries of the sandbox profile.

Changes:

- Extends ADR 405 decision 2: a review unit is an ephemeral unit with the origin "review request". Its definition comes from the source unit's code at the head SHA.
- Extends ADR 407 decision 3: a review unit must have a value of `afterDestroy`, and its time to live is a safety net.

## Context

ADR 405 decision 2 (owner) says: "Milestone 5 gives a temporary stack or workspace for each open review request."

ADR 405 keeps open questions on the review unit. One of them (QRU-3) asks whether a review unit comes from a preview rule and a blueprint, or from the code location of the unit.

ADR 407 decides the rules of ephemeral units (RFC 43). Decision 3 (owner) says that a unit with a destroy time must have a value of `afterDestroy`.

On 5 December 2026 the owner decided that review units and ephemeral units are two uses of one feature.

## Decision

1. **One feature (owner, 2026-12-05).** Review units and ephemeral units are different use cases of one feature. A review unit is an ephemeral unit that a review request starts and ends.
2. **One model, two origins (owner, 2026-12-05).** One ephemeral-unit model has two origins:
   - A blueprint. A developer starts the unit through the API.
   - A review request. The server starts the unit when the review request opens.
3. **The lifecycle of the origin "review request" (owner, 2026-12-05).**
   - The server creates the unit at the head SHA, from the code of the source unit.
   - The server updates the unit on each push.
   - The server ends the unit when the review request closes or merges.
   - The time to live is a safety net.
   - `afterDestroy` is required.
4. **The source of the definition (owner, 2026-12-05).** The definition of a review unit comes from the code of the source unit at the head SHA. This closes QRU-3 of ADR 405.

## Not decided here

- The credential that a review unit runs with. ADR 413 decides it (owner, 2026-12-05): a review unit runs with the preview entries of its source unit. These are the read entries with the flag "allowed for untrusted previews".
- A token claim `unit_origin`. The lead does not add it (RFC 143): the preview credential limits what branch code can reach. This is a call of the lead, not an owner decision.

## Consequences

- The OpenSpec change for review units uses the ephemeral-unit model of RFC 43 and ADR 407, with the origin "review request".

## Changelog

- 2026-12-05, update (ADR 413): the credential item of "Not decided here"
  said "The lead proposes the preview credential with the flag "allowed for
  untrusted previews" of RFC 143. That proposal waits for the owner's answer
  to the static-key question of RFC 143 (QRU-2)." It now says that ADR 413
  decides it. The decisions of this ADR do not change.
- 2026-12-05, update (ADR 413 decision 7): "the preview entries of its
  source unit" in "Not decided here" now applies only in plan-only mode. In
  the mode `apply`, plans read the flagged read entries of the sandbox
  profile. The "Changed by" list gets the reverse item. The decisions of this
  ADR do not change.
