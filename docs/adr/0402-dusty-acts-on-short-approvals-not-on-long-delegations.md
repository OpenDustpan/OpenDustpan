# 402. Dusty acts on short approvals, not on long delegations

Status: accepted · 2026-12-05. Records the decision of the project owner of 5 December 2026 on RFC 139. Decision 3 holds bounds that the PM set at the owner's request

Changed by:

- ADR 406 extends decision 7: the stop reason, the start, the fresh sign-in and the denials. They apply at the end of an approval or a Dusty session.
- ADR 442 extends decision 3: the stored form, the deny on an unknown state and a use entry.

Changes:

- Changes ADR 354 decision 3: the lifetimes of a delegation apply only to two objects. These are a standing approval of scheduled work and the token family of an outside client. Dusty has no delegation.
- Changes ADR 354 decision 6: RFC 139 replaces or recasts RFC 121 decisions 9 to 16, 19, 23, 31 to 34 and 51. "There is no 'do not ask again'" no longer applies.
- Extends ADR 354 decision 1: the person who delegated is now the person of the Dusty session or of the standing approval.
- Extends ADR 354 decision 2: a revocation is also the end of an approval or of a Dusty session.
- Changes ADR 380 decision 1: the seventh field of the agent block is `approvalID`, the ID of the object that allowed the step.

## Context

ADR 354 accepted RFC 121. A person gave Dusty a delegation: a stored record with a mode, a scope and a lifetime. The lifetime was 30 days by default and 90 days at most. Each write that the mode held asked the person again, with no "do not ask again".

On 5 December 2026 the project owner asked for short approvals. A coding harness gives these for a tool call: "allow once", "allow for the session" and "allow always". [RFC 139](../rfc/0139-dusty-acts-on-short-approvals.md) compares six coding harnesses. It proposes approvals for each action with three scopes, an autonomy level of the person and an administrator ceiling. It keeps the never class, the typed actions and the stored, audited record of each step.

The owner answered the five open questions of RFC 139 on 5 December 2026: "all approved as recommended except 2. (b) Also allow "for N hours"." The owner asked the PM to set the bounds of the "for N hours" scope. On the same day the owner answered the scope of these approvals: option (a), the same action on the same object. The owner also answered that an "allow always" approval ends when an administrator disables the person, disables Dusty, or revokes the namespace grant (decision 8).

No tag shipped a delegation or an agent block, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **Three scopes, off for `operate` by default (owner, 2026-12-05).** Question 1, option (a). A person answers an approval request with one of the scopes "allow once", "allow for the session" and "allow always". The administrator can turn off the session and the always scopes for each action family. By default they are off for the action family `operate`. "Allow once" is always offered.
2. **The expiry of "allow always" (owner, 2026-12-05).** Question 2, option (b). An "allow always" rule takes an expiry from the list 1 day, 7 days, 30 days and no expiry. The default choice is 7 days. An administrator setting caps the longest expiry. A Dusty session has an idle timeout of 30 minutes and a maximum length of 8 hours, both settings.
3. **The scope "allow for N hours" (owner, 2026-12-05).** The owner also allows a scope "for N hours". The PM set its bounds at the owner's request:
   - N is a whole number from 1 to 24. The administrator cap of decision 2 also limits N. The server refuses an N above the cap. It does not clamp N to the cap. The console offers only the values that the server allows.
   - The administrator can turn the scope off for each action family. By default it is off for the action family `operate`, as the session and the always scopes are.
   - It does not end at sign-out or at the end of the Dusty session. This is the difference from the session scope. It ends at the time of the grant plus N hours, or earlier when the person or an administrator revokes it.
   - It also ends earlier when one of three causes occurs. The causes are that an administrator disables the person, the agent Dusty or the namespace grant that the approval uses. Each of these ends writes an audit entry with the cause and the approval ID. (Bounds agreed by the PM and the lead, 2026-12-05.)
   - It matches the same action on the same object, by the stable ID of the object (ADR 362). It does not match another object of the namespace. The server stores the action and the object ID with the approval. (owner, 2026-12-05)
   - It is never renewed and never extended. A new grant is a new approval with a new approval ID.
   - The grant writes one audit entry. The entry holds the scope `hours`, N, the expiry time and the approval ID. Each action under it carries that approval ID. The "why" answer names the approval, its scope, its holder, its expiry time and its creator. The expiry writes an entry, and a revocation writes an entry.
