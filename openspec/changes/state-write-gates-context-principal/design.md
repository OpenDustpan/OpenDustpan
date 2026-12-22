## Context

state.write gates evaluate context.principal.kind from the subject that principalSubjects.Subject builds. The subject maps a person to person, and a service and a workload to service. It refuses each other caller, an agent included, before a gate runs.

## Decisions

1. **No agent fact without proof.** principalSubjects.Subject keeps the refusal of the kind agent and of each unknown kind. It gives gate.PrincipalAgent only for a credential that proves the agent and the person of the Dusty session or of the approval (ADR 402). No such credential exists today.
   The refusal writes one audit entry already. This change gives that entry a fixed reason for a refused subject.
2. **Schema baseline allows the agent value.** The column `principals.kind` has no check of its values, so the schema needs no change. A stored gate that tests context.principal.kind == agent starts to match when the first credential for an agent exists. The guide must say so (task 2.3).

## Structure

The allowlist of subjectKind is the only source of PrincipalFacts.Kind. For each known identity kind that may write, it returns one gate kind. For any other value it returns identity.ErrDenied.

## Risks

- A stored agent kind without a creator and time would be a hidden rule and break the grant audit trail.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | Boundary check: the subject source reads the stored principal and fails closed on an unknown kind and on a disabled principal. | Give a stored principal with the kind evil: state.write denies with gate.denied and does not fall back to person. |
| service | Service check: subjectKind returns a gate kind for the known kinds that may write, and an error for each other kind, an agent included. | Call subjectKind with an unknown kind and with agent: it errors also when the adapter check is removed. |
| HTTP handler | Handler check: the tool adapter renders the denial in the shape of its tool and names no kind. | Send a write by an agent: the answer has gate.denied and not the word agent. |
