---
version: 1
---

Issue: #2216 (gaps 2 and 3).

## Why

**Persona: operator.** An operator sees a job fail with "the gates of the unit cannot be read" after a short store outage. The log holds no cause, and the job does not run again.

The user path this change must make work:

1. **CLI and API.** Start a job. The job waits for a runner.
2. **Server log.** When the guard cannot read the gates at the claim, the log shows the error with the job ID and the unit.
3. **Runner.** The next poll claims the phase when the guard reads the gates again.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The guard cannot read the gates at the claim | The poll answers 500 with the code `unavailable`. The log names the job and the unit. | Read the server log line "the claim is refused: the gates of the unit cannot be read". |
| An enforced gate covers the unit | The phase fails with the name of the gate. This does not change. | `GET /api/dustpan/v1/namespaces/{namespace}/gates` |

## What changes

- `DurableClaimer` logs the guard error at error level with the job ID and the unit.
- A guard error gives the phase back. The job does not fail, and no claim runs. The error that the claim returns holds no text of the cause.
- A gate that is enforced, and a claimer with no guard, fail the phase as before.

Out of scope: gap 1 of the issue (a lock that was taken before an enforced gate). The issue says that it may need an RFC.

## ADR check

No ADR changes. The claim keeps its rule that no claim runs without a read of the gates.

## Open questions

Open questions: none.

- Does an error that stays loop? The phase stays unclaimed until the job ends by cancel or expiry. The claim path keeps no counter, and the fence read error uses the same give-back.
- Does the cause reach a client? No. The poll answers with the generic `unavailable` error, and a test checks it.