4. **The lifetimes of ADR 354 decision 3 stay for two uses only (owner, 2026-12-05).** Question 3, option (a). The values of ADR 354 decision 3 apply only to two objects. These are a standing approval of scheduled work (RFC 139 item 21) and the token family of an outside client (decision 6).
5. **`delegationID` becomes `approvalID` (owner, 2026-12-05).** Question 4, option (a). The agent block of ADR 380 keeps seven fields in the same order. The seventh field is `approvalID`. It holds the stable ID of the object that allowed the step (ADR 362). That object is an approval, a session approval, an approval rule or the autonomy setting. It is empty when the step had no such object. The block keeps the text `agent/1`.
6. **Outside clients use the same model now (owner, 2026-12-05).** Question 5, option (a). An outside client gets the model of RFC 139. Examples are the MCP endpoint and a delegated token of RFC 121 decisions 37 to 41. The token family is the session, with the same ends. Each step needs an approval or a rule.
7. **The rest of the proposal (owner, 2026-12-05).** Items 1 to 24 of the "Proposal" of RFC 139 apply. Decisions 1 to 6 of this ADR replace the matching recommendations. The table "What this replaces or conflicts with" of RFC 139 gives the effect on RFC 121 and on ADR 354, 370, 380 and 385.
8. **The ends of an "allow always" approval (owner, 2026-12-05).** Three administrator actions end an "allow always" approval. They are: disable the person, disable Dusty, and revoke the namespace grant. Each end writes an audit entry that names the cause.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- Claude Code, Codex CLI, Cursor, Aider, Cline and GitHub Copilot, as RFC 139 "Research" reads them on 2026-12-05. They give three levels of answer (once, session, always) and the order deny, ask, allow. They also give an administrator tier that only tightens. Decisions 1, 2 and 7.
- None of these harnesses documents a time-boxed approval. Decision 3 adds one. Its bounds limit the added standing authority. The bounds are at most 24 hours, the administrator cap and no renewal. Each grant, use, expiry and revocation has an audit entry.

## Consequences

- RFC 139 has the status accepted, with a pointer to this ADR.
- The M10 changes that build on the delegation go back to the spec factory: `person-delegates-dusty`, `dusty-run-names-delegation`, `revoke-stops-work`, `every-step-audited`, `dusty-proposes-change-order`, `person-confirms`, `give-dusty-tools-comment-propose` and `state-write-gates-context-principal`.
- Before the first tag, the code changes three names. The field `DelegationID` of `audit.Origin` becomes `ApprovalID`. The column `delegation_id` of the audit table and the field of the backup table list become `approval_id`. The chain hash keeps the field in the seventh place.
- The scope of an "allow always" or "for N hours" approval is the same action on the same object, by stable ID (owner, 2026-12-05). The approval stores the action and the object ID. The design of each change can keep an hours approval as an approval rule of item 7 or as an approval object of its own. Both forms hold the same fields and the same audit entries.
- An administrator can end an "allow always" approval (decision 8) and an hours approval (decision 3). The change `revoke-stops-work` writes these ends for both scopes.

## Changelog

- 2026-12-05, amendment (ADR 406), with the owner's word of 2026-12-05:
  the words of decision 7 stay. ADR 406 decisions 1 to 7 add the stop
  reason `session-ended`, the start of a Dusty session, the setting of a
  confirmed phase, the ends and the denials.
