# Design

The claim query of the durable store chooses the operation. So the rule is in that query, and not in the runner API: a claim that takes the phase and gives it back would write at each poll.

Decisions:

- **Two columns on the operation.** `avoid_owners` is a JSON array of the runners that refused, and `avoid_until_ms` is the end of the time. The claim skips an operation when the runner is in the array and the time did not end. The end of the claim writes both columns in the transaction of the release.
- **All runners that refused, not only the last.** With three runners, each of them gets one try before one gets a second. The array has two names at most, because the third refusal fails the phase.
- **A fixed time of 2 minutes.** It is longer than one long poll, so an idle runner gets the phase first. A pool whose other runners are all busy does not hold the phase for longer.
- **The runner API looks for the other runner at the release.** It knows the pool, the state of each runner and the labels. It passes the answer to `Claimer.Release`. A failed read of the runners sets no time and writes a log record: the phase must not wait because of it.
- **The list of refusals replaces the count.** `Phase.Refusals` becomes a list of the runner, the reason and the time. Its length is the count, so the two cannot differ. The reason comes from the fixed list, never from the text of the runner.

The time is a preference and not a security rule. A runner that must not get a phase is refused by the pool and the labels, as before.
