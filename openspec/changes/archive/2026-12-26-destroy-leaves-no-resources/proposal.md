# A destroy job succeeds only when its unit holds no resource

## Why

A developer starts a job with the operation `destroy` for a stack or a workspace. The job ends `succeeded` when each step ended with the exit code 0. The server does not look at the state. So a step that destroys only a part, for example `tofu destroy -target`, or a script that hides an exit code, gives a green job while cloud resources still run and cost money. A feature that deletes the unit after its destroy would then drop the last record of these resources.

The user path:

1. **API.** The developer starts the job with `POST` on the jobs route. Nothing changes here.
2. **The job ends.** When the state of the unit still holds resources, the job ends `failed`. The reason in the job document says how many: `the destroy left 3 resources in the state`. The one step that helps: read the state of the unit, then start the destroy again.
3. **Docs.** The jobs reference names the rule and each reason.
4. **CLI and console.** Both show the state and the reason of the job document. No change is necessary.

## What Changes

- At the end of the apply phase of a destroy job, the server counts the resources in the current state of the unit. It does this only after the step records support the success.
- With no resource, or with no state, the job ends `succeeded`.
- With one or more resources, the job ends `failed` with the count in the reason.
- When the read fails, the server refuses the end of the phase with an error that the launcher can send again. It never reports a success.
- When the server can never count the resources, for example because the client encrypted the state, the job ends `failed` with the reason `the server cannot confirm the destroy: it cannot count the resources in the state`.
- For a state that the client encrypted, the launcher reads the state with the tool, and reports the number of resources that are left and the name of that state. The server uses this count only when it cannot count by itself and when the name is the name of its current state. The job says that the runner counted.
- A plan, apply or refresh job does not change.

The change lands in two pull requests: first the count of the server, then the count of the runner. Between the two, each destroy job of a workspace with a client-encrypted state ends `failed`.

## Capabilities

### New Capabilities

- `job-destroy-result`: what a destroy job must leave behind to succeed.

## ADR check

- **ADR 100 decisions 3 and 7** (no owner tag). "`plan`, `apply`, `destroy` and `refresh`. Each tool maps them to its own commands". The transitions do not change: the phase ends with the event of a failed phase, as each other failure does.
- **ADR 41 decision 8.** "state that the client encrypted cannot be read." The server cannot count its resources.
- **ADR 153 decision 10, client-encrypted state** (approved by the owner with the whole ADR). "Safe-delete of a workspace whose current state version is opaque answers 409 as if the state held resources". This is about a delete and not about a job. It is the nearest rule. Its user can go on with `-force`. A job has no such way.
- **ADR 439 decisions 1 and 3** (owner). "It ends when the signed result arrives." and "the job keeps its recorded result." The count is a part of the end that the server records, so no later step changes a recorded result. The server reads the state before it records the end. When that read fails, no result is recorded, and the launcher sends the same signed end again. So this is not the case of decision 3, a failure after the result. When each try fails until the lease ends, the rule for a lost claim applies, as for each other end that the server cannot store. The end arrives in both cases, so the outcome is never unknown.
- **ADR 416 decision 2** (owner). "Keep privileged checks outside user code." The count of the runner runs near user code, so it is weaker than the count of the server. The server uses it only when it has no other proof, and the job names its source.
- **ADR 307.** It is about uploaded plans, the TFE run fields and run triggers. It says nothing about the end of a job.

No decision says what a destroy job must leave behind. The command `grep -rn -i "after a destroy" docs/adr/*.md` finds no line.

## Open questions

none

## Answers

- **A state that the client encrypted (decided by the lead, 2026-12-23).** When nobody can count the resources, the job ends `failed`, because a partial destroy must never be green. The runner has the key, so the launcher counts with the tool itself after the destroy and reports the number with the end of the phase. The server uses its own count when it can read the state, and the reported number only when it cannot. The job then says that the runner counted.
- **A destroy of only some resources.** It ends `failed`. No field of a start request limits a destroy to some resources today. A later change that adds one decides its own rule.
- **A create that did not finish.** A state of Pulumi can hold no resource and still record a create with no result. Its resource can exist, so the job ends `failed` with a reason of its own. A second destroy does not help, so the reference page gives the way out.
- **A resource that the tool keeps on purpose.** A tool that forgets a resource also removes it from the state, so it does not count.
- **Data sources of OpenTofu.** They do not count: only entries with the mode `managed` do.
- **The stack resource of Pulumi.** It does not count, as for a delete of a stack today.
