# Refusal reasons for an image, a sandbox and refused work

## Why

A runner gives a claim back when it cannot get the image or cannot start the sandbox. The server counts only three reasons as a refusal, and none of them fits. So such a phase goes from claim to claim with no end, and the person who waits for the job sees no reason.

Part of #970.

## What Changes

- The release of a claim gets three more refusal reasons: `image-pull-failed`, `sandbox-start-failed` and `work-refused`.
- They count as `step-user-refused` does: the third refusal fails the phase.
- The reason of the failed job names the last refusal.

## Capabilities

### Modified Capabilities

- `runner-claims`: which reasons are a refusal.
- `launcher-coordinator-step-user`: which reasons count, and the reason of the job.

## Impact

- `pkg/runner/protocol`, `pkg/job`, `internal/api/runnerapi`. The schema of the stores and the routes do not change.
- A runner that sends other text, for example `image pull failed`, still gives the claim back with no count.

## ADR check

- ADR 100, decision 9: a phase with a started step that changes resources fails at a release. This change keeps that rule.
- ADR 136, decision 5: after an image pull error, the coordinator releases the claim and "another runner can take it." This stays true for the first two releases. The third one now fails the phase, as it does for the exit codes 64 to 67 of ADR 134.
- No conflict found.

## Open questions

none
