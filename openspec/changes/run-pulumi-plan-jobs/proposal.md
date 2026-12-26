# Run plan jobs of Pulumi stacks on runners

Issue: #5570. Part of the exit test of milestone 5 (`docs/roadmap.md`, steps 1 and 2).

## Why

A developer has a Pulumi stack and a runner pool. The developer starts a plan with the jobs API, as for an OpenTofu workspace. Today the server answers 422 `job.unsupported`, because no runner runs the Pulumi CLI. The developer must run `pulumi preview` on a laptop, and no other person can read the result on the server.

After this change the user path is:

| Step | Surface | Error that the person may see | What helps |
| --- | --- | --- | --- |
| Start a plan of the stack | `POST /api/dustpan/v1/namespaces/{namespace}/jobs` | 422 `runner.pool-required` | Make a pool with `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools` |
| The runner installs the packages of the program | job log | The step `install` fails, for example because the runner has no `pulumi` or no package manager on its `PATH` | The runner guide names the programs that the image needs |
| The runner runs the preview | job log | The step `preview` fails, and the log has the messages of the program | Correct the program and start the plan again |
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
- An output of a step can be the standard output of the step. The step `preview` declares the part `plan-display` in this form.
- The log says at the start of the step that the launcher keeps its standard output. At the end of the step, the launcher writes the messages of the program and of the providers to the log as text lines, also when the preview succeeds. The document never goes to the log. When the step succeeds, one more line has the size of the plan. When it fails, the launcher stores no plan.
- `docs/reference/jobs-api.md`, `docs/guides/run-triggers.md`, `docs/guides/jobs.md` and `docs/reference/launcher.md` say what a Pulumi plan job does.

Not in this change:

- An apply or a destroy of a Pulumi stack. ADR 437 has the decision, and it gets a change of its own. So the preview of a plan job does not save an update plan.
- A drift check of a Pulumi stack (#1181, #1187).
- A cache of the packages between jobs.

It depends on work that is not on main at 9aa98e2aa:

- the code of a job (`openspec/changes/give-runner-jobs-their-code`);
- the reads of a job token that the Pulumi CLI makes at its start (#5885);
- the kept output of a step (#5775).

## ADR check

- **ADR 134 decision 5 (owner).** "**A step is an argument list (owner).** […] The standard output and the standard error go to one pipe, which the launcher masks and sends as the log of the step." Current rule: this ADR, with ADR 199, 330, 414, 416, 439. ADR 414 extends decision 5. **Conflict:** the standard output of the step `preview` does not go to the log when the step succeeds. This stops the change until the owner decides. See "Open questions".
- **ADR 134 decision 7 (owner).** "**Credentials go to the tool step only (owner).**" No conflict. Both steps have the role `tool`, because the server knows no other role for a step of the tool. The step `install` also gets the job token, which it does not need. `tofu init` has the same property.
- **ADR 102 decision 2.** "`plan-display` is the readable JSON plan: `tofu show -json` or `pulumi preview --json`." Not tagged as an owner decision. Current rule: this ADR, with ADR 190, 194, 210, 220, 299, 307, 353, 378. No conflict: this change makes that part.
- **ADR 101 decision 11.** "A step can name output files: `plan-display` (the readable JSON plan) and `plan-apply`". Not tagged as an owner decision. Changed by ADR 110, 130, 131, 133, 134, 164, 300, 438, 439, and none of them changes decision 11. This change adds a form of an output. The answer of the owner to the open question covers it.
- **ADR 101 decision 8.** "The server decides the steps and what they change." ADR 438 changes it. No conflict: the server gives both steps, and no caller can replace them.
- **ADR 353 decision 2 (owner, 2026-11-07).** "The default keeps today's behavior". Current rule: this ADR, with ADR 418. No conflict: today a Pulumi job does not start, so no unit has another behavior.
- **ADR 437 (owner).** It is about an apply. No conflict: a plan job makes no apply.

## Open questions

1. **May the standard output of a step go to the readable plan and not to the job log? The project owner decides, because ADR 134 decision 5 is an owner decision.**
   - **a (recommended).** Yes, for the output `plan-display` of a plan step that the server gives. The log gets the messages of the program and of the providers as text lines, for a success and for a failure. It never gets the document. The messages come at the end of the preview, not while it runs. The program of the team runs one time.
   - **b.** The text goes to the plan and to the log. Decision 5 stays as it is for the log. The log of each preview is a JSON document, which a person cannot read well, and it has the same data as the plan. A person with `job:read-logs` and without `job:read-plans` can then read the plan.
   - **c.** Two previews: one for the log and one for the plan. The program of the team runs two times with credentials, the job takes about two times as long, and the two results can differ.

Considered and answered:

- Does the job need a step before the preview? Yes. A new checkout has no packages, and `pulumi install` needs no server.
- Must the plan job save the update plan? No. Only the apply phase reads it (ADR 102 decision 2), and a plan job has none. The saved plan can hold a secret value in plain text (ADR 437), so a plan job does not store it.
- Can the document hold a secret value? A value that the program marks as secret, and that the preview knows, is not in it. A secret value that is unknown during the preview shows as unknown (ADR 437). A value that no program marks as secret is in it, as it is in the text of a normal preview. The launcher masks the messages before they go to the log, as for each other line. When such a value is a secret of a profile, the launcher marks it before the upload, so that the plan summary masks it (design decision 12, issue #6306). A secret from another place that no program marks stays in the document.
