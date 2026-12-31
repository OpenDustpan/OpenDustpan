# 486. Gates are checked again at the start of a Pulumi update, and an unstarted update expires

Status: accepted · 2026-12-31. The project owner decided this on 31 December 2026.

The decision covers both parts of the change. The first part is the gate check
at the start of a Pulumi update. The second part is a 24-hour lifetime for an
unstarted update.

Changes:

- Extends ADR 224 decision 16: the start of a Pulumi update checks the gates again when an input changed. An unstarted update expires after 24 hours.

## Context

ADR 224 decision 16 places the gates of `state.write` at the create of a
Pulumi update, before the CLI starts it. The CLI creates an update with one
request and starts it with another. A gate saved between the two requests does
not stop the start. An update that no client starts has no time limit, and
another person can start it.

ADR 395 keeps the gates of `state.write` on a write with a job token. ADR 448
gives `pulumi import` the operation kind `apply` at `state.write`, from the
route and not from a field that the client sends. Neither rule changes.

## Decision

1. **The start uses the create decision only for the same inputs.** The create
   stores a digest of every input that the gate decision read: the actor and
   its groups, the labels and collection of the unit, the gate configuration
   and policy, the target unit and operation, the fact document, the
   break-glass pass and the engine version. The start compares the digest of
   that moment with the stored digest. The gates run again, with a decision
   record, when any input differs or no digest is stored.
2. **Access limits always run.** The start checks the current access limits of
   the action on each attempt. An access limit is not reused from the create.
3. **The start transaction sees a concurrent edit.** The store compares the
   revision of the gate configuration in the transaction of the start. When
   another gate edit commits between the check and the start, the start stores
   nothing. The server evaluates the current inputs again, at most three
   times, and then refuses the start with `gate.unavailable`. A later edit
   makes it evaluate again or refuse. It never starts with a stale decision.
4. **Only the creator's stable identity can cancel the pending update.** A
   definitive denial by the gates of an update in its not-started state ends
   the update as canceled, with the reason and a decision record, and frees the
   stack. The server compares the stable ID of the principal record of the
   creator with the stable ID of the caller. It never compares the subject
   alone. A deleted principal can be made again with the same subject. An
   update with no stored stable creator ID is not canceled. The end and its
   audit entry commit in one transaction.
5. **Other refusals leave the update as it is.** A denied start by another
   caller, a refusal by an access limit, a refusal by the job model, a refusal
   of a job token and an evaluation failure do not end the update.
6. **An unstarted update expires after 24 hours.** At 24 hours after its
   create, the server refuses the start of the update with `update.expired`.
   An authorized human attempt lazily finalizes the expiry and ends the update
   as canceled with an audit entry. A job token or another machine credential
   gets the refusal and leaves the update. No background job changes the
   update. The answer shows the expiry time, the reason and the command to run
   again to create a new update. It also names the update or its decision
   record. A second start of the ended update shows the same facts and how to
   recreate it.
7. **The extra database trips are measured.** The start adds 16 round trips to
   PostgreSQL: 12 in the check and 4 in the transaction of the start. One
   statement reads the gate configuration of all scopes of a unit, so one
   update cycle makes 13 more round trips (104 before, 117 now).

## Consequences

- `docs/guides/state-write-gates.md` states when the server checks the gates
  again, how long an update can wait and how to recreate one that expired.
- A gate in `evaluate` mode still writes a decision record at the start when
  an input changed, and the start continues.
- An update that runs already is not stopped by a new gate. `pulumi cancel`
  remains the way to stop it.
- A job token meets the gates at each start. ADR 395 stays in force.
- A `pulumi import` has the kind `apply` from its stored update. ADR 448 stays
  in force.
- The start costs more database work, but only when an update starts. An
  update that never starts writes nothing until the start refusal.
