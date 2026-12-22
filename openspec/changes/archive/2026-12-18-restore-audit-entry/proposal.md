---
version: 1
---

Issue: #2130.

## Why

**Persona: namespace administrator.** A namespace administrator reads the audit
log to find out why the state of a unit changed. A restore of an older state of
an OpenTofu workspace or a Pulumi stack changes what the server believes about
the cloud, and the next apply or update acts on it.

The user path:

1. **API.** `POST /api/v2/state-versions/{state_version_id}/actions/restore`
   (OpenTofu) or `POST /api/stacks/{namespace}/{project}/{stack}/restore/{version}`
   (Pulumi).
2. **API.** `GET /api/audit/entries?organization=<namespace>`.
3. **Docs page.** `docs/guides/audit-log.md` and `docs/guides/state-versions.md`.

Errors and the one command that helps:

| Error | What the person sees | The command that helps |
| --- | --- | --- |
| The audit log has no entry for a restore. The person cannot say who restored which version. | One `change` entry of `unit:write` names the principal, the unit, the copied version and the new version. | `GET /api/audit/entries?organization=<namespace>` |

Evidence on main (3ce8086):

- The Pulumi restore handler writes only a log line. Proof:
  `internal/api/pulumi/updates.go` `restoreStack`: after
  `h.updates.Restore(ctx, ref, version, p.Subject)` it calls
  `h.logger.InfoContext(ctx, "restore completed", ...)` and writes the answer.
  `pkg/stack/updates.go` `Updates.Restore` calls `Create`, `Start`,
  `SaveCheckpoint` and `Complete`. `rg -n "audit\." pkg/stack/updates.go`
  finds no audit use on this path.
- The OpenTofu restore handler writes only a log line. Proof:
  `internal/api/tfe/states.go` `restoreStateVersion`. `pkg/workspace/service.go`
  `copyState` finalizes with `FinalizeStateVersion` or
  `FinalizeStateVersionExpecting`, which take no audit entry.
- A refusal of the state.write gates already writes a `denied` entry
  (`guardStateWrite` and `recordChangedRestore`). Only the success has no
  entry.

## What Changes

- A successful restore writes one audit entry of the kind `change`, the action
  `unit:write` and the outcome `success`, in the transaction that makes the
  restored state current. The entry holds the facts of the request (subject,
  token ID, principal kind, source address, user agent, channel, request ID),
  the unit and its stable ID, the new version as `version`, and the changes
  `restored-from`, `state-version`, `update` (Pulumi only) and
  `gate-decision` (when the state.write gates wrote a decision record).
- New store port methods carry the entry into the transaction:
  `workspace.StateStore.FinalizeRestore` and
  `stack.UpdateStore.SaveUpdateWithEntry`. Each SQL adapter appends the entry
  in the same transaction and refuses an entry that does not fit the restore.
- `stategate.Outcome` carries the decision record ID of an allowed write, so
  that the adapters can name it.
- A refused, failed or retried restore writes no `change` entry.

Out of scope: a reason on the restore routes. Neither route takes a body
today, and the console does not send one. The entry has no `reason`.

## Usability

- The entry names the decision record, so the person can read the gate
  decision with the record ID.
- A retried restore writes no second entry, so the log shows one restore for
  one new version.

## ADR check

- ADR 60 decision 3 (current rule: ADR 60 with ADR 126): "An entry records
  each request whose action changes something". A restore changes the state
  of a unit, so it writes an entry. ADR 126 changes decision 3 for agent tool
  calls only. Not owner-tagged.
- ADR 60 decision 4 (current rule: ADR 240 supersedes it in part): "`change`:
  an action that changes something, for example a stack update, a state
  version, a lock". The entry has the kind `change`. ADR 240 adds the
  principal kind, which the entry carries. Not owner-tagged.
- ADR 212 decision 5 covers the restore of an installation backup, not this
  restore. This change does not touch it.
- CLAUDE.md "No magic": "Each automatic action writes a record of who or what
  did it and why." The entry is that record.
- CLAUDE.md "Security code": defense in depth. The service checks the template
  of the entry before it writes anything, and the store checks the entry
  against the restore in the transaction.

## Open questions

none

## Considered questions

- A reason in the entry: the issue asks for it "when the request gives one".
  Neither route takes one, so the entry has no reason. A route body is a new
  API shape and is out of scope.
- The entry of a failed Pulumi restore: the update ends failed and the state
  does not become current, so no `change` entry is written. The update history
  shows the failed update.
- The previous current version: the OpenTofu history and the Pulumi history
  name it already. The entry names the copied and the new version, which the
  issue asks for.
