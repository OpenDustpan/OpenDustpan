Issue: #2086.

## Why

**Persona: developer.** A developer starts an apply of an OpenTofu workspace on
a runner. They read the plan, approve it, and expect that the apply makes the
changes of that plan and no others.

On main, the server stores a plan and gives it back, but the launcher does
neither half:

- `unsupportedOutput` in `pkg/launcher/run/step.go` fails each step with an
  output that a later phase needs: "this launcher release cannot upload output
  ... that a later phase needs".
- `unsupported` in `pkg/launcher/run/run.go` fails each phase with a plan: "this
  launcher release cannot read the plan of an apply phase".
- `rg -n 'plan/uploads|plan/parts|PathSessionPlan' pkg/launcher cmd` on main gives
  no caller of the plan routes.
- The assignment names the hash of the plan, but not the path where the apply
  step reads it (`protocol.Plan`).

The user path:

1. **API or console.** The developer starts a job. In the plan phase, the
   launcher stores the plan file, and the log of the step names its SHA-256.
2. **API or console.** The apply phase runs, perhaps on another runner. The log of
   its first step names the same plan ID and the same SHA-256.
3. **Docs page.** `docs/reference/launcher.md`, section "The plan of a job",
   says what the launcher does and what each refusal means.

| Error | What the job says | The command that helps |
| --- | --- | --- |
| The plan step left no plan file. | `the phase left no output "plan-apply" at "tfplan"` | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` gives this reason. |
| The state changed during the plan phase. | `plan is stale`, with both state versions | Start the job again. |
| A step changed the plan file. | `the file "tfplan" is not the plan of the plan phase` | Read the log of the step before it, then start the job again. |
| The server sent other bytes. | `the server sent a plan with another SHA-256 than the plan of the plan phase` | Read the server log and the audit log of the runner. |

## What Changes

- After the last step of a plan phase that declares an output, the launcher
  uploads each declared output and commits them as one plan. The phase fails
  when the server did not store the plan.
- Before each step of an apply phase, the launcher makes sure that the checkout
  holds exactly the part `plan-apply` of the assignment, by size and SHA-256. It
  writes the file one time. Any other file at the path stops the phase, with a
  refusal record.
- The assignment gets the optional field `plan.applyPath`: the path of the one
  output `plan-apply` that the plan phase of the job declares.
- With a step user, the step child opens the file as the step user and passes
  the descriptor to the launcher.
- A plan-only job now stores its plan too, because its plan step declares the
  output. So it now fails when the step left no file, and when a state write
  landed during the plan phase.

Out of scope:

- The start of an apply job. `startsOnRunner` still refuses it. The change
  `approval-defaults-take-effect-live` owns that refusal.
- The apply claim of the apply phase. On main, the claim sweep can
  end the claim of a job between its two phases, and no caller can register one
  for the apply phase. So an OpenTofu apply phase can open no session after the
  sweep. The end-to-end test restores the
  claim with SQL and says so.
- The readable plan (`plan-display`) of OpenTofu. The launcher uploads that part
  when a step declares it, but no step of the server declares it today.
- Pulumi jobs. Nothing in the launcher or in the wire field is specific to
  OpenTofu, but no test runs a Pulumi plan.

## ADR check

- ADR 102 (accepted; current rule: this ADR, with ADR 190, 194, 210, 220, 299,
  307, 353 and 378). Quoted lines:
  - Decision 2: "Only the runner of the apply phase of the same job reads it. No
    person can download it." The change adds no route. It agrees.
  - Decision 5: "`PutPlan` stores the whole plan in one call, after the last step
    that names an output." The launcher commits one time, after that step. It
    agrees.
  - Decision 6: "When a state write landed during the plan phase, `PutPlan`
    stores no plan, fails the phase". The launcher sends no finish after
    that answer, and ends with the exit code 69. It agrees.
  - Decision 7: "The apply phase gets the plan with its hashes, and the runner
    refuses a part with another hash." The change implements this line.
  - The ADRs that change or extend ADR 102 name the review view, change orders,
    storage, gates and uploaded plans. None of them changes the four lines above.
- ADR 131 decision 11 (accepted; ADR 139 extends decision 6 only): "The launcher
  checks the SHA-256 of the part against the hash in the assignment, and refuses
  another hash". It agrees.
- ADR 134 decision 4 item 6 (accepted; current rule: this ADR, with ADR 199, 330,
  414 and 416): "Upload the plan, if the phase has one, then finish the phase."
  The launcher uploads after the last step that declares an output, as ADR 102
  and ADR 131 say, and not after the last step of the phase. Both orders upload
  before the finish. No conflict.
- ADR 250 (owner, defense in depth): each layer refuses alone. See the design.

Conflict with an owner-tagged ADR: none.

## Open questions

none

Questions considered:

- Does the launcher read the path from the steps of the apply phase? No. The
  arguments of a tool are not a contract. The plan phase already declares the
  path, so the server sends that one.
- What happens with a declared output that the step did not write? The phase
  fails. An apply phase could not start without the plan, and a plan-only job
  would show a success with no plan.
- Is an existing file at the path always refused? A file with exactly the size
  and the hash of the plan passes, because the check is the content. Any other
  entry is refused, and the launcher never overwrites it.
- Does the launcher hold the plan in memory? No. A part can have 256 MiB, so
  the launcher streams it between the file and the connection.
- Does the change need a new assignment version? No. The field is optional. A
  launcher with no such field refuses an apply phase, as main does.
- An adversarial second pass by a model of another provider did not run: this
  session has no access to one. An independent agent reviews the pull request.
