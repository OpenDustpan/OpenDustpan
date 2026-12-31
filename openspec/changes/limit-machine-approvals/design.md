## Design

Keep an absent limit distinct from a failed lookup. Evaluate the configured limits against the exact job, source revision and plan binding for this approval. A bot cannot supply its own account of what changed. Filter the list of requirements the approval can fill before matching distinct subjects to slots. Preserve eligible alternatives and record the reason for each refusal without copying plan values or token material.

For example, a rule permits one update to a named resource in test and forbids deletes. A plan with one update passes that limit. A second changed resource exceeds it. One replacement that deletes the old object fails the delete limit even if the total count is one. Cover both stores, direct calls to the service and a restored job. Reuse the token creation step and expiry enforcement where they already satisfy the decision.

## Contract

This draft specifies observable behaviour. Task 1.1 must record the wire and storage contracts before implementation. The commands in the proposal read existing resources.

## ADR check

ADR 435 (owner, 19 December 2026) has no later amendment in docs/adr/INDEX.md. The current rule is ADR 435.

> 8. **Limits of a machine approver are opt-in (owner, 2026-12-19).** A rule that names a machine can also limit it by: - units or namespaces - the kind of operation - changed paths, with the named path sets - what the plan does: resource types or addresses, no deletes, and a maximum number of changed resources. Two measures for the tokens are also opt-in: a fresh step to create a token, and short lifetimes. A small team never has to configure any of these. 9. **Examples, not defaults (owner, 2026-12-19).** The server has no built-in limits for a machine approver. The guide for approval rules gets a "best practices" section with example rules and the reason for each one.

ADR 385 decision 2 (owner) says "When the setting is off, the server asks a person for no fresh authentication." The current rule is ADR 385 with ADRs 431 and 435. ADR 431 decision 2 (owner), extended by ADR 435, says "No approval accepts a non-person principal that the requirement does not name by stable ID." These constraints apply with either value of the switch.
