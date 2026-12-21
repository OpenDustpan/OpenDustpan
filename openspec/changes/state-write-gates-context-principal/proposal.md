Issue: #2321.

## Why

**Persona: namespace administrator.** A namespace administrator wants to keep agents off sensitive stacks and workspaces with a state.write gate on context.principal.kind == agent. Today the server refuses each agent before a gate runs, and the audit log does not say that the caller was the cause. When an agent can prove who it acts for, the gate must see the kind agent.

The user path this change must make work:

1. **Docs page.** Read docs/guides/state-write-gates.md and write a forbid gate with context.principal.kind == agent.
2. **API.** Store the gate with PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id} and list it back.
3. **CLI.** Run the Pulumi CLI against the server. A person passes the gate. A caller that the server refuses gets a denial, and the audit entry gives the reason.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| state.write denied by an agent-only forbid gate when the caller is an agent | Gate denies with gate.denied and the text names the failing gate; run the list command to read the gate. | `GET /api/dustpan/v1/namespaces/{namespace}/gates` |
| gate with context.principal.kind == agent fails to parse | Gate text fails with gate.invalid and names the bad policy; run the set command to fix the gate text. | `PUT /api/dustpan/v1/namespaces/{namespace}/gates/{id}` |
| state.write by a caller with an unknown kind, the kind agent or a disabled principal | Call fails with gate.denied and does not name the kind; the audit entry holds the reason. | `GET /api/audit/entries?organization={namespace}` |

Evidence for the claims above:

- gate.PrincipalAgent exists but only test code uses it outside its definition Proof: pkg/gate/facts.go:180:	PrincipalAgent   PrincipalKind = "agent" and rg -n -F gate.PrincipalAgent gives 1 match in pkg/gate/gatetest/run_engine.go:556
- The subject source refuses a caller of the kind agent and a caller of an unknown kind with identity.ErrDenied. Proof: subjectKind and eligibleRecord in pkg/dustpan/stateguard.go
- identity.Kind has the kinds person, service, workload and agent. Proof: pkg/identity/identity.go

## What Changes

- Now: the audit entry of a refused subject gives a fixed reason that tells it from the denial of a gate. Main writes one entry already, and its reason is only the code gate.denied.
- After a credential that proves the agent and the person of the Dusty session or of the approval (ADR 402) exists: principalSubjects.Subject gives gate.PrincipalAgent for a caller with that credential
- GuardStateWrite carries kind agent into PrincipalFacts.Kind at state.write
- docs/guides/state-write-gates.md says when a gate sees agent

Out of scope:

- Definition of identity.KindAgent (on main from the archived change agent-shapes-before-first-tag), the creation and the ceiling grants of Dusty (on main from the archived change dusty-agent-principal-on-model-connect), and the approvals and the ends of the Dusty session (RFC 139, owned by person-delegates-dusty and revoke-stops-work)
- Change-order approvals and confirmation behavior
- MCP endpoint and stdio proxy work

Depends on:

- The capability that makes a credential that proves the agent and the person of the Dusty session or of the approval (ADR 402), for the agent fact only. No change specifies it yet. The delegation of person-delegates-dusty is withdrawn, and that proposal names a new capability in its place. The audit reason does not wait for it.
- dusty-agent-principal-on-model-connect (archived 2026-12-05): it stores Dusty as a principal of the kind `agent`.
- agent-shapes-before-first-tag (archived 2026-11-15): it adds `identity.KindAgent` and makes `principalSubjects.Subject` refuse it with `identity.ErrDenied`. This change keeps that refusal for each caller with no proof.

## Usability

Where the path still costs the person time or surprises them:

- The path still costs time because the administrator must learn that person and service share one gate value while agent has its own value.
- The guide surprises when an old gate that tested agent suddenly starts to match after the upgrade. Task 2.3 puts this in the guide.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- GuardStateWrite copies the subject kind into Change.Subject and PrincipalFacts.Kind (`pkg/gate/statewrite.go:65 (func Service.GuardStateWrite)`)
- PrincipalFacts carries the principal kind for gate evaluation (`pkg/gate/facts.go:322 (func record)`)
- The gate facts define person, service and agent kinds (`pkg/gate/facts.go:180 (func GroupsOf)`)
- principalSubjects.Subject builds the gate subject from the identity principal (`pkg/dustpan/stateguard.go:335 (func principalSubjects.Subject)`)
- identity.Kind defines person, service, workload and agent (`pkg/identity/identity.go` (type identity.Kind))

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged (all decisions)).

- Decisions that apply: 1 (extended by ADR 402).
- Changed by: ADR 402 changes decisions 3 and 6 and extends decisions 1 and 2. Chain to the end: ADR 402.
- Current rule: this ADR, with ADR 402.
- Quote: "The person who delegated may confirm (owner, 2026-11-07). Question 1. The person who delegated (Alice) may confirm a change that her own agent proposed, by default."
- Effect: The agent stays a principal of its own kind. The state.write facts tell the agent caller from the person, so that gates can tell them apart.
- Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged (all decisions)).

- Decisions that apply: 7 (current), and the Changes item that extends ADR 354 decision 1.
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Extends ADR 354 decision 1: the person who delegated is now the person of the Dusty session or of the standing approval."
- Quote, decision 7: "Items 1 to 24 of the "Proposal" of RFC 139 apply."
- Effect: Dusty acts on approvals, not on a delegation. So the proof of an agent names the person of the Dusty session or of the approval. A stored kind `agent` is no proof, and this change does not map it alone.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Why does main refuse an agent and not map it? A stored kind proves no person, and no credential for an agent exists. ADR 354 decision 6 accepts RFC 121, which checks the action once for the person and once for the agent. So the mapping waits (decision of the project lead, 2026-12-21).
- Should the fix remove gate.PrincipalAgent? No. The roadmap keeps the agent kind and the owner kept it. A gate with the kind agent is valid today and matches no caller.
- Should this change create agent principals? No. The archived change dusty-agent-principal-on-model-connect creates Dusty with its ceiling grants, creator and time.
- What error does an unknown principal kind give? The code gate.denied, as for each refused subject, and never the rights of a person. The answer does not tell the caller which check failed. The audit entry does.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
