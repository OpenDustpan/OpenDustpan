# Design

- **The check is in `job.DurableClaimer.Finish`,** after `CheckSuccess`. Both routes that end a phase use it, so no caller can skip it.
- **A small port in `pkg/job` counts the resources.** It takes the unit and answers a count, or an error of its own for a state that the server cannot read. The core never parses a state. The claimer without the port refuses the success of a destroy, so a missing wire fails closed.
- **One adapter for each tool, wired in `pkg/dustpan`.** Pulumi counts the resources of the latest checkpoint, without the stack resource. `stack.CountManagedResources` answers 1 for a deployment that does not parse, so the adapter uses a strict count that gives an error. OpenTofu reads the current state version and counts the instances of the entries with the mode `managed`. Neither tool package imports the other.
- **The job ends `failed`; the server does not refuse the report.** The runner told the truth about its steps. A refusal would hold the phase until the lease ends, and the job would then show a reason about a lost claim.
- **A state that can be read in two ways counts as damaged.** A repeated key, a key in two letter cases, an envelope and a state format of another version each give a failed job, never a lower count.
- **A rename during the count.** The read of a stack is by name. The adapter compares the stable ID of the stack that it read, and it looks the unit up again when it found no state. A difference is an error, and the next try reads the new name.
- **Consistency.** The job holds its unit, so no other job writes the state between the count and the end. A person who writes the state by hand in that moment can change the result. The count is of the state at the end of the phase, and the reason says so.
- **A state that nobody can count** gives a failed job and no error: a second try gives the same answer. This is a state that the client encrypted, a damaged state, or a unit that does not exist now.
- **The count of the runner (second pull request).** The server marks the last tool step that changes resources in the apply phase of a destroy. After this step the launcher runs `tofu state pull` in the environment of the step and before its credentials end. It counts the managed resources by the same rules as the server, and it sends the count in the request that ends the phase. A launcher that cannot count sends no count. The server reads the count only after its own count answered that the client encrypted the state, never for a damaged state or a unit that is gone. A missing count or an old launcher gives the same failed job as before.
- **The count names its state.** A configuration with no `cloud` block, or with another workspace, gives the runner an empty state of another place. So the count carries the SHA-256 of the serial and the lineage of the state that the launcher read. The encryption of OpenTofu keeps both in plain text, so the server makes the same name for its current state. Two names that differ give a failed job with a reason of its own. This is why the launcher does not use `tofu state list`, which names no state.
- **The pulled state is plain text on the runner.** The launcher keeps it as it keeps the readable plan: in a file with no name and mode 0600, never in a log. The step before had the same key and the same state.
- **A launcher that restarts after the step** sends no count, and the job ends `failed`. The next destroy finds the empty state and counts it.
- **Trust in the count of the runner.** Code of the repository runs in the same environment, so it can give a wrong number. The same code can give a false exit code today. The job says that the runner counted, so a person can tell the two apart.
- **A failed read** gives an error to the launcher, which sends the end again. When the lease ends first, the rule for a lost claim applies: the job ends `failed`.

Layers, each with its own test:

1. The adapter: a state that does not parse, a damaged list and an encrypted state each give an error, never 0.
2. The claimer: an error, a missing port, a count below 0, a count of another state or an unknown answer never gives a success.
3. The session layer: a finish with a count below 0, or with a name that is no SHA-256, is refused before the claimer.
4. The job store: no change. It applies only the event that the claimer gives.
