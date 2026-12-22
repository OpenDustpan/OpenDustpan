---
version: 7
---

Issue: #4152.

Roadmap: `docs/roadmap.md` step 12 (Events and notifications).

## Why

**Persona: namespace administrator.** A namespace administrator wants the team to learn at once when a job starts, waits for approval, fails or ends, without watching the jobs list. Today a destination and a subscription exist, but no code appends a notification of a job, so the subscription stays silent.

The user path this change must make work:

1. **Docs page.** The administrator reads "Get told about jobs" in `docs/guides/notification-destinations.md`.
2. **API.** The administrator makes a webhook destination and saves its signing key.
3. **API.** The administrator subscribes the destination to `job.*`.
4. **Server.** Each job of the namespace gives a signed request when it starts, waits for approval and ends. The body names the job, the workspace or stack, and the state.
5. **API.** The reader opens the job by the ID in the attribute `job.id` to read the reason or the log.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| No request arrives | The delivery history shows `pending`, `abandoned` or `skipped` with the class of the last error | `GET /api/dustpan/v1/namespaces/{namespace}/subscriptions/{subscription_id}/deliveries` |
| The filter has a type that does not exist | The create of the subscription is refused | `GET /api/dustpan/v1/namespaces/{namespace}/subscriptions` |

Evidence for the claims above:

- Main declares the job types and appends none. Proof: `rg -n 'notify\.Job(Started|AwaitingApproval|Succeeded|Failed|Canceled|Rejected|Expired)' --type go -g '!*_test.go' internal pkg cmd` on main gives no hit in a store or a service. The hits are the catalog and test data.
- The outbox, the dispatcher, the retries, the signature, the suspension and the redelivery are on main. Proof: `openspec/specs/chat-delivery/spec.md`, `internal/notifydispatch/`, `e2e/chat_delivery_test.go`.

## What Changes

- The job store appends one notification for each change of a job to a state that a person acts on: running, awaiting-approval and each terminal state. The append is in the transaction of the change.
- The catalog gets the type `job.blocked`, for the terminal state `blocked`.
- The conformance suite of the job store gets the cases of the notifications. Both SQL stores run them.
- The e2e suite gets a receiver on the test machine that checks each signature. The seam that lets the server reach it is in the e2e build only.
- The guides and the API reference describe the job notifications.

Out of scope:

- A route to rotate the signing key of a webhook: its own change.
- The expiry of a token. The warning about a personal token is for the owner of the token, and main keeps it out of each subscription. A notice about a token of a service principal needs its own change.
- Destinations of the installation scope: #5577.
- A link to the console in a notification. No producer on main adds one.
- A notification for the cancel of a job whose stored record is damaged. The server cannot read the unit of such a job.
- The email sender.

Depends on:

- none. The outbox and the dispatcher are on main.

## Usability

Where the path still costs the person time or surprises them:

- The body does not hold the reason of a failure. The reader needs one more request to read it. This is on purpose: the reason can hold the text of a tool.
- A retry can deliver an older notification after a newer one. The guide says to order by `sequence`.
- The jobs API starts OpenTofu plans only, and a plan gets no approval gate. So `job.awaiting-approval` and `job.rejected` do not occur for a job that a person starts through the API today. The conformance cases prove them, and the reference page says this.

## ADR check

**ADR 145: One notification model with sinks for email, chat and signed webhooks** (not owner-tagged).

- Changed by: ADR 146, 149, 197, 203, 204, 210, 234, 241, 248, 262, 315, 334 and 424.
- Current rule: this ADR, with the ADRs above.
- Decision 4: "A notification never holds a secret value, a credential, state, a plan or a log. It holds names, IDs, a summary and links."
- Decision 5: "The job types are the terminal states of ADR 100 and the two states a person acts on". The state `blocked` is a terminal state that came later, so its type follows this rule. "A new type is a change of the catalog and of the reference documentation."
- Decision 10: "Delivery order is not guaranteed. [...] A receiver orders the notifications of a scope by `sequence`."
- Decision 21: the signature. This change uses it and does not change it.
- Conflict: none.

**ADR 53: Access token life cycle, inactivity disable and expiry warnings** (not owner-tagged).

- Decision 12: "An expiry event and its webhook come with RFC 23 in milestone 5."
- Effect: this change builds the job part of milestone 5 only.
- Conflict: none.

**ADR 424: A notification filter stores stable IDs and a tools selector, and no name patterns.**

- Effect: each notification carries the stable ID of the unit in `objectId`, so a filter on a unit, a collection or a tool selects it.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Which states give a notification? ADR 145 decision 5 answers it.
- Does a second runner or a later phase give a second `job.started`? No. The dedupe key holds the job and the state, and a job starts once.
- Does each wait for approval give one? Yes. A new plan needs a new look, so the key of a wait also holds the version of the job.
- What happens when the outbox refuses the append? The change of the job fails and rolls back, as with the audit entry.
