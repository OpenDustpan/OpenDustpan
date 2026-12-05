Roadmap: `docs/roadmap.md:782` (A revoke stops the work).

## Re-scope (ADR 402, 2026-12-05)

ADR 402 accepted RFC 139. Dusty has no delegation now. Dusty acts in a Dusty session, on approvals, session approvals and approval rules of the person. A standing object of scheduled work has a standing approval. This change was written for the end of a delegation. It now covers the end of each of these objects. The stop reason of RFC 121 decision 33 (`delegation-ended`) and the error code `delegation.ended` are withdrawn. RFC 139 item 21 gives the reason `approval-ended` for a standing object. RFC 139 item 9 gives `approval-unavailable` for a step that nobody can answer.

## Why

**Persona: developer.** A developer lets Dusty work and later must stop it. The developer ends the Dusty session, deletes an approval rule, revokes an hours approval or ends a standing approval. The developer then checks that the work stopped, and reads the audit entries that prove that the next step was not allowed.

The user path this change must make work:

1. **API.** End the session, revoke the approval or delete the rule with the routes of the re-written `person-delegates-dusty`. The answer shows the end time and the cause.
2. **API.** Read the standing objects of a standing approval that ended: a run trigger, a drift schedule or a scheduled change is disabled with the reason `approval-ended` (RFC 139 item 21).
3. **API.** Send one more agent step that only the ended object allowed, and read the result. With a live session the step asks again. With no live session it is denied with `approval-unavailable` (RFC 139 item 9).
4. **Docs page.** Read the section on the end of approvals in the audit log guide, and run the verify command as written.
5. **Console.** Read the end entry and each denial entry with the agent, the session, the approval ID and the cause. The console pages are in the console repository.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An agent step that only an ended approval, rule or session allowed, with no live session to ask | 403 with the reason `approval-unavailable` (RFC 139 item 9). The text names the approval ID, the cause of the end, and no secret. | `GET /api/audit/entries` |
| The store cannot read the approval or the rule | The step gets `ask`, and `deny` with `approval-unavailable` when nobody can answer (RFC 139 item 9). During a database gap the answer is 503 with `Retry-After: 5` (ADR 298 decision 2). | `GET /api/audit/check` |

Evidence for the claims above:

- No Dusty session, agent approval or agent approval rule exists on main. Proof: `rg -n 'approval-ended|approval-unavailable|DustySession' -g '*.go' .` prints nothing. The type `gate.ApprovalRule` on main is the rule of a change gate, not an agent rule. The GLOSSARY term "Approval rule" names it. The objects come from the re-written `person-delegates-dusty`.
- The audit log has read and export routes and guides on main. Proof: `internal/api/audit/routes.go:49` (`/api/audit/entries`), `e2e/audit_export_test.go` and `docs/guides/audit-log.md`.
- The run loop of Dusty has ports and no adapter yet (`docs/roadmap.md`, "Accepted designs that wait for adapters").

## What Changes

- Each agent step checks the approvals, the rules and the session again, in the order of RFC 139 item 8, at the point of use. The server holds no cache of an allow verdict. An ended object matches no step.
- The end of a Dusty session (RFC 139 item 5) ends each session approval and each unused "allow once" approval of the session. A Dusty run of the session ends at its next step or before its next tool call. Its stop reason is open question 7.
- The end of a standing approval (expiry, delete or revoke) disables each standing object that it covers, with the reason `approval-ended` (RFC 139 item 21). A job that the object would start does not start.
- An "allow for N hours" approval ends at the grant time plus N hours, or earlier on revocation (ADR 402 decision 3). It also ends earlier at each of three causes (ADR 402 decision 3): an administrator disables the person, the agent Dusty, or the namespace grant that the approval uses. Each end writes one audit entry with the cause and the approval ID. A sign-out or the end of the Dusty session does not end it.
- A running phase gets the result of the check at its next call with the job token, with the rule of ADR 354 decision 2 as ADR 402 extends it. An installation setting holds this behavior. The API shows the effective value (open question 1).
- Each denial writes one audit entry that names the agent, the session, the approval ID and the cause. The shape is the one of `every-step-audited`.
- An agent never ends an approval, a rule or a session of a person. The action has the agent class `never` (RFC 121 decision 20 (e), kept by RFC 139 item 9). A request of an agent is refused and written as a denial.
- Add the reasons `approval-ended` and `approval-unavailable` to the GLOSSARY entry "Stop reason" (done in this pull request).

