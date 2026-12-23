# Design

- **The check is in `job.DurableClaimer.Finish`,** after `CheckSuccess`. Both routes that end a phase use it, so no caller can skip it.
- **A small port in `pkg/job` counts the resources.** It takes the unit and answers a count, or an error of its own for a state that the server cannot read. The core never parses a state. The claimer without the port refuses the success of a destroy, so a missing wire fails closed.
- **One adapter for each tool, wired in `pkg/dustpan`.** Pulumi counts the resources of the latest checkpoint, without the stack resource. `stack.CountManagedResources` answers 1 for a deployment that does not parse, so the adapter uses a strict count that gives an error. OpenTofu reads the current state version and counts the instances of the entries with the mode `managed`. Neither tool package imports the other.
- **The job ends `failed`; the server does not refuse the report.** The runner told the truth about its steps. A refusal would hold the phase until the lease ends, and the job would then show a reason about a lost claim.
- **A state that can be read in two ways counts as damaged.** A repeated key, a key in two letter cases, an envelope and a state format of another version each give a failed job, never a lower count.
- **A rename during the count.** The read of a stack is by name. The adapter compares the stable ID of the stack that it read, and it looks the unit up again when it found no state. A difference is an error, and the next try reads the new name.
- **Consistency.** The job holds its unit, so no other job writes the state between the count and the end. A person who writes the state by hand in that moment can change the result. The count is of the state at the end of the phase, and the reason says so.
- **A state that nobody can count** gives a failed job and no error: a second try gives the same answer. This is a state that the client encrypted, a damaged state, or a unit that does not exist now.
- **The count of the runner (second pull request).** The launcher runs the state list of the tool after the last step of the apply phase, in the environment of that step and before its credentials end. It leaves the data sources out. It sends the number in the request that ends the phase. A launcher that cannot count sends no number. The server reads the number only after its own count answered that the client encrypted the state, never for a damaged state or a unit that is gone. A missing number, a number below 0 or an old launcher gives the same failed job as before.
- **Trust in the count of the runner.** Code of the repository runs in the same environment, so it can give a wrong number. The same code can give a false exit code today. The job says that the runner counted, so a person can tell the two apart.
- **A failed read** gives an error to the launcher, which sends the end again. When the lease ends first, the rule for a lost claim applies: the job ends `failed`.

Layers, each with its own test:

1. The adapter: a state that does not parse, a damaged list and an encrypted state each give an error, never 0.
2. The claimer: an error, a missing port, a count below 0 or an unknown answer never gives a success.
3. The job store: no change. It applies only the event that the claimer gives.
