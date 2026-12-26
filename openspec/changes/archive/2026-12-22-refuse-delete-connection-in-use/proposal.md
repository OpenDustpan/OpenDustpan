---
version: 4
---

## Why

**Persona: namespace administrator.** An administrator cleans up the Git host connections of a namespace. Today the server deletes a connection that a workspace still names. The next job of that workspace then fails, and nothing told the administrator.

The user path:

1. **API.** The administrator sends `DELETE .../git-host-connections/{id}`.
2. **Errors.** The server answers 409 and says to change the code location or to wait for the job.
3. **Docs page.** The guide "Connect GitHub" says what keeps a connection.

| Error | What the answer says | What helps |
| --- | --- | --- |
| 409 | A stack, a workspace or a job that has not ended names the connection | `PUT /namespaces/{namespace}/units/{unit_id}/settings` with another connection |

## What Changes

- The transaction of the delete counts the unit settings and the open jobs that name the connection. It refuses the delete when it finds one.

Out of scope:

- The home of a Self-service request. No table stores a home yet: `rg -n '"home"|home_' internal/store/sqlite/migrations/0168_baseline.sql` gives no line. The change that adds the table adds it to this check.
- A blueprint whose module names a connection. A published version never changes, so it would keep a connection for good. A draft can name one too. It does not count either, so that a draft and its published version follow one rule.

## What main already does

- The delete checks the version and the default flag in its transaction (`checkDeletable` in `internal/store/sqlite/githost.go` and `internal/store/postgres/githost.go`).
- A job stores the ID of the connection that it uses, also when the settings name none (`settingsPlanner` in `pkg/dustpan/jobservice.go`).

## Usability

- The answer does not name the workspace. The administrator may not have the right to read it.

## ADR check

- **ADR 271, decision 6**: "The action `namespace:use-git-host-connection` on the object `namespace:<ns>/git-host-connection:<id>` is necessary, in addition to the action on the unit, when a code location or a Catalog request home names a connection." This change does not touch the action. The table of routes in RFC 89, which ADR 271 comes from, asks for this conflict. Current rule: ADR 271, with ADR 286, 299, 300, 303, 336 and 374. None of them changes the delete.

## Open questions

none

Questions considered and answered:

- Can a write of settings pass between the check and the delete? No. Both take the lock on the row of the namespace. Settings that a person writes after the delete can name the deleted connection only when the check of the service ran before the delete. A job of these settings then fails, because the connection does not exist. A job start has the same limit: the server checks the connection before the transaction that makes the job. The job then names a deleted connection and fails when it needs the connection.
- Does a deleted workspace count? Yes. A restore of the workspace needs its settings. A purge removes them.