Out of scope:

- The Dusty session, the approval, the session approval, the approval rule and the hours approval as stored objects, with their routes and the audit entries of their create and grant. They are in the re-written `person-delegates-dusty`.
- The agent audit entry shape and the chain check. They are in `every-step-audited`.
- Drafting and confirming a change order. They are in `dusty-proposes-change-order` and `person-confirms`.
- The notices before the expiry of a standing approval (RFC 121 decision 15, kept by RFC 139 item 21).
- Whether an "allow always" rule also ends when the person, the agent or the grant is disabled. ADR 402 decision 3 says "the same as an "allow always" rule". RFC 139 item 12 does not write this rule for an "allow always" rule. Open question 8.

Depends on:

- `person-delegates-dusty`, re-written after ADR 402 (the session, the approvals, the rules, the hours approval and the check order). The re-written change does not exist yet.
- `every-step-audited` (the shape of the denial entry).
- A change that makes a job, a trigger, a schedule and a Dusty run carry the session ID or the standing approval ID. No such change is in `openspec/changes/` on 5 December 2026. It is a dependency to be written.

## Usability

Where the path still costs the person time or surprises them:

- The end answer says which object ended and the cause. The work list shows what stopped and what finished. A confirmed phase that finishes shows as such, so the person does not read it as a failure.
- A denied agent step names the cause of the end and the one command that lists the entries.
- An hours approval outlives a sign-out. The console shows its expiry time and a revoke button, so the person does not think that a sign-out ended it.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Revoke checks the object before it revokes. (`pkg/access/access_test.go:1163 (TestRevokeChecksTheObject)`)
- Grants on a principal take act-as actions only in a pin test. (`pkg/access/delegation_pin_test.go:58 (TestGrantOnAPrincipalTakesDelegationActionsOnly)`)
- The audit hash chain walks from a start sequence. (`pkg/audit/chain_test.go:259 (TestChainWalkStart)`)
- The audit entries have a read route and a check route. (`internal/api/audit/routes.go:49`)

## ADR check

Each quote is copied from the file in `docs/adr/`. The owner tags, the "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged: "Decided by the project owner on 7 November 2026").

- Decisions that apply: 2 (extended by ADR 402) and 6 (changed by ADR 402). Changed by: ADR 402. Chain to the end: ADR 402. Current rule: this ADR, with ADR 402.
- Quote, decision 2: "A phase that the person confirmed finishes, because the person saw and allowed that exact plan. No new phase starts. Every phase that was not confirmed stops at its next call. This is configurable: an installation setting holds the behavior, with the recommended value as the default. The API shows the effective value."
- Quote, Changed by: "ADR 402 extends decision 2: a revocation is also the end of an approval or of a Dusty session."
- Effect: the stop of running work follows decision 2 for each end of an approval, a rule or a session. The roadmap text "all running work of the delegation stops" differs from it for a confirmed phase (open question 5).
- Conflict: none with the ADR. See open question 5 for the roadmap.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged: "Records the decision of the project owner of 5 December 2026 on RFC 139").

- Decisions that apply: 3, 6 and 7 (current). Changed by: -. Chain to the end: none. Current rule: this ADR.
- Quote, decision 3: "It ends at the time of the grant plus N hours, or earlier when the person or an administrator revokes it."
- Quote, decision 3: "The causes are that an administrator disables the person, the agent Dusty or the namespace grant that the approval uses. Each of these ends writes an audit entry with the cause and the approval ID."
- Quote, decision 3: "It does not end at sign-out or at the end of the Dusty session."
- Quote, decision 7: "Items 1 to 24 of the "Proposal" of RFC 139 apply."
- Quote, Consequences: "The changes cannot be spec-ready until the PM records these two points."
- Effect: the ends of a session (item 5), of a standing approval (item 21) and of an hours approval apply. The reasons are `approval-ended` and `approval-unavailable`. The hours approval has three more causes of an end, each with its entry.
- Conflict: none.

**RFC 121, accepted by ADR 354 decision 6 (owner, 2026-11-07), as ADR 402 changes it.** ADR 402 changes decision 6: "RFC 139 replaces or recasts RFC 121 decisions 9 to 16, 19, 23, 31 to 34 and 51."

