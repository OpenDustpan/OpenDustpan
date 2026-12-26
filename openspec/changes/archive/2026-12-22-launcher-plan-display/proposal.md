Issue: #2086.

## Why

**Persona: developer.** A developer starts an apply of an OpenTofu workspace on
a runner. They want to read what the plan changes before they approve it. The
server must also know which resource instances the plan changes and reads, so that
two applies on one workspace can run at the same time.

Both need the readable plan (`plan-display`). On main and on the branch below
this change, no job of OpenTofu stores one:

- `rg -n 'OutputPlanDisplay' pkg/dustpan` gives no line: no step of the server
  declares the output.
- A step cannot make it safely. The output of `tofu show -json` holds secret
  values in plain text, and the output of a step goes to its log.
- `tofu show -json-into=<file>` does not exist in each OpenTofu version that the
  e2e suite pins.

The user path:

1. **API or console.** The developer starts a job. After `tofu plan`, the launcher
   runs `tofu show -json tfplan` and stores its output as `plan-display`.
2. **API.** The log of the step `plan` names the program, the size and the SHA-256
   of the part, and never its content. The job document lists the part.
3. **Docs page.** `docs/reference/launcher.md`, section "The plan of a job", says
   what the launcher runs and what each reason means.

| Error | What the job says | The command that helps |
| --- | --- | --- |
| The program failed. | `the program of output "plan-display" ended with exit code 1` | Run the program of the log on the plan of a local checkout. |
| The program is not in the image. | `the program of output "plan-display" did not start`, with the cause | Add the program to the image of the steps. |
| The output is too large. | `output "plan-display" has more than 268435456 bytes` | Divide the workspace. |

## What Changes

- An output of a step has a path or an argument list. With an argument list, the
  launcher runs that program after the last step that declares an output, and the
  standard output of the program is the content of the output.
- The launcher keeps that content in a file with mode 0600 and no name, with the
  size limit of a plan part. It drops the error output of the program. The log
  names the program and never shows its output.
- The program runs as the user of the steps, with no credentials and no helper.
- The plan step of an OpenTofu job declares `plan-display` with the program
  `tofu show -json tfplan`.
- The phase fails when the program gives no complete output, so a job never has a
  plan with one part missing.

Out of scope:

- The claim that the server makes from the plan: the next change.
- The view of the plan in the console and in the API.
- Pulumi jobs. A preview with `--json` replaces the text for people in the log.
- An argument list in the custom steps of the unit settings. A custom step can
  still declare a path.

## ADR check

- ADR 102 (accepted; current rule: this ADR, with ADR 190, 194, 210, 220, 299,
  307, 353 and 378). Decision 2: "`plan-display` is the readable JSON plan: `tofu
  show -json` or `pulumi preview --json`. The console shows it." The launcher
  stores exactly that output. Decision 5: "`PutPlan` stores the whole plan in one
  call, after the last step that names an output." The program runs before that
  call. It agrees.
- ADR 134 decision 4 item 6 (accepted; current rule: this ADR, with ADR 199, 330,
  414 and 416): "Upload the plan, if the phase has one, then finish the phase." It
  agrees.
- ADR 134 decision 9 (owner-tagged): "The deadline is the sum of the timeouts and
  the grace periods of the steps, plus 2 minutes to report, plus a fixed allowance
  of 40 minutes". The program gets only the time that its step has left, so the
  deadline does not change. It agrees.
- ADR 250 (owner-tagged). The server, the launcher and the start of the program
  each check the program alone. It agrees.
- Conflict: none.

## Open questions

Open questions: none
