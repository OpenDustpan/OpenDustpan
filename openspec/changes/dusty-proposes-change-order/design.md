## Context

Dusty drafts in a live Dusty session, as a step of the action family `propose` (RFC 139 item 23). The person confirms the draft in `person-confirms`. The change order package, the draft state and the action names are not on main and not decided (see the open questions of the proposal).

## Decisions

1. **The server checks the draft write.** The draft write runs the check order of RFC 139 item 8 in the same transaction as the write, with the grants of the person and the ceiling of Dusty. An ended session or approval allows nothing. With no live session, `ask` becomes `deny` with `approval-unavailable` (RFC 139 item 9).
2. **The proposer is the person.** The draft stores the stable ID of the person, of the agent, of the Dusty session and of the approval (ADR 362 decision 1, RFC 121 decision 26, ADR 402 decision 5).
3. **One effect for one key.** A repeat of the draft write with the same run, turn and call index returns the first draft (ADR 120 decision 11).
4. **No approval.** The draft records no approval (ADR 299 decision 35).

## Structure

The draft is built only by a constructor that needs the person, the agent, the session, the approval ID and the key. A draft with no session cannot be built.

## Contract

The draft record, its state and its routes are open questions 1 and 2. This design adds no endpoint and no schema until the owner answers them.

## Risks

- The agent drafts for a unit that no approval or rule covers. The check order runs at the draft and again at the confirm.
- The draft is read as an act of the person. The draft names the agent, the session and the approval.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service runs the check order for the unit and refuses when it does not give allow. | Draft after the end of the session, with a deny rule for the unit and with a forged approval ID. Each is refused and stores nothing. |
| port adapter | The adapter stores the draft with the person, the agent, the session and the approval ID, and enforces one row for each key. | Write two drafts with one key and check that one row exists. |
| HTTP handler | The handler requires authentication and checks the action at the point of use for the unit. | Send a draft with a token that lacks the action and check the refusal. |
