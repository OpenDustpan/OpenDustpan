# Design

The claim query of the durable store chooses the operation. So the rule is in that query, and not in the runner API: a claim that takes the phase and gives it back would write at each poll.

Decisions:

- **Two columns on the operation.** `avoid_owners` is a JSON array of the runners that refused, and `avoid_until_ms` is the end of the time. The claim skips an operation when the runner is in the array and the time did not end. The end of the claim writes both columns in the transaction of the release.
- **All runners that refused, not only the last.** With three runners, each of them gets one try before one gets a second. The array has two names at most, because the third refusal fails the phase.
- **A fixed time of 2 minutes.** It is longer than one long poll, so an idle runner gets the phase first. A pool whose other runners are all busy does not hold the phase for longer.
- **The claimer asks for another runner at the release.** It has the refusals of the phase and the labels of the job. It asks through a small port, and `internal/runnersvc` answers from the runners of the pool. A failed read of the runners sets no time and writes a log record: the phase must not wait because of it.
- **A new method of the durable store, `ReleaseAvoiding`.** It has conformance cases on memory, SQLite and PostgreSQL. Only the next refusal changes the runners. A give-back, a failure and an expiry keep them, so a give-back of another runner does not end the 2 minutes.
- **The answer does not look at the load.** Another runner that is busy counts as a runner that can take the phase. The limit of 2 minutes covers this case.
- **The list of refusals replaces the count.** `Phase.Refusals` becomes a list of the runner, the reason and the time. Its length is the count, so the two cannot differ. Each refusal also has the end of the 2 minutes, so that a person sees why an idle runner does not get the phase. The reason comes from the fixed list, never from the text of the runner.
- **A reader of the job sees the ID of the runner and the reason, and no more.** The field `executor` already shows the ID of the runner of a phase to each reader with `job:read`, so the refusals follow the same rule. The name, the host, the labels and the pool of a runner need `namespace:read-runners`, so the answer does not have them. The reason is one of the fixed list. The release request, the store and the answer each check it.

The time is a preference and not a security rule. A runner that must not get a phase is refused by the pool and the labels, as before.
