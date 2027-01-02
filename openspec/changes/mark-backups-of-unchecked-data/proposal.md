# Mark a backup of data that no restore checked

Issue: #1511 (item 2). Depends on RFC 151 (pull request #6435).

## Why

**Persona: operator.** An operator has a daily backup, for example from the CronJob of the Helm chart. A restore runs at the same time, or it failed after it replaced the data. The operator must know which backup holds data that the server checked.

1. **API.** After the swap, a restore checks the live data. A backup can start in this time and end `succeeded`. Nothing says that its data was not checked.
2. **API.** The checks can fail. With RFC 151 the installation then stays in maintenance mode. A backup of that data looks like each other backup.
3. **CLI.** `opendustpan doctor` says that the last backup is good, because it reads the state and the end time only.
4. **CLI.** A backup that started before the swap can lose its worker. By reading `stepWrite` in (read only) `pkg/backup/service.go`, the next attempt exports again. After the swap it reads the new data. No test proves this yet: task 1.1 is that test.

After this change:

| Case | Answer | What helps |
| --- | --- | --- |
| A backup starts between the swap and the end of the checks | 409 `backup.restore-unchecked` with the ID of the restore. No backup starts | `opendustpan backup --wait-for-restore 1h` |
| A backup starts after a restore whose checks did not pass | The backup runs and has the mark | Restore another backup, or end maintenance mode with the ID of the restore |
| An attempt of an earlier backup reads the data after the swap | The backup goes on and has the mark | Run `opendustpan backup` again after the restore |
| The wait limit passes | The command starts no backup and ends with exit code 3 | Read the state of the restore |
| The backup of a command has the mark | The command prints the ID and the mark, and ends with exit code 4 | As in the second row |

The text of the mark is: "made while the data of restore <ID> was not checked".

## What changes

- The server refuses the start of a backup from the swap to the end of the checks of a restore.
- Each attempt of a backup reads, in the snapshot of its export, whether the live data has the mark of RFC 151. If it has, the backup gets the ID of that restore: in its row, in the API, in the CLI and in its manifest.
- A restore of a marked backup is allowed. The API and the CLI show the mark.
- `opendustpan doctor` does not count a marked backup as the last good backup.
- `opendustpan backup` gets the flag `--wait-for-restore <duration>` and two exit codes.
- The CronJob of the chart sets the flag.

"Not checked" ends as RFC 151 says: a new restore passes its checks, or an administrator leaves maintenance mode with the ID of the restore. The audit entry of that leave names the person. The end never removes a mark that a backup already has.

## Out of scope

- A schedule in the server, and retention. ADR 30 defers both. A later change that adds retention keeps these rules: a marked backup never counts as one of the good backups to keep. The server does not delete it while the data is still not checked, because it can be the only copy of that data. After that, the age limit of the other backups applies.
- The backup of one namespace. The code has no such backup: `rg -n 'namespace:backup|ActionNamespaceBackup' --type go pkg internal cmd` gives no line.
- The console. It lives in its own repository and can read the new field.

## ADR check

- **ADR 280 decision 7 (owner).** "The backup takes no lock and never waits." An earlier form of this change made a late attempt wait for the end of the restore. That is a conflict, so this change does not do it. No attempt waits: it reads the mark in its own snapshot and goes on. A refused start is not a wait, because no backup exists then. The wait of the new flag is in the client, before a backup exists. Changed by: ADR 281, 286, 298 and 302, and none of them changes decision 7. Current rule: this ADR, with these four.
- **ADR 280 decision 3 (owner).** "Any instance answers the state of a restore from the database." No change: the start and the export read the mark from the database.
- **ADR 30 decision 1.** "This ADR defers these items: schedules and retention". Not owner-tagged. No change: this change adds neither.
- **ADR 30 decision 2.** "A backup reads the SQL data in one read transaction." The mark comes from the same transaction. ADR 281 changes the part about keys only.
- **ADR 30 decision 6**, with ADR 42 decision 4 and ADR 460. "The format is internal in this milestone." The manifest gets one optional member. An absent member means "not marked", so the format number does not change.
- **ADR 30 decision 9.** "Only one backup runs at a time. A second request answers 409." The new refusal is 409 too. Current rule of ADR 30: with ADR 35, 38, 39, 41, 42, 151, 210, 218, 248, 281 and 460.
- **ADR 38 decision 8.** "Before it applies, the server takes a backup of the live data (ADR 30) and names it in the restore result." No change. This backup gets the mark when the live data has it. Not owner-tagged.
- **ADR 38 decision 9.** "The server leaves maintenance mode when the restore ends, also after a failure." RFC 151 proposes a new text for it. This change does not need another text, but it needs the mark of RFC 151. Current rule: with ADR 42, 48, 70, 151, 210, 212 and 248.
- **ADR 39.** Commands never touch the database. No change: the flag uses the API only.
- **ADR 72.** A shape that no tag shipped needs no upgrade path. Proof: `git tag` gives no line.
- **ADR 151 decision 16** (redaction, not RFC 151). "It waits until no backup that started before the commit still runs." No change: no backup runs longer than before.
- **ADR 217 decision 22.** "A backup holds wrapped keys only." The title is owner-tagged. No conflict: the mark is the ID of a restore, and it holds no key.
- **ADR 218 decision 4 (owner).** The backup of one namespace. Not in this change.
- **ADR 246 decision 19 (product manager).** The CronJob "runs the client command `opendustpan backup`". It still runs that command, with one more flag.
- **ADR 253 decision 3.** "The manifest is not authenticated." So the mark in a manifest is a claim. The server checks its form and shows it as text only.
- **ADR 314 decision 1 (owner).** Jobs are "never for platform logic of ours (backups, [...]". No change: no job starts a backup.
- **ADR 460 decision 1, 2 and 9 (owner).** The lists in parts, the SHA-256 of a blob, and the old format. No change. **Decision 7 (lead):** the reader refuses "a member that it does not know". The new member goes into the form that the reader knows. **Decision 8 (lead):** "Each answer with a manifest has six numbers". They stay.

No conflict with an owner-tagged decision remains.

## Open questions

- Does the project owner accept option B of RFC 151? The project owner decides it in pull request #6435. This change needs the stored mark of that option. No code of this change starts before the answer. If the answer is no, this change needs a new design.

Considered and closed:

- **Does the leave of an administrator end "not checked" for later backups?** Yes (project manager, 2026-12-27), when the owner accepts RFC 151. Without it, each daily backup has the mark until the next restore.
- **Is a flag of the CLI enough for "one backup after the end"?** Yes (project manager, 2026-12-27), with a limit and a clear exit code. The server gets no scheduler.
- **Is a mark on a late attempt right when the checks pass later?** Yes. The text says what was true at the time of the export. An operator can run a new backup.
