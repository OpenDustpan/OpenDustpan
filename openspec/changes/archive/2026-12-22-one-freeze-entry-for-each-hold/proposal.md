# One denied entry for each freeze that holds a job

## Why

The reconcile wrote one denied audit entry for each queued job in each pass of a freeze. The entries were equal. A freeze of a weekend over many queued jobs filled the audit log with copies, and a person could not find the entry that matters.

Part of #1374.

## What Changes

- A queued job shows the freeze that holds it, in `wait` and `waitsFor`.
- The reconcile writes one denied entry when a freeze first holds the job, and one more when another freeze holds it. The next passes of the same freeze write none.
- This reverses a part of decision 6 of the archived change `2026-12-05-add-job-service-routes-start-freeze-manage`: "There is no dedupe: a job that a freeze refuses in ten passes has ten entries." At that time the job did not show the freeze, so the entries were the only record. Now the job shows the freeze from the first entry to its dispatch.
- Each other rule of decision 6 stays: a refused start, a failed read of the freezes and each other refusal that fails closed still write an entry each time.

## Capabilities

### Modified Capabilities

- `freeze-manage`: when the reconcile writes a denied entry.

## Impact

- `pkg/job`. The stores and the routes do not change for this rule.

## ADR check

- No ADR sets the number of entries of the reconcile. The reversed text is in the design of an archived change, and that sentence has no owner tag.
- No conflict found.

## Open questions

none
