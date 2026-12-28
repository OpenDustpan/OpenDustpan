## Context

Reporting sits above jobs and change orders. The Forge port gets a check method behind a capability. A pure renderer builds the comment. Timing resolves from the widest scope.

## Decisions

1. **Pure renderer.** The renderer takes unit status, counts, addresses with their kind of change and links. It has no input for a value. It cuts the whole comment at 60,000 characters.
2. **Fixed check name.** The summary check name is the constant opendustpan/plans. A unit check name is the constant, a slash and the stable unit ID, so a rename makes no second check. The description of the check has the name.
3. **Summary rule.** The summary check passes only when every unit plan has succeeded or has no change. A plan that has not finished keeps it pending, also when another plan failed. At the end of every plan, a failed or missing plan fails it. A unit that waits for an approval does not fail it: the approval blocks the apply. The server writes the state pending for a new head commit before its plans run, and a check belongs to one commit. So a Git host error leaves the check of that commit pending or missing, and never shows the result of an older commit. The match reads all the changes of the review request, from the merge base to the head, and not only the last push. A match that ends with no error and with no unit gives a passing summary with the text "No stacks or workspaces affected". A match that fails keeps the check pending, and a push that the server refuses never passes: the report of no unit has its own constructor, and the constructor for units refuses an empty list. A plan of an untrusted ref that waits for a preview approval keeps the summary pending, and the text says who can approve. The check binds to the head commit of the plans. A push event whose head differs from the plans commit writes nothing.
4. **Fenced edits.** Each review request has one stored row with the comment ID and a version number. A write checks the version in the same transaction and fails if it is older.
5. **Comment repair.** The server finds its comment by marker and author. A comment with the marker by another author is ignored. If two own comments hold the marker, the server edits the oldest and deletes the others. A deleted comment gets one new comment.
6. **Catch-up.** A match or a write that failed is retried by one durable operation with backoff, so a check does not stay pending when no new event comes. A person can start the match again with one command, NEW route `POST /api/dustpan/v1/namespaces/{namespace}/review-requests/{review_request_id}/match`, which needs the action `unit:run-plan` on the namespace, because a match can start plans. Each plan start still checks its own unit. The text of the pending check names the command. A push from a fork stays refused, also after this command.
7. **Timing resolution.** The widest level that forbids overrides wins. Else the narrowest set value wins. An unset level inherits. The unit value stays stored when a wider forbid is set later, and the API shows the level. Writes need the settings manage action on the object and make an audit entry: `namespace:admin` for the namespace, `collection:set-unit-defaults` for the collection and `unit:manage` for the unit. `collection:set-unit-defaults` is a new action of the maintainer role. `collection:update` is not enough, because it only lets a person put units into the collection. The collection level has its own table with the stable ID of the collection as the key. The routes are `GET` and `PUT /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/settings/unit-defaults`. A move of a unit writes nothing to its settings: a read resolves the timing from the current collection, and the audit entry of the move names both collections.

## Structure

The package `internal/planreport` has the type `Report` with unexported fields and the constructor `New`. It sorts units by stable unit ID, refuses an unknown state, a state that does not fit the changes and an address that is not a web address, and has no field for a value. Only the constructor makes a valid value. The renderer encodes each unit name and each resource address, because a stranger may have written them.

## Risks

- A second push posts a second comment.
- A person reads a green summary as an approval. The docs page and the row of the unit say that the approval is still due.
- A comment exceeds the limit of the Git host.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| webhook intake | Check the signature, refuse a replay, never decide on the payload alone. | A payload with a bad signature reports nothing. |
| renderer and Forge adapter | The renderer type has no value field. The adapter edits only a comment of its own author. | A plan with secret values renders no value. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Comment edits per review request | 1 | comment | each review request, after any number of pushes |
| Report latency after the last plan finishes | 5 | seconds, p95 | summary check and comment write with a fake Git host |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph host[Git host boundary]
 GH[Git host webhook and API]
 end
 subgraph server[Server boundary]
 WH[Webhook intake]
 SVC[Report service]
 REN[Renderer]
 ST[Settings API]
 end
 GH -->|signed event| WH
 WH --> SVC
 SVC --> REN
 REN -->|check and comment write| GH
 ST --> SVC
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Git host boundary | S | A forged webhook triggers a report. | boundary check | Verify the signature and refuse a replay. | A payload with a bad signature reports nothing. |
| Git host boundary | S | A forged webhook triggers a report. | encode or contain | The report reads the head commit fresh and uses the payload only as a hint. | A payload that names a false head writes nothing. |
| Git host boundary | S | A forged webhook triggers a report. | limit | The server limits the body size of a webhook. | An oversize body is refused. |
| Git host boundary | S | A forged webhook triggers a report. | authorize at point of use | The report acts only on a review request of a stored Git host connection. | An event for an unknown repository reports nothing. |
| Git host boundary | S | A forged webhook triggers a report. | fail closed | An unknown event or a failed read denies and writes an audit entry. | An unknown event type reports nothing. |
| Server boundary | I | The comment leaks a secret value of a plan. | boundary check | The report reads counts and addresses only from the plan summary. | A plan summary with a value field is refused. |
| Server boundary | I | The comment leaks a secret value of a plan. | encode or contain | The renderer type has no value field and escapes Markdown. | A plan with a secret value renders no value. |
| Server boundary | I | The comment leaks a secret value of a plan. | limit | The comment has a fixed limit of 60,000 characters. | A plan with many addresses gives a cut comment. |
| Server boundary | I | The comment leaks a secret value of a plan. | authorize at point of use | The adapter edits only a comment of its own author. | A comment of another author is not edited. |
| Server boundary | I | The comment leaks a secret value of a plan. | fail closed | A render error writes no comment. | A unit with an unknown state writes no comment. |
| Server boundary | E | A unit write of pre-merge passes around a wider forbid. | boundary check | The value is an allowlist of post-merge or pre-merge. | An unknown value is refused with 400. |
| Server boundary | E | A unit write of pre-merge passes around a wider forbid. | encode or contain | The write uses SQL placeholders and the stable unit ID. | A unit name with SQL text changes no other row. |
| Server boundary | E | A unit write of pre-merge passes around a wider forbid. | limit | The setting holds one small value for each level. | A large body is refused. |
| Server boundary | E | A unit write of pre-merge passes around a wider forbid. | authorize at point of use | The settings write needs the manage action on the object and checks the wider levels. | A unit write against a forbidding namespace gives 409. |
| Server boundary | E | A unit write of pre-merge passes around a wider forbid. | fail closed | An error in the level read denies the write and writes an audit entry. | A failed read of the namespace level refuses the write. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Write with a version number | A slow writer resumes after a newer write | The older write is refused and not retried | The newer comment and check stay |
| Match the review request to units | The Git host does not answer | The same durable operation retries with backoff | The summary check of the head stays pending |
| Post the comment | The server stops before it records the comment ID | The next edit finds the comment by marker and author | One comment exists |
| Write the summary check | The Git host answers with an error | A durable operation retries with backoff | The summary check is not reported as passed until a write succeeds |