- Decision 20 (e): an action that "creates, renews, widens or revokes a delegation" has the agent class `never`. RFC 139 item 9 keeps the never class.
- Effect: the agent cannot end an approval, a rule or a session. Decisions 16, 31, 33 and 34 apply only as RFC 139 items 5, 8 and 21 recast them.
- Conflict: none.

**ADR 120: Dusty, the built-in agent, runs on durable operations** (not owner-tagged).

- Decisions that apply: 14 (changed by ADR 354) and 19 (current). Changed by: ADR 128, 129, 210, 297, 311, 314, 354, 367. Chain to the end: ADR 128, 129, 210, 297, 311, 314, 354, 367, 190, 222, 227, 286, 247, 301, 333, 357, 225, 299, 300, 344, 365, 335, 351, 320, 339, 373, 385, 372, 328, 359, 368, 377, 332, 376. Current rule: this ADR, with ADR 128, 129, 210, 297, 311, 314, 354, 367.
- Quote, decision 19: "The holder of the turn gets the cancel at its next write. Its step context ends, so a model call in flight stops."
- Quote, decision 19: "A cancel never undoes a change that a job applied."
- Effect: a run of an ended session ends at its next write boundary, as a cancel does. A change that a job applied stands.
- Conflict: none.

**ADR 385: A fresh step is opt-in** (owner-tagged) and **ADR 227: One fresh-authentication window** (decisions 2 and 3 are owner-tagged).

- ADR 385: current rule this ADR; changed by -. ADR 227: current rule this ADR, with ADR 301, 320, 339, 354, 373, 385.
- Quote, ADR 385 decision 7: "ADR 354 stays: an agent never has a fresh authentication, and an agent holds no right that a person has."
- Effect: whether a revoke needs a fresh step is open question 2. No ADR line names a revoke.
- Conflict: none known.

**ADR 298: PostgreSQL failover readiness** (not owner-tagged).

- Decisions that apply: 2 (current). Changed by: ADR 337 changes decision 9. Chain to the end: ADR 337. Current rule: this ADR, with ADR 337.
- Quote, decision 2: "Requests fail fast with 503."
- Effect: a refusal that needs the database during a gap answers 503.
- Conflict: none.

## Open questions

Open questions: 8, parked

The questions below are not decided. No ADR line and no RFC line settles them. The owner decides each one. This change is not spec-ready until each one has an answer in a repository record.

1. **What is the shape and the name of the setting of ADR 354 decision 2?** The ADR says "an installation setting holds the behavior" and gives the recommended behavior as the default. Options:
   - (a) A boolean `agent.finishConfirmedPhase`, default true. Cost: two behaviors only. A third behavior, such as "stop at once, also a confirmed phase", is the value false and nothing else.
   - (b) An enum with the values `finish-confirmed` and `stop-now`, default `finish-confirmed`. Cost: one more word to document. A later third value does not break a stored value.
   - (c) A part of the installation agent policy of RFC 121 decision 19 when its slice lands. Cost: this change has no setting until then, and the behavior is fixed in code, which ADR 354 decision 2 forbids.
   - Decides: the owner.
2. **Does the end of an approval, a rule or a session need a fresh step?** RFC 121 decision 14 named create, renew and widen, and decision 17 named revoke with no step. ADR 402 recasts decision 14. ADR 385 decision 2 does not list a revoke. Options:
   - (a) No step on revoke, in any setting. Cost: a stolen console session can end an approval, which stops work and makes no new right. The cut is the fast path in an emergency.
   - (b) A step when `freshAuthEnabled` is on. Cost: a person with no factor, with the setting on, cannot revoke their own approval (ADR 301 decision 4: "No factor, no fresh step"). An administrator with `server:manage-access` can.
   - (c) A step always. Cost: the same as (b) with the setting off, and it contradicts "off means no step" (ADR 385 decision 2).
   - Decides: the owner. The old provisional answer of this change was (c). It is withdrawn.
3. **Does an end stop idle and queued work at once, or at the next check?** RFC 139 item 21 disables a standing object "at the end". A queued job that no claim picks up and an idle run do not check. Options:
   - (a) Only the next check. Cost: a queued job stays "queued" in the list until a claim reads it, so the list may show a job that will not run.
   - (b) The end transaction disables the standing objects and cancels the queued work of the object that ended, and a sweep covers the ends by time (expiry, idle timeout). Cost: a write of many rows inside the end, and a sweep with a fence.
   - Decides: the owner.
