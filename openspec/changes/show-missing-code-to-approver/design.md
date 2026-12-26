## Where the record comes from

The checkout of the launcher makes the list when it writes the files (`give-runner-jobs-their-code`). The step child gives it to the launcher in its result document. The launcher writes the lines of the job log from it, and sends it in `protocol.Finish`. So the log and the plan tell the same.

The record needs numbers and paths, and the result document has lines of text today. The document gets the record in place of the lines, and the launcher makes the lines.

## Layers

The launcher and its report are input from outside the process.

1. **Boundary.** The runner API refuses a report with a negative count, a count above 500,000 (the limit of files of a checkout), more than 50 paths, more paths than the sum of the counts, an unknown kind, or a path that is empty, longer than 4,096 bytes, not UTF-8, or has a control, format or separator character. It answers 400 `invalid`, stores nothing and writes an audit entry, as for the other refused reports of a session.
2. **Domain.** `job.Outcome` checks the same rules, so a second caller cannot skip them.
3. **Launcher.** It quotes a path of the commit that has such a character before it sends it, so a commit cannot make the end of its phase fail.
4. **Use.** The CLI writes a path through its text filter. JSON encodes it in the API.
5. **Authorization.** The counts need the right to read the job. The paths need the right to read the plan, which the plan summary checks today.

## Storage

The record is part of the phase in the job row. It has no table and no column of its own. A job that ended before this change has no record, and the API gives `null`.

## The redaction of a plan

The redaction removes the content of a plan. The plan summary then answers 410, so it gives no path. The counts stay. The paths in the phase are removed in the transaction of the redaction.
