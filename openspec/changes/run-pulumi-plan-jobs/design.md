# Design

## Context

See the proposal for the facts about the CLI. The structure of a job, the claim, the session and the upload of a plan do not change.

## Decisions

1. **One preview.** The step `preview` runs `pulumi preview --non-interactive --stack=<namespace>/<project>/<stack> --json --show-sames --show-replacement-steps`. `internal/pulumiplan` needs the last two flags: without them the document leaves out a new name of a resource and the delete of an old copy, and no count tells it.
2. **Never `--show-secrets`.** The planner builds the arguments from constants and the checked name of the stack. No value of a request goes into them, except the name.
3. **`install` before `preview`.** It is `pulumi install --non-interactive`, in the directory of the code location. The packages go into the checkout. The plugins go into the plugin directory of the job, which the next step reads.
4. **A form of an output, not a flag.** An output has exactly one source: a path, a program, or the standard output of its step. The type has unexported fields and one constructor for each source, so an output with two sources or with none cannot exist. A JSON form that names two sources does not decode.
5. **The capture is the kept output of #5775.** The launcher writes to a file with no name and with mode 0600. No step can open it by a name, and it goes away with the process of the launcher.
6. **The standard error keeps its pipe.** It goes to the log as today, so a message of the CLI is there while the preview runs.
7. **A failed step shows its text.** The launcher reads the captured text and sends it through the masker and the limits of the log of the step. So the masks are the same as for each other line. Without this, the log of a failed preview is empty.
8. **An allowlist of tools.** `checkRunnerTool` stays an allowlist, with the two tools. An unknown tool is refused.

## Security

The text of the preview comes from the program of the team, which can be hostile.

| Layer | Attack | Test |
| --- | --- | --- |
| Planner: the name of the stack | a name that reads as a flag or a path | `TestPulumiPlanStepsRefuseHostileNames` |
| Planner: the arguments | a flag that shows secret values | `TestPulumiPreviewNeverShowsSecrets` |
| Server: the form of an output | two sources, the part `plan-apply`, a step of the role `hook`, a step of the apply phase | `TestValidateStepsRefusesStandardOutput` |
| Launcher: the form of an output, again | the same, from a server of another version | `TestLauncherRefusesStandardOutput` |
| Launcher: the size | a program that writes without an end | `TestCaptureStopsAtItsLimit` |
| Launcher: the end of the output | a child that keeps the output open after the step | `TestCaptureRefusesAnOpenOutput` |
| Launcher: the log of a failed step | a secret value of the profile in the text | `TestFailedCaptureIsMasked` |
| Server: the reader of the plan | a document that is not a preview, a very large document | the tests of `internal/pulumiplan`, which exist |

A checked structure makes an output with two sources impossible in the server. The launcher cannot rely on it, because it can meet a server of another version. So its check stays, with a test of its own.

## Contract

The JSON of an output in the assignment and in the job record gets one new field:

```json
{"kind": "plan-display", "standardOutput": true}
```

- `standardOutput` is absent or `true`. With `true`, `path` and the arguments of a program are absent.
- A job start or an assignment with another form fails with `job.ErrInvalid` in the server. The launcher ends with exit code 64 before it starts a step.
- No route, status code or table changes. The answer 422 `job.unsupported` stays for an apply and a destroy of a stack.

## Risks

- A preview with a very large document needs up to 256 MiB of disk on the runner. This is the limit of a part of a plan (`job.MaxPlanPart`).
- `pulumi install` gets packages from the network. In a pool with network rules, the rules must allow the package registry. The guide says it.
- A program can write a false document. The gates treat the plan as a statement of the runner, as for OpenTofu (ADR 353).
