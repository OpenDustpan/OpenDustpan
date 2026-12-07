## Context

Dusty drafts in a live Dusty session, as a step of the action family `propose` (RFC 139 item 23). The person confirms the draft in `person-confirms`. The change order package is not on main. ADR 406 (owner, 2026-12-05) decides the draft state, the action names, the end of a session and the error codes.

## Decisions

1. **The server checks the draft write.** The draft write runs the check order of RFC 139 item 8 in the same transaction as the write, with the grants of the person and the ceiling of Dusty. An ended session or approval allows nothing. With no live session, `ask` becomes `deny` with `approval-unavailable` (RFC 139 item 9).
2. **The proposer is the person.** The draft stores the stable ID of the person, of the agent, of the Dusty session and of the approval (ADR 362 decision 1, RFC 121 decision 26, ADR 402 decision 5).
3. **One effect for one key.** A repeat of the draft write with the same run, turn and call index returns the first draft (ADR 120 decision 11).
4. **No approval.** The draft records no approval (ADR 299 decision 35).
5. **A draft is a change order in the state `draft`** (ADR 406, D2-1). The state is a column of the change order row. The list and read routes return the state. Two kinds of reader keep a draft out:
   - Query readers select only the states after `draft`. They are the review rules, the gates, the merge queue, the schedules, the limit of open change orders and the dependency order.
   - By-ID paths that are not draft routes refuse a `draft` change order with 403 `access.denied` and one denial entry. They are the approval, the verdict, the signature, the plan job, the apply job, the job request, the merge queue entry and the schedule. The draft routes are the draft write, the read, the list and the confirm.
   - The state check runs after the authorization check of the path. A caller with no read on the change order gets the existing denial (404 or 403) and learns nothing about the state.
6. **Two actions** (ADR 406, D2-2). The draft write needs `changeorder:draft` (NEW) and the reach of the person on each unit of the draft. The confirm needs `changeorder:confirm` on the namespace (in `person-confirms`).
7. **The draft outlives the session** (ADR 406, D2-3). The end of a session or an approval does not touch a `draft` change order.
8. **Fail closed on the audit write** (ADR 406, D2-6). The draft row and its audit entry are in one transaction. When the entry cannot be written, the server rolls back and answers 503 with the NEW code `audit.entry-write-unavailable`. A refusal answers 403 `access.denied`.
9. **The code `audit.entry-write-unavailable` comes from `every-step-audited`** (lead-approved 2026-12-07). The rule is: the first change to land owns the code. This change depends on `every-step-audited`, so that change lands first and adds the code to the catalog, the golden file, the error code reference and the generated files. This change uses the code and adds none of it.

## Structure

The draft is built only by a constructor that needs the person, the agent, the session, the approval ID and the key. A draft with no session cannot be built. The state is an unexported field. Only the constructor sets `draft`, and only the confirm of `person-confirms` moves it on. The query of each query reader names the states that it reads, so a new state is not read by default. A by-ID load for a path that is not a draft route takes the path class as an argument. The port adapter refuses an unknown or zero path class and returns no change order, so a new caller cannot skip the state check. The port adapter, the service and the HTTP handler each check the state against that class, and each refuses a `draft` change order alone.

## Contract

- State: the change order gets the state `draft`. The list and read routes of change orders return it in the field `state`.
- Action: `changeorder:draft` (NEW) for the draft write, with the reach of the person on each unit.
- Errors: 403 `access.denied` for a refused draft. 503 `audit.entry-write-unavailable` (NEW) when the audit entry cannot be written.
- The routes come from the change order package, a dependency to be written. This change adds the state and the draft write to them.

## Risks

- The agent drafts for a unit that no approval or rule covers. The check order runs at the draft and again at the confirm.
- The draft is read as an act of the person. The draft names the agent, the session and the approval.
- A reader of change orders forgets the state and acts on a draft. Each query reader names its states. Each by-ID path refuses a draft in three layers. A test for each reader and each path sends a draft to it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service runs the check order for the unit and refuses when it does not give allow. | Draft after the end of the session, with a deny rule for the unit and with a forged approval ID. Each is refused and stores nothing. |
| port adapter | The adapter stores the draft with the person, the agent, the session and the approval ID, and enforces one row for each key. | Write two drafts with one key and check that one row exists. |
| HTTP handler | The handler requires authentication and checks the action at the point of use for the unit. | Send a draft with a token that lacks `changeorder:draft`, and one that lacks the reach on one unit. Each gets 403 `access.denied` and a denial entry. |
| query readers of change orders | Each review rule, gate, merge queue, schedule, limit of open change orders and dependency order reads only the states after `draft`. | Put a `draft` change order in front of each reader. Each ignores it: no review request, no gate result, no count, no queue entry, no schedule and no place in the order. |
| port adapter, draft state | The by-ID load of a path that is not a draft route refuses a row in the state `draft` and returns no change order. | Load a `draft` change order by ID for each by-ID path, directly at the adapter. Each load is refused and returns no change order. Load a change order by ID with a zero path class and with an unknown path class. Each load is refused and returns no change order. |
| service, draft state | The service checks the state again for each by-ID path, and refuses `draft` with `access.denied` and one denial entry. | Give the service a `draft` change order from a fake adapter that skips its check, for each by-ID path. Each is refused, changes nothing and writes one denial entry. |
| HTTP handler, draft state | The handler checks the state of the loaded change order again before it acts, and answers 403 `access.denied` with one denial entry. | Give the handler a `draft` change order from a fake service that skips its check, for each by-ID path. Each answers 403 `access.denied`, changes nothing and writes one denial entry. |
| audit write | The draft and its entry are in one transaction. | Fail the audit write. The answer is 503 `audit.entry-write-unavailable` and no draft row exists. |
