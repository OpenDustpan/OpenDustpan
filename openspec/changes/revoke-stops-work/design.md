## Context

ADR 402 accepted RFC 139. Dusty acts in a Dusty session, on approvals, session approvals, approval rules and the autonomy level of the person. A standing object has a standing approval. An "allow for N hours" approval lives past the session. The end of each of these objects is a permission cut. The check lives in stored state that the server reads at each step, not in a cached allow verdict. The objects and their routes come from the implementation of `dusty-approval`. The denial entry comes from `every-step-audited`. The work that carries a session ID or a standing approval ID comes from a change that is a dependency to be written (see the proposal).

ADR 406 (owner, 2026-12-05) answers six of the seven open points of the earlier draft. ADR 442 settles the last point. An hours approval has its own object and an exact match.

## Decisions

1. **Stored state, checked at each step.** Each agent step runs the order of RFC 139 item 8 in the same transaction as the work claim or the write. An ended approval, rule or session matches no step. The step then falls to `ask`, or to `deny` with `approval-unavailable` when nobody can answer (RFC 139 item 9). The service holds no allow cache.
2. **One reason for a standing object.** A standing object that an end disabled carries the reason `approval-ended` (RFC 139 item 21). The cause of the end (`revoked`, `expired`, `person-disabled`, `agent-disabled`, `grant-disabled` and the others) stays on the approval row and in the entry. A run of an ended session stops with the NEW reason `session-ended`, and its entry names the cause of the session end (ADR 406, D1-1).
3. **The hours approval has its own ends.** It ends at the grant time plus N hours, on revocation, and at each of the three causes of ADR 402 decision 3: an administrator disables the person, the agent Dusty, or the namespace grant that the approval uses. The disable transaction ends each hours approval that the disabled object touches, and writes one entry for each with the cause and the approval ID. A sign-out and the end of the Dusty session do not end it.
3a. **An "allow always" approval ends at the same three causes.** ADR 402 decision 8 (owner, 2026-12-05). The disable of the person or of Dusty ends each "allow always" approval that it touches, in the same transaction. The revoke of the namespace grant ends each one that uses the grant, in the same transaction. Each end writes one entry with the cause and the approval ID.
4. **A confirmed phase follows the setting.** At the next call with a job token, the check reads the effective value of the setting of ADR 354 decision 2. The setting is an enum with the values `finish-confirmed` (the default) and `stop-now` (ADR 406, D1-3). With `finish-confirmed`, a phase that the person confirmed finishes, no new phase starts and a phase that was not confirmed stops. With `stop-now`, each phase stops at its next call.
5. **Fail closed.** A store error while the server reads an approval or a rule gives `ask`, and `deny` with `approval-unavailable` when nobody can answer (RFC 139 item 9). In a database gap the answer is 503 with `Retry-After: 5` (ADR 298 decision 2).
6. **The agent cannot end an approval.** The end of an approval, a rule or a session has the agent class `never` (RFC 121 decision 20 (e)). This change adds a test that an agent request to these routes is refused.
7. **An end takes effect at once** (ADR 406, D1-5). The end transaction disables each standing object of the object that ended, with the reason `approval-ended`. In the same transaction it cancels each queued job and each idle run of that object. A fenced sweep covers the ends by time (expiry, idle timeout). The sweep holds a lease with a fence, and the store refuses a write with a stale fence. A confirmed phase follows decision 4.
8. **No fresh sign-in on an end** (ADR 406, D1-4). The routes that end an approval, a rule or a Dusty session never ask for a fresh step, with `freshAuthEnabled` on or off. They still check the grant of the caller and the agent class `never`.
9. **A denial disables the standing object** (ADR 406, D1-6). Each denial writes one entry. When the denied step came from a standing object, the denial transaction also disables that object with the reason of the denial (`approval-ended` or `approval-unavailable`). The standing objects are a run trigger, a drift schedule and a scheduled change (RFC 139 item 21). The disable is an automatic action. It writes its own entry that names the server as the actor, the object, the denial entry and the reason. The "why" answer of the disabled object names the denial entry. A failed write of either entry refuses the step and leaves the object as it was, and the next start tries again.

## Structure

The work types that carry a session or a standing approval hold its ID only. They get no field that decides liveness. The only way to a live value is the check of RFC 139 item 8. The disable of a person, an agent or a grant ends the hours approvals in its own transaction. The disable of a person or an agent, and the revoke of a grant, end the "allow always" approvals in their own transaction. So no such approval outlives the object that it uses.

## Risks

- A runner keeps a claim across the end and writes one more step. The claim checks at each write boundary, and the boundary refuses.
- A scheduled start happens between the end and the next read. The start checks inside the start transaction and refuses.
- A disable of a namespace grant touches many hours approvals. The disable transaction writes one entry for each. The number is at most the number of live hours approvals that use the grant.
- A confirmed phase finishes after the end. This is the owner's choice (ADR 354 decision 2) and the setting can change it. The work list shows it.
- A trigger that fires every minute could fill the log. The first denial disables it (decision 9), so one trigger writes one denial entry and one disable entry.
- The end transaction writes many rows when the object covers much queued work. The number is at most the number of standing objects and queued jobs of that object.
- Two sweep instances run at the same time. The fence refuses the write of the stale one.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service runs the check in the same transaction as the claim, holds no allow cache, and gives `deny` with `approval-unavailable` when the object ended and nobody can answer. | End the approval between the claim read and the tool write. The write is refused and the entry names the approval ID and the cause. |
| disable path | The disable of a person, of the agent Dusty and of a namespace grant, end each hours approval that they touch. The disable of a person or of Dusty, and the revoke of a namespace grant, end each "allow always" approval that they touch. Each end is in the same transaction. | Disable each of the three objects in turn while an hours approval is live. Disable the person, disable Dusty and revoke the grant in turn while an "allow always" approval is live. The next step under each is not allowed, and one entry with the cause and the approval ID exists for each. |
| HTTP handler | The handler checks at the point of use for the object of the request and fails closed on a store error. | Send one agent step after the end with a valid credential and no live session. The handler answers 403 `approval-unavailable` and writes the entry. With the database blocked, it answers 503. |
| port adapter | The store adapter maps an ended row to "no match" and a store error to an error. It stores no verdict. | Replay the bytes of an earlier allow answer after the end. The adapter returns no match and the step is not allowed. |
| end routes | The agent class `never` refuses a request of an agent to end an approval, a rule or a session. | Send an end request with the credential of an agent. It is refused, no row changes and a denial entry exists. |
| end transaction | The end disables the standing objects and cancels the queued work in the same transaction as the end. | End an approval that has a queued job and a trigger. After the commit, the job is canceled, the trigger is disabled with `approval-ended`, and no claim picks up the job. |
| sweep | The sweep of ends by time holds a fenced lease. The store refuses a write with a stale fence. | Run two sweeps with a stale fence on one. The stale write is refused and no row changes twice. |
| standing object disable | A denial of a step from a run trigger, a drift schedule or a scheduled change disables that object in the denial transaction, with its own entry. | Deny a step from each of the three objects. Each is disabled, and one denial entry and one disable entry exist for each. The disable entry names the server, the object, the denial entry and the reason. The "why" answer names the denial entry. Fire the trigger again: it starts no job. |
