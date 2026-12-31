# 481. A missing final state keeps the hold

Status: accepted · 2026-12-31. The project owner decided the three options of [RFC 161](../rfc/0161-missing-final-state.md). Decision 5 is a rule of the project lead.

Changes:

- Changes ADR 439 decisions 1 and 16: a signed finish cannot clear a hold for a missing final state. A person reconciles the resources before release.
- Changes ADR 474 decision 2: a signed result ends the hold only when the server has the durable final state of the attempt. A refresh cannot clear it.
- Changes ADR 368 decision 4: a refresh cannot clear this hold. A person needs forced write access to release it.
- Changes ADR 133 decision 11: the session can send the recovery file before the finish in the same late window.
- Extends ADR 26 decision 3: a whole-workspace hold can take the place of the lock for a manual recovery write.

## Context

A provider can make a resource before the server refuses the final state.
The signed result proves that the tool ended. A refresh can miss a resource
that the stored state does not name.

## Decision

1. **Hold (owner).** Store the hold in the transaction that records the
   changing step start. Only a complete address set that the server derives
   can narrow the scope from the whole unit. Keep the hold on an unknown
   end, lease loss or missing or refused final state, even on exit zero.
   A signed finish, a refresh and a tool unlock cannot clear such a hold.
   Keep the recorded result separate from the evidence of a save.
2. **Evidence (owner).** Authenticate the original session and its signed
   file digest for the exact invocation, attempt, claim and step. Accept
   the file before the finish through the existing deadline of ADR 439,
   even after manual release. A takeover or restore fence takes precedence.
   Keep the exact bytes encrypted. Record their origin and receipt time.
   Accept identical retries once and refuse different bytes. Never renew
   the lease, install a file automatically or reopen a released hold.
   A late file serves only as evidence.
3. **Recovery (owner).** Show the attempt, last durable version and file
   status. Apply the rights and audit of a state reveal to each download.
   Keep the encrypted original until reconciliation. Apply state retention,
   warn before expiry and respect holds on deletion. A person compares the
   state with real resources and reconciles them, also when no file exists.
4. **Release (owner).** Require a person with `unit:write-forced`, the
   current set of affected jobs, a reason and no competing writer. Audit
   success and denial. A whole-workspace release needs a new lineage.
   Report the tool lock and the hold separately. Preserve unresolved holds
   and recorded releases across a restore.
5. **Manual write (lead).** A person with `unit:write` and
   `unit:write-forced` can store a timely file once after the job ends.
   Require the original whole-workspace hold, its expected parent, the
   namespace fence and the usual state checks and gates. Preserve valid
   serial jumps under ADR 478. The write leaves the hold in place.

## Consequences

The launcher can preserve the only copy without regaining write access.
Runner applies stay disabled until recovery works through the real runner.
