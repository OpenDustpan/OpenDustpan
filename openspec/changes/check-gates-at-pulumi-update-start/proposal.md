---
version: 1
---

Issue: #1033.

The project owner approved both parts on 31 December 2026, including the 24-hour lifetime. ADR 486 records the decision. The parts stay in separate commits so each can be reviewed on its own: the gate check at the start, and the lifetime of an update that no client started.

## Why

**Persona: namespace administrator.** The administrator saves a freeze gate and expects that no new `pulumi up` changes a stack from then on. Today the server checks the gates at the create of an update only. A person who created the update before the freeze can start it after the freeze, at any later time.

The user path that this change must make work:

1. **API.** The administrator saves a gate at `state.write` in enforce mode with the outcome deny.
2. **CLI.** A developer whose Pulumi CLI created an update before the save starts it after the save. The CLI shows the message of the gate and the ID of the decision record, and stops.
3. **CLI.** The developer runs `pulumi up` again after the freeze. No old update blocks the stack.
4. **Docs page.** `docs/guides/state-write-gates.md` says when the server checks the gates again, and how long an update can wait for its start.

Errors that the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A gate that changed after the create refuses the start | 403 with the message of the gate, `gate.denied` and the ID of the decision record. The update ends as canceled when its creator started it | `curl -H "Authorization: Bearer $TOKEN" "$DUSTPAN_URL/api/dustpan/v1/namespaces/{namespace}/decision-records/{id}"` |
| An access limit refuses the caller at start | 403 with `gate.limited` and the decision record ID. The update stays unstarted | `curl -H "Authorization: Bearer $TOKEN" "$DUSTPAN_URL/api/dustpan/v1/namespaces/{namespace}/decision-records/{id}"` |
| The update is 24 hours old or older | 409 with `update.expired`. The update ends as canceled when a person started it | `pulumi up` |
| The gates change again during each of three checks of one start | 503 with `gate.unavailable`. The update stays, and the client can start it again | `pulumi up` |

Evidence for the claims above:

- The start checks the gates for a job token only. Proof: `guardJobStart` in `internal/api/pulumi/stategate.go` returns true when `claimsJobToken(p)` is false.
- The guide says so. Proof: `docs/guides/state-write-gates.md`: "A new gate does not stop a Pulumi update that a client created before you saved the gate. An update that no client started has no time limit".
- An update that did not start has no lifetime. Proof: `Update.start` in `pkg/stack/update.go` checks the status only.

## What Changes

- The create stores a digest of everything that the gates read for its decision: the actor and its groups, the labels, collection and target of the unit, the gate configuration and policy, the fact document, the break-glass pass and the engine version.
- The start compares the digest with the values of that moment. When they are the same, the decision of the create holds. When they differ, or when no digest is stored, the server evaluates the gates again and writes a decision record.
- The access limits of the action hold at each start.
- The store compares the evaluated gate configuration revision in the transaction of the start, so a gate that commits between the check and the start is seen. The server evaluates the current inputs again after a concurrent edit, up to three times, and then refuses with `gate.unavailable`.
- When the gates conclusively refuse the start of the creator, and the stable ID of the creator's principal record matches the caller, the update ends as canceled and keeps the reason and decision record ID. A replay of the subject by another principal, an update with no stable creator ID, a refusal of another person, an access limit, a job token and an evaluation failure leave the update unchanged.
- An update that no client started within 24 hours of its create cannot start. An authorized human attempt lazily finalizes the expiry and ends the update as canceled with the reason and an audit entry. A job token or another machine credential only refuses. No background job does this. The refusal shows the expiry time, the reason and how to run the command again to create a new update; a later start of the ended update shows the same facts.

Out of scope:

- An update that runs already: a new gate does not stop it.
- `pulumi stack import` and a restore: one request creates and starts the update after the gates allowed it.
- The three points of a job.
- A setting for the lifetime.

## Usability

Where the path still costs the person time or surprises them:

- A freeze does not stop an update that already runs. The guide says it, and names `pulumi cancel`.
- A change of a gate that has no effect on the write also gives a second evaluation and a second decision record. The start then goes on.

## ADR check

**ADR 224: Gates at fixed decision points** (owner-tagged: decision 16).

- Decisions that apply: 16, as ADR 241, ADR 335, ADR 342, ADR 395 and ADR 448 change or extend it.
- Current rule: this ADR, with ADR 241, 286, 313, 317, 335, 342, 353, 354, 377, 395, 448, 486.
- Quote: "a Pulumi update that a person's own Pulumi CLI creates | at the create of the update, before the CLI starts it".
- Effect: the point also runs at the start when an input of the decision changed, and the update has a 24-hour start lifetime. This extends an owner-tagged decision.
- Conflict: none. The project owner approved both parts on 31 December 2026. ADR 486 records the decision.

**ADR 486: Gates are checked again at the start of a Pulumi update, and an unstarted update expires** (accepted 2026-12-31).

- Extends ADR 224 decision 16 with the gate recheck, stable creator identity, lazy expiry and the 24-hour lifetime.
- Effect: this change implements ADR 486.
- Conflict: none.

**ADR 395: A deny gate also stops a job-token write** (owner-tagged: decision 1).

- Changed by: none.
- Quote: "A `deny` gate at `state.write` refuses a job-token write. This holds when the job model allows the write."
- Effect: the start with a job token keeps its evaluation at each start.
- Conflict: none.

**ADR 448: A `pulumi import` has the operation kind `apply` at `state.write`** (owner-tagged: decisions 1 and 2).

- Changed by: none.
- Quote: "The server does not read the kind from a header or from a field that the client sends."
- Effect: the start takes the kind from the stored update.
- Conflict: none.

**ADR 28: State history, restore and unlock** (decision 6, no owner tag).

- Current rule: this ADR, with ADR 41, 151, 153, 210, 239, 439.
- Decision 6 says "The server adds no other force-release route."
- Effect: the end of an update that did not start uses the status canceled that `pulumi cancel` uses. The rules of the cancel of a running update do not change.
- Conflict: none.

**ADR 439: The end of an operation that gives no result** (decision 16.3, owner, and decision 17, lead).

- Current rule: this ADR. No later change.
- Decision 16.3 says "The release is the audited force-unlock with `unit:write-forced`". Decision 17 says "The cancel of a Pulumi update that runs normally keeps `unit:write`."
- Effect: an unstarted update has no state lock to release. Neither rule for a running or late operation changes.
- Conflict: none.

## Open questions

none

These questions were considered:

- Does a second person need a second check? Yes. The person is an input of the decision, so the digest differs.
- Does a deleted and new gate with the same ID and version pass as the same gate? No. The digest covers the content of each object and not only its version.
- Does each refusal end the update? No. A decision of the gates about a start by the creator ends it. The refusal of another person leaves it, because the gate can let the creator pass. An access limit and the job model are about the caller, and a job must not end the update of a person, so these leave it.
- Does a failed evaluation end the update? No. An error leaves it, so the client can start it again.
- Does a start under the 24 hour rule need a background job? No (the lead, 2026-12-22): the start checks the age, and an authorized human attempt lazily finalizes the expiry.
- Has the owner approved this change? Yes, on 31 December 2026, including both parts and the 24-hour lifetime (ADR 486).
