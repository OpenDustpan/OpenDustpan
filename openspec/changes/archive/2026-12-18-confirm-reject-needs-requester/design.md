## Context

The confirmation route records the verdict of the person who asked the agent. The service checked the requester only for `approve`.

## Decisions

1. **The service checks the requester for each verdict.** `Confirm` calls `checkRequester` after the agent check and before the verdict branch. `checkConfirmation` calls it again as a defense-in-depth layer.
2. **The handler checks the requester.** `confirmJob` compares the subject of the caller with `Job.StartedBy` of the job that the route read, after the body check and before the service call. A refusal writes one denied entry of the start action, with the reason of a verdict by another person.
3. **An empty starter matches no one.** Both layers refuse a job with no `StartedBy` (fail closed).

## Layers and hostile tests

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Service | `checkRequester` in `Confirm` | `TestServiceActionsConfirmRefuses`: rejection by another person, with and without `job:cancel`, and of a job with no starter |
| HTTP handler | requester check in `confirmJob` | `TestJobActionRoutesConfirmRejectNeedsTheRequester` |
| End to end | the route on a real server | `TestConfirmRejectNeedsTheRequester` |

## Risks

- A person who rejected the confirmation of another person before now gets 403. That person uses the cancel route with `job:cancel`.
