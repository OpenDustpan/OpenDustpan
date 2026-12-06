# SPEC-FINDING: retention-sweep-schedule-lease

Change id: retention-sweep-schedule-lease

Task: 3.2 (user documentation page for the retention sweep).

Spec: `openspec/changes/retention-sweep-schedule-lease/tasks.md` task 3.2 names `docs/guides/decision-record-retention.md`. It does not name `docs/reference/settings-api.md`.

Code and docs: `docs/reference/settings-api.md:217`. The row for `decisionRecords.retentionHours` says "No job deletes decision records yet." This change adds that job, so the sentence is now false. The driver restored the file from the base, so the false sentence is back.

Question: may the change edit `docs/reference/settings-api.md`?

Options:
1. Add `docs/reference/settings-api.md` to the files that tasks.md or design.md name. The change then removes the sentence "No job deletes decision records yet." and says that the retention sweep deletes decision records older than the period.
2. Leave the false sentence in place. The reference page then contradicts the guide.

Recommended: option 1. No other file is blocked.
