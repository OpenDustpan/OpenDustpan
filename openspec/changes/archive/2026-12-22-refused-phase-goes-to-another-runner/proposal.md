# A refused phase goes to another runner first

## Why

The third refusal of a phase fails the phase. The runner that refused it polls again at once, so one faulty host can use all three tries while another runner is online. The job also does not show which runner refused.

Part of #970.

## What Changes

- After a refusal, the runners that refused the phase do not get it again for 2 minutes, if another runner of the pool can take it. After that time, any runner can take it.
- Another runner can take the phase when it is online, is not draining, is not retired and holds the labels that the job requires.
- With no such runner, the phase goes back to the queue for all runners at once, as today.
- The phase records each refusal with the runner, the reason, the time and the end of the 2 minutes. The job API shows them.

## Capabilities

### Modified Capabilities

- `runner-claims`: which runner gets a phase after a refusal, and the record of each refusal.

## Impact

- `pkg/job`, `pkg/durable`, `internal/store`, `internal/runnersvc`, `internal/api/jobs`. The table `durable_operations` gets two columns in the baseline of each database.
- The runner protocol does not change.

## ADR check

- ADR 136, decision 5: after an image pull error, "another runner can take it." This change makes that more likely.
- ADR 100, decision 9: a phase with a started step that changes resources fails at a release. This change keeps that rule.
- ADR 131, decision 5: the long poll does not change.
- No conflict found.

## Open questions

none
