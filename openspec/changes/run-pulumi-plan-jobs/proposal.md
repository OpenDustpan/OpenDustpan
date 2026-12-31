# Run plan jobs of Pulumi stacks on runners

Issue: #5570. Part of the exit test of milestone 5 (`docs/roadmap.md`, steps 1 and 2).

## Why

A developer has a Pulumi stack and a runner pool. The developer starts a plan with the jobs API, as for an OpenTofu workspace. Today the server answers 422 `job.unsupported`, because no runner runs the Pulumi CLI. The developer must run `pulumi preview` on a laptop, and no other person can read the result on the server.

After this change the user path is:

| Step | Surface | Error that the person may see | What helps |
| --- | --- | --- | --- |
| Start a plan of the stack | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` | 422 `runner.pool-required` | Make a pool with `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| The runner installs the packages of the program | job log | The step `install` fails, for example because the runner has no `pulumi` or no package manager on its `PATH` | The runner guide names the programs that the image needs |
| The runner runs the preview | job log | The step `preview` fails, and the log has the masked messages of the program and of the providers, or a diagnostic when the output is not a readable plan | Correct the program and start the plan again |
| Read the plan | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{id}/plan` | - | - |

## Evidence

- The refusal: `checkRunnerTool` in `pkg/dustpan/jobservice.go` returns `job.ErrUnsupported` for each tool that is not OpenTofu. The specification `jobs` has the requirement "The server starts jobs only of a tool that a runner runs".
- The planner has a preview step already (`pulumiPreviewStep`), with no output. A plan job with this step stores no plan.
- The server has a reader for the document of `pulumi preview --json --show-sames --show-replacement-steps` (`internal/pulumiplan`), and `pkg/dustpan/jobs.go` uses it.

We ran the real CLI versions 3.200.0, 3.250.0, 3.262.0, 3.268.0 and 3.282.0 on 23 December 2026, with a Node.js program, a local file backend, no runner and no OpenDustpan server:

| Case | All five versions |
| --- | --- |
| `preview --json --show-sames --show-replacement-steps` | Exit code 0. The document is on the standard output. The standard error is empty |
| The same with `--save-plan=<file>` | The document and the file come from one run |
| `pulumiplan.SummaryReader` reads the document | Yes. It has the 3 changes of the program |
| A value that the program marks as secret, and that the preview knows | Not in the document |
| The program stops with an error | The exit code is not 0. The message of the error and the output of the program are in the document only. The standard error is empty |

We then looked for secret values in the document, with five programs for each version: one that succeeds, and four that fail (an error of the program, an error with a secret value in its text, a secret value that the program prints, and a property that a provider refuses). The made-up values were a secret of the configuration, a secret of the configuration that no code reads, a secret input and a secret output. No document had one of them: the CLI writes `[secret]`, also in the messages.

We then looked at the messages of a program in a preview that succeeds, with 3.262.0 and 3.282.0:

| Message | With `--json` |
| --- | --- |
| `console.log`, `console.error`, `pulumi.log.info`, `pulumi.log.warn`, a line that a dynamic provider prints | In the list `diagnostics` of the document, with a severity, and with the resource when there is one. Not on the standard error |
| `pulumi.log.debug` | Not in the document, also with `--debug` |
| A message of a policy pack, advisory or mandatory | Not in the document. For a mandatory policy, the document has only "error: preview failed" |

The steps of this change run no policy pack: the server serves none to the CLI (ADR 256), and the step names none. A later change that adds one must solve the last row. The variable `PULUMI_ENABLE_STREAMING_JSON_PREVIEW` makes the CLI write one JSON event for each line, with the policy messages, but this is another format than the one that the plan readers read.

We ran `pulumi install --non-interactive` with 3.200.0, 3.262.0 and 3.282.0 on a directory with no `node_modules`. It installs the packages. It needs no sign-in, and it also succeeds when `PULUMI_BACKEND_URL` names a server that does not answer.

## What changes

- The server starts a plan job of a live Pulumi stack. The job has two steps: `install` (`pulumi install`) and `preview`.
- One preview, two destinations (owner decision of 31 December 2026). The step `preview` is declared by the server and declares the part `plan-display` from its standard output. Only this server-declared Pulumi display step can use the standard-output form.
  - The structured standard output becomes the access-controlled readable plan (`plan-display`) only when the step ends with exit code 0 and the preview has no diagnostic with severity `error`. The plan needs `job:read-plans` and, for the value, `unit:read-secrets` for the reveal (ADR 102 decision 8). The document never goes to the job log.
  - The launcher sends the masked messages of the program and of the providers from the preview document to the job log as text lines, on success and on failure. The messages come through the masker of the step. The launcher reads the `diagnostics` list of every severity, including the `error` diagnostic that stops a failed preview, so the log shows that message.
  - On unparseable output the launcher writes a diagnostic to the job log without raw bytes of the output, fails the step, and stores no plan. It never falls back to the job log for the document.
- The launcher protects unmarked secrets of a profile as well as native Pulumi secret fields. The CLI marks native Pulumi secret fields with `[secret]` in the document and in the messages, and the server masks them. The launcher marks each value of the preview that contains an unmarked secret of the profile before the upload (design decision 12, issue #6306). The tests cover unmarked profile secrets as well as native Pulumi secret fields.
- The plan-only path produces only `plan-display` and cannot supply a saved apply plan. The preview step does not pass `--save-plan`, and the job has no `plan-apply` part. The readable plan and the saved apply plan stay distinct (ADR 101 decision 11 and ADR 102 decision 2).
- `docs/reference/jobs-api.md`, `docs/guides/run-triggers.md`, `docs/guides/jobs.md` and `docs/reference/launcher.md` say what a Pulumi plan job does.

Not in this change:

- An apply or a destroy of a Pulumi stack. ADR 437 has the decision, and it gets a change of its own. So the preview of a plan job does not save an update plan, and this plan-only path cannot supply a saved apply plan.
- A drift check of a Pulumi stack (#1181, #1187).
- A cache of the packages between jobs.

It depends on work that is not on main:

- the OpenTofu profile-secret marking of #6306, including `tofuplan.MarkTexts`, which task 1.8 uses.

## ADR check

- **ADR 134 decision 5 (owner).** "**A step is an argument list (owner).** […] The standard output and the standard error go to one pipe, which the launcher masks and sends as the log of the step." The owner decision of 31 December 2026 amended decision 5 for the server-declared Pulumi display step only: its structured standard output becomes the access-controlled readable plan, its masked program and provider messages go to the job log on success and on failure, and unparseable output gives a diagnostic without raw bytes. No other step, tool or part has this exception. Current rule: this ADR, with ADR 199, 330, 414, 416, 439, 443, 462, 465. ADR 414 extends decision 5. No conflict after the amendment.
- **ADR 134 decision 7 (owner).** "**Credentials go to the tool step only (owner).**" No conflict. Both steps have the role `tool`, because the server knows no other role for a step of the tool. The step `install` also gets the job token, which it does not need. `tofu init` has the same property. Current rule: this ADR, with ADR 199, 330, 414, 416, 439, 443, 462, 465.
- **ADR 102 decision 2.** "`plan-display` is the readable JSON plan: `tofu show -json` or `pulumi preview --json`." Not tagged as an owner decision. Current rule: this ADR, with ADR 190, 194, 210, 220, 299, 307, 353, 378, 437, 452. No conflict: this change makes the part `plan-display` only, and keeps `plan-apply` distinct and absent. ADR 437 extends decision 2: the part `plan-apply` of a Pulumi plan always has the flag `secret`. A Pulumi plan job has no `plan-apply` part.
- **ADR 101 decision 11.** "A step can name output files: `plan-display` (the readable JSON plan) and `plan-apply`". Not tagged as an owner decision. Changed by ADR 110, 130, 131, 133, 134, 164, 300, 438, 439, 464, and none of them changes decision 11. Current rule: this ADR, with ADR 110, 130, 131, 133, 134, 164, 300, 438, 439, 464. This change adds the standard-output form for `plan-display` only and does not use it for `plan-apply`. The owner decision covers it.
- **ADR 101 decision 8.** "The server decides the steps and what they change." ADR 438 changes it. Current rule: this ADR, with ADR 110, 130, 131, 133, 134, 164, 300, 438, 439, 464. No conflict: the server gives both steps, and only its Pulumi `preview` step of a plan job can name the standard-output form. No caller or custom step can replace them.
- **ADR 353 decision 2 (owner, 2026-11-07).** "The default keeps today's behavior". Current rule: this ADR, with ADR 418. No conflict: today a Pulumi job does not start, so no unit has another behavior.
- **ADR 437 (owner).** It is about an apply. Current rule: this ADR. No conflict: a plan job makes no apply and has no `plan-apply` part.

## Open questions

Open questions: none

Questions considered and answered:

- **May the standard output of a step go to the readable plan and not to the job log?** The project owner decided on 31 December 2026, in approval of this change: yes, for the server-declared Pulumi display step only. One preview sends structured standard output to the access-controlled readable plan and masked program and provider messages to the job log on success and on failure. On unparseable output the job log gets a diagnostic without raw bytes. ADR 134 decision 5 is amended for this step only.
- Does the job need a step before the preview? Yes. A new checkout has no packages, and `pulumi install` needs no server.
- Must the plan job save the update plan? No. Only the apply phase reads it (ADR 102 decision 2), and a plan job has none. The plan-only path cannot supply `plan-apply`, and the readable plan stays distinct from a saved apply plan (ADR 101 decision 11 and ADR 102 decision 2). The saved plan can hold a secret value in plain text (ADR 437), so a plan job does not store it.
- Can the document hold a secret value? A value that the program marks as secret, and that the preview knows, is not in it. A secret value that is unknown during the preview shows as unknown (ADR 437). A value that no program marks as secret is in it, as it is in the text of a normal preview. The launcher masks the messages before they go to the log, as for each other line. When such a value is a secret of a profile, the launcher marks it before the upload, so that the plan summary masks it (design decision 12, issue #6306). The tests cover unmarked profile secrets as well as native Pulumi secret fields. A secret from another place that no program marks stays in the document.
- Can the standard-output form be used for another tool, step or part? No. The owner decision limits the ADR 134 decision 5 exception to the server-declared Pulumi display step with `plan-display`. The server and the launcher refuse the form for OpenTofu, custom steps, other roles and phases, and `plan-apply`.
- What does the job log show when the standard output is not a readable plan? A diagnostic without raw bytes of the output. The step fails and the launcher stores no plan. The launcher never falls back to the job log for the document.