4. **Does each denial write its own entry when a trigger is denied again and again?** RFC 139 item 19 writes an entry for each event. A schedule that fires every minute writes 1440 entries a day for one ended approval. Options:
   - (a) One entry for each denial. Cost: the log grows with the schedule, until the trigger is disabled. RFC 139 item 21 disables a standing object at the end, so the number is one for each trigger after the first denial.
   - (b) One entry for each approval and cause in a period that a setting holds. Cost: one more setting, and the chain does not show each refusal.
   - Decides: the owner.
5. **The roadmap step 5 differs from ADR 354 decision 2.** The step says: "all running work of the delegation stops". After ADR 402 the step also names a delegation that no longer exists. ADR 354 decision 2 says that a confirmed phase finishes by default. The ADR "Consequences" changed step 3 of the exit test and did not name step 5. Options:
   - (a) Change the text of step 5 in `docs/roadmap.md` to name the confirmed phase and the setting. Cost: a roadmap edit that the owner approves.
   - (b) Keep the text and make the default of the setting `stop-now`. Cost: this contradicts the recommended default that ADR 354 decision 2 gives.
   - Decides: the owner. This change does not edit `docs/roadmap.md`.

6. **What does an "allow for N hours" approval match, and how does the server keep it?** ADR 402 "Consequences" keeps this open for the PM. The choices are the action, the object or the namespace, and an approval rule of RFC 139 item 7 or an approval object of its own. The tests of the three causes need the stored shape. Decides: the PM, then a repository record.
7. **What is the stop reason of a Dusty run when its session ends?** RFC 139 item 5 lists the causes of the end of a session. It does not name the stop reason of a run. RFC 139 item 21 names `approval-ended` only for a standing object. Options:
   - (a) The NEW reason `session-ended`, with the cause of the session end in the entry. Cost: one more reason in the GLOSSARY.
   - (b) The reason `approval-ended` for each end. Cost: a run that ended at sign-out shows "approval ended", which is not what the person did.
   - Decides: the owner.
8. **Does an "allow always" rule end when an administrator disables the person, the agent Dusty or the namespace grant?** ADR 402 decision 3 says that an hours approval ends at these three causes "the same as an "allow always" rule". RFC 139 item 12 gives the lifetime of a rule as "Until the person deletes it, or its expiry". It does not name these causes. With (b), a disabled agent or person still cannot act, because each step checks the grants of the person and of Dusty first (RFC 139 item 18). Options:
   - (a) Yes: each of the three causes ends each rule that it touches, with an entry. Cost: a person who is enabled again must make the rules again.
   - (b) No: the rule stays and matches nothing while the person, the agent or the grant is disabled. Cost: a rule comes back to life when an administrator enables the object again.
   - Decides: the owner. This change writes the three causes for the hours approval only.

Questions considered and answered:

- May an agent end an approval, a rule or a session of its person? No. RFC 121 decision 20 (e), kept by RFC 139 item 9.
- Does a revoke undo a finished tool call? No. ADR 120 decision 19: "A cancel never undoes a change that a job applied."
- What happens to a draft change order of the ended session? The change `dusty-proposes-change-order` owns it (its open question 3).
- What is the reason of a standing object that an end disabled? `approval-ended` (RFC 139 item 21). `delegation-ended` of RFC 121 decision 33 is withdrawn by ADR 402.
- Does a sweeper with a 30 second period and a fenced lease belong to this change? No line asks for it. Open question 3 asks whether any sweep exists. The earlier draft named the numbers without a source, and they are removed.
- What if the store cannot read an approval or a rule? The step gets `ask`, and `deny` with `approval-unavailable` when nobody can answer (RFC 139 item 9). During a database gap the answer is 503 (ADR 298 decision 2).
- Does a sign-out end an hours approval? No. ADR 402 decision 3.
- Is an hours approval renewed? No. A new grant is a new approval with a new ID (ADR 402 decision 3).
- Who may revoke, and what happens on unknown ID, repeat and restore? The re-written `person-delegates-dusty` owns it. An approval has no restore: a new approval has a new ID.
