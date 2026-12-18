Issue: #4965.

## Why

**Persona: operator.** An operator revokes or audits the grants of the housekeeping principals and reads the audit log to see what each one did and what the server refused.

The review of the housekeeping sweeps left five gaps. Three of them let a sweep act or refuse with no record that the operator can find:

1. A failed write of the denial entry of the blob sweep was only logged. The reconcile, the checkpoint sweep, the job sweep and the reaper return the write error with the refusal.
2. The delete of the content of expired pending state versions ran before the grant check of the blob sweep. A revoke of `server:sweep-blobs` did not stop that delete.
3. When the reconcile of jobs could not read the fence of the namespace for a denial entry, it skipped the job and returned no error. The refusal had no audit entry and no error.
4. The principal `housekeeping:history-retention` exists, but no server job runs the retention of history. The guide did not say so.
5. The review counted two reads of the settings in the grant check of the blob sweep.

## What Changes

- The blob sweep returns the write error of its denial entry with the refusal (`pkg/workspace/sweep_access.go`).
- The delete of the content of expired pending versions asks the authorizer for `server:sweep-blobs` on the installation before it deletes a blob. A denied delete keeps each blob and writes one denial entry. The rows of the expired versions are gone already, so the unreferenced pass deletes the kept blobs after the grant comes back. A refused run does not ask again for the unreferenced pass, so one run writes one denial entry (`pkg/workspace/service.go`).
- When the reconcile cannot read the fence for a denial entry, it returns the read error with the refusal (`pkg/job/reconcile.go`).
- The guide `docs/guides/principals-and-groups.md` says that the server does not run the retention of history yet.
- A test counts the reads of the reach setting of one decision on the installation: one read. The authorizer of `pkg/access` reads the setting once for each decision. No code change.

## ADR check

- ADR 250 (defense in depth): each changed guard has its own test that sends hostile input to it alone.
- The "No magic" rules of the project: each automatic action and each refusal has a record or a returned error. This change closes three paths that had neither.
- No ADR conflicts.

## Open questions

none
