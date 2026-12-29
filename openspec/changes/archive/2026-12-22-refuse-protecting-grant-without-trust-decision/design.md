## Context

A grant that makes a group protected while the group has members from the identity provider must decide the trust of the group in the same request. No check enforces this on main.

## Decisions

1. The rule runs in the write transaction of the grant, over the reads of that transaction. A membership or a trust that commits first counts.
2. The port `access.GrantStore` has one method that writes a grant and a trust together. The store refuses it with no check, for a subject that is not a group and for an object in a namespace.
3. The check counts each current membership with a source other than `local`, active or suspended. A suspended membership can become active again.
4. The check reads the reach of the group with the new grant added. The cover check uses the same reads, so a caller cannot trust a group that holds more than the caller after the grant.
5. A `false` for a group with no trust changes no row. The server still writes the entry of the decision.
6. A decision for a principal or for an object in a namespace is a bad request. The server does not ignore it.

## Risks

- A concurrent write can change the reach. The write transaction rechecks it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store refuses a trust with no check, for a principal and in a namespace. It writes the grant and the trust together or not at all. | `a refused grant writes no trust decision` in the cover suite of each store |
| service | The check in the write refuses a missing decision, a caller with no `server:manage-sign-in`, an uncovered reach and a stale step. | `TestProtectingGrantNeedsATrustDecision`, `TestTrustDecisionNeedsTheRightsOfATrustChange`, `TestTrustDecisionIsCheckedInTheWrite` |
| HTTP handler | The body takes only `true` or `false`. The refusal has a code and writes a failure entry. | `TestProtectingGrantAsksForATrustDecision` |
