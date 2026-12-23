# Design

- **The check is in `job.DurableClaimer.Finish`,** after `CheckSuccess`. Both routes that end a phase use it, so no caller can skip it.
- **A small port in `pkg/job` counts the resources.** It takes the unit and answers a count, or an error of its own for a state that the server cannot read. The core never parses a state. The claimer without the port refuses the success of a destroy, so a missing wire fails closed.
- **One adapter for each tool, wired in `pkg/dustpan`.** Pulumi uses `stack.CountManagedResources` on the latest checkpoint. OpenTofu reads the current state version and counts the instances of the entries with the mode `managed`. Neither tool package imports the other.
- **The job ends `failed`; the server does not refuse the report.** The runner told the truth about its steps. A refusal would hold the phase until the lease ends, and the job would then show a reason about a lost claim.
- **Consistency.** The job holds its unit, so no other job writes the state between the count and the end. A person who writes the state by hand in that moment can change the result. The count is of the state at the end of the phase, and the reason says so.
- **A failed read** gives an error to the launcher, which sends the end again. When the lease ends first, the rule for a lost claim applies: the job ends `failed`.

Layers, each with its own test:

1. The adapter: a state that does not parse, an encrypted state, and a count that is negative each give an error, never 0.
2. The claimer: an error, a missing port or an unknown answer never gives a success.
3. The job store: no change. It applies only the event that the claimer gives.
