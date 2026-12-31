# 471. A restore that failed after its swap keeps maintenance mode

Status: accepted · 2026-12-31. Records the decision of the project owner of 31 December 2026 on [RFC 151](../rfc/0151-maintenance-mode-after-a-failed-restore.md): option B with a controlled override

Changes:

- Changes ADR 38 decision 9: a failed restore keeps maintenance mode until a verified restore or an authorized override.
- Extends ADR 64 decision 5: a change of the audit chain does not end a maintenance mode that an unchecked restore keeps.
- Extends ADR 212 decision 5: an authorized explicit leave after failed checks writes an audit entry with the acknowledged risk.

## Context

ADR 38 decision 9 says: "The server leaves maintenance mode when the restore
ends, also after a failure."

A restore swaps the data of the backup in, and then it checks the live data. A
failure before the swap changes no live data. A failure after the checks passed
leaves checked data. Between the swap and the end of the checks, the live data
is new and nobody checked it. A Pulumi or OpenTofu run can then read wrong state
and change real infrastructure with it.

RFC 151 gives the options and their costs. Option B keeps the mode only in this
state. A failure that changed nothing does not close the installation. The
owner selected option B and added a controlled override for the case where a
person must open the installation before another restore passes.

## Decision

1. **Keep the mode after failed checks (owner, 2026-12-31).** A failure between
   the swap and the end of the checks of the live data keeps the installation
   in maintenance mode. A failure or a cancel before the swap may release the
   maintenance mode that the restore entered. A failure after the checks passed
   may release it too, and the restore still ends `failed`. A maintenance mode
   that an operator entered before the restore stays. Another part of the
   server that leaves the mode by itself, for example the end of a change of the
   audit chain, does not end this mode.
2. **Persist failure and mark the data unchecked (owner, 2026-12-31).** The
   restore persists its failure under the claim before the cleanup, the audit
   entry and the end of the row. A replacement worker cannot convert that
   failure to success. The swap marks the restored data as unchecked in the
   transaction that makes the data live. Only checks that pass clear the mark,
   in the transaction that records the checks.
3. **No leave while the checks run (owner, 2026-12-31).** While the checks run,
   no leave succeeds. This applies to a leave that names no restore, an earlier
   restore or the running restore, and to a leave of the audit chain. The
   refusal names the running restore.
4. **Prefer another verified restore (owner, 2026-12-31).** The preferred way
   out is another restore whose data passes its checks. When it passes, the
   server leaves the mode that this restore entered, clears the mark of the
   unchecked data and names no unchecked restore. An operator-entered
   maintenance mode stays.
5. **Controlled override (owner, 2026-12-31).** Only an authorized principal
   with the action `server:maintenance` can explicitly leave maintenance mode
   while failed checks keep it. The leave names the exact ID of the failed
   restore. The store checks that ID in the transaction that ends the mode. The
   accepted leave writes an audit entry in that transaction. The entry names
   the person, the restore, the failure code and the acknowledged risk. The
   override does not check the data. The restore keeps the state `failed` and
   its visible warning. Messages, answers and documentation never describe the
   override as a check of the data.
6. **Visible warning, no detail on probes (owner, 2026-12-31).** While the mode
   stays, the maintenance answer names the restore, the code
   `restore.data-unchecked` and a fixed text. It holds no part of the stored
   error. Only a caller with the maintenance right gets this answer. Health
   probes disclose no details of the restore.

## Consequences

- ADR 38 decision 9 applies in part: the mode stays after a failure between the
  swap and the end of the checks, until another restore passes its checks or an
  authorized explicit leave ends it.
- A script that leaves maintenance mode with an empty body gets 409 in this
  state. It reads the restore ID and sends it with the acknowledged override.
- The restore row carries the mark of unchecked data. An older server does not
  read the mark. Operators must not start a restore during a rolling upgrade or
  an upgrade while a restore runs.
- The guides give the recovery steps. They put another verified restore first
  and the explicit override second.
