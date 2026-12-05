## Context

Dusty drafts in a live Dusty session, as a step of the action family `propose` (RFC 139 item 23). The person confirms the draft in `person-confirms`. The change order package is not on main. ADR 406 (owner, 2026-12-05) decides the draft state, the action names, the end of a session and the error codes.

## Decisions

1. **The server checks the draft write.** The draft write runs the check order of RFC 139 item 8 in the same transaction as the write, with the grants of the person and the ceiling of Dusty. An ended session or approval allows nothing. With no live session, `ask` becomes `deny` with `approval-unavailable` (RFC 139 item 9).
2. **The proposer is the person.** The draft stores the stable ID of the person, of the agent, of the Dusty session and of the approval (ADR 362 decision 1, RFC 121 decision 26, ADR 402 decision 5).
3. **One effect for one key.** A repeat of the draft write with the same run, turn and call index returns the first draft (ADR 120 decision 11).
4. **No approval.** The draft records no approval (ADR 299 decision 35).
5. **A draft is a change order in the state `draft`** (ADR 406, D2-1). The state is a column of the change order row. Each reader of change orders for review rules, approvals, applies and gates selects only the states after `draft`. The list and read routes return the state.
6. **Two actions** (ADR 406, D2-2). The draft write needs `changeorder:draft` (NEW) and the reach of the person on each unit of the draft. The confirm needs `changeorder:confirm` on the namespace (in `person-confirms`).
7. **The draft outlives the session** (ADR 406, D2-3). The end of a session or an approval does not touch a `draft` change order.
8. **Fail closed on the audit write** (ADR 406, D2-6). The draft row and its audit entry are in one transaction. When the entry cannot be written, the server rolls back and answers 503 with the NEW code `audit.entry-write-unavailable`. A refusal answers 403 `access.denied`.

## Structure

The draft is built only by a constructor that needs the person, the agent, the session, the approval ID and the key. A draft with no session cannot be built. The state is an unexported field. Only the constructor sets `draft`, and only the confirm of `person-confirms` moves it on. The query of each review rule, approval, apply and gate names the states that it reads, so a new state is not read by default.

## Contract

- State: the change order gets the state `draft`. The list and read routes of change orders return it in the field `state`.
- Action: `changeorder:draft` (NEW) for the draft write, with the reach of the person on each unit.
- Errors: 403 `access.denied` for a refused draft. 503 `audit.entry-write-unavailable` (NEW) when the audit entry cannot be written.
- The routes come from the change order package, a dependency to be written. This change adds the state and the draft write to them.

## Risks

- The agent drafts for a unit that no approval or rule covers. The check order runs at the draft and again at the confirm.
- The draft is read as an act of the person. The draft names the agent, the session and the approval.
- A reader of change orders forgets the state and acts on a draft. Each such reader names its states, and a test per reader sends a draft to it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service runs the check order for the unit and refuses when it does not give allow. | Draft after the end of the session, with a deny rule for the unit and with a forged approval ID. Each is refused and stores nothing. |
| port adapter | The adapter stores the draft with the person, the agent, the session and the approval ID, and enforces one row for each key. | Write two drafts with one key and check that one row exists. |
| HTTP handler | The handler requires authentication and checks the action at the point of use for the unit. | Send a draft with a token that lacks `changeorder:draft`, and one that lacks the reach on one unit. Each gets 403 `access.denied` and a denial entry. |
| readers of change orders | Each review rule, approval, apply and gate reads only the states after `draft`. | Put a `draft` change order in front of each reader. Each ignores it: no review request, no approval, no apply and no gate run. |
| audit write | The draft and its entry are in one transaction. | Fail the audit write. The answer is 503 `audit.entry-write-unavailable` and no draft row exists. |
