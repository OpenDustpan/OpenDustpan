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
- A plan, apply or refresh job does not change.

## Capabilities

### New Capabilities

- `job-destroy-result`: what a destroy job must leave behind to succeed.

## ADR check

- **ADR 100 decisions 3 and 7** (no owner tag). "`plan`, `apply`, `destroy` and `refresh`. Each tool maps them to its own commands". The transitions do not change: the phase ends with the event of a failed phase, as each other failure does.
- **ADR 41 decision 8.** "state that the client encrypted cannot be read." The server cannot count its resources.
- **ADR 153 decision 10, client-encrypted state** (approved by the owner with the whole ADR). "Safe-delete of a workspace whose current state version is opaque answers 409 as if the state held resources". This is about a delete and not about a job. It is the nearest rule. Its user can go on with `-force`. A job has no such way.
- **ADR 28 decision 3.** The server never deletes a resource and never edits state. This change only reads.

No decision says what a destroy job must leave behind. The command `grep -rn -i "after a destroy" docs/adr/*.md` finds no line.

## Open questions

1. **What does a destroy job of a client-encrypted workspace answer?** The lead decides. The server cannot count the resources of such a state.
   - **A (proposed): the job ends `failed`.** The reason is `the server cannot read the encrypted state, so it cannot confirm the destroy`. This follows ADR 153 and never shows a success without proof. The cost: each destroy job of such a workspace ends `failed`, also when the destroy was complete.
   - **B: the job ends `succeeded`,** and the job document says that the server did not confirm the result. A complete destroy is then green. The cost: a partial one is green too, and each later feature that acts after a destroy must read the extra field.

Questions that have an answer:

- **A destroy of only some resources.** It ends `failed`. No field of a start request limits a destroy to some resources today. A later change that adds one decides its own rule.
- **A resource that the tool keeps on purpose.** A tool that forgets a resource also removes it from the state, so it does not count.
- **Data sources of OpenTofu.** They do not count: only entries with the mode `managed` do.
- **The stack resource of Pulumi.** It does not count, as for a delete of a stack today.
