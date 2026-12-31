# Design

## Context

See the proposal for the facts about the CLI. The structure of a job, the claim, the session and the upload of a plan do not change. The project owner approved this change on 31 December 2026. The decision amends ADR 134 decision 5 for the server-declared Pulumi display step only.

## Decisions

1. **One preview.** The step `preview` runs `pulumi preview --non-interactive --stack=<namespace>/<project>/<stack> --json --show-sames --show-replacement-steps`. `internal/pulumiplan` needs the last two flags: without them the document leaves out a new name of a resource and the delete of an old copy, and no count tells it. One preview has two destinations: the structured standard output becomes the readable plan, and masked program and provider messages become job log text.
2. **Never `--show-secrets`.** The planner builds the arguments from constants and the checked name of the stack. No value of a request goes into them, except the name. A native Pulumi secret field stays masked as the CLI writes it, with `[secret]` in the document and in the messages. The document holds no value, so a reveal does not disclose it. The tests cover native Pulumi secret fields as well as unmarked secrets of a profile.
3. **`install` before `preview`.** It is `pulumi install --non-interactive`, in the directory of the code location. The packages go into the checkout. The plugins go into the plugin directory of the job, which the next step reads.
4. **A form of an output, not a flag.** An output has exactly one source: a path, a program, or the standard output of its step. The type has unexported fields and one constructor for each source, so an output with two sources or with none cannot exist. A JSON form that names two sources does not decode.
   The source `standardOutput` is valid only for the part `plan-display` of the server-declared Pulumi `preview` step of a plan job. The server refuses it for another tool, another part (for example `plan-apply`), another phase, another role, a custom step or a step that a unit setting names. The launcher checks the same at the step start. The form produces `plan-display` only. It does not produce `plan-apply` and cannot supply a saved apply plan. The two parts stay distinct (ADR 101 decision 11 and ADR 102 decision 2).
5. **The capture is the kept output of #5775.** The launcher writes to a file with no name and with mode 0600. The step has credentials, so the place matters more than for a program after the step: the file has no path that this step or a later step can open, and each descriptor of the launcher closes on exec. The step gets only the write end of a pipe. The file goes away with the process of the launcher. Only the server-declared Pulumi display step gets this capture.
   The launcher reads the pipe to its end. After a write error or 256 MiB it drops the rest, so that a full disk does not block the step, and then it fails the step with that reason.
6. **The standard error keeps its pipe.** It goes to the log as today, so a message of the CLI is there while the preview runs.
7. **The log shows the messages, not the document.** This is the same for a step that succeeds and for one that fails, because a person looks for a `console.log` or a warning of a provider in the log of the job. The document has a list `diagnostics` with the messages of the CLI and of the program. A new package `pkg/launcher/internal/pulumidiag` reads only that list, from a stream, and holds one message at a time. It reads diagnostics of every severity, including `error`, because the CLI writes the message that stopped a failed preview in that list. A message has at most 64 KiB and the list at most 1 MiB; a longer one is cut, and the log says it. The launcher reads the tool from the field `tool` of the assignment, which the server sets from the unit of the job. It uses this reader only for the value `pulumi`. The steps, the outputs and the log know no tool; this reader and the credential files of a tool step are the only code of the launcher that does. It sends each message through the masker of the step.
   On unparseable output the log gets one diagnostic line that says the output is not a readable plan, and no raw bytes of the output. The launcher never falls back to the job log for the document. Each message is one or more text lines. A warning and an error keep the word that the CLI puts before them, and a message with a resource has the URN of the resource before it. Without this, the log of a preview is empty, also for a failure. The document itself never goes to a log: it can have 256 MiB, and a person with `job:read-logs` may have no right to read a plan. The launcher stores a plan only for a preview that ended with exit code 0 and has no diagnostic with severity `error`. `internal/pulumiplan` refuses a document with an error diagnostic as `plansummary.ErrPlanFormat`.
8. **The end of the step.** Only a complete document of a step that ended with the exit code 0 and no diagnostic with severity `error` becomes a plan:

   | End | Log | Plan |
   | --- | --- | --- |
   | Exit code 0, complete, no error-severity diagnostic, not empty | the masked messages, and one line with the size | stored |
   | Exit code 0, complete, with an error-severity diagnostic | the masked messages | none; the step fails |
   | Exit code 0, text that is not a complete readable Pulumi preview | the diagnostic, without raw bytes | none; the step fails |
   | Exit code 0 and no text | the reason "the step wrote no output" | none; the step fails |
   | Another exit code, also with `AllowFailure` | the masked messages, or the diagnostic when the text is not a readable preview | none; without `AllowFailure` the step fails |
   | Timeout, cancel or stop signal | the reason, and the messages when the document is complete | none; the phase ends as today |
   | More than 256 MiB, or a write error | the reason | none; the step fails |
   | A child that keeps the output open after the end of the step | the reason; the launcher ends the process group | none; the step fails |
   | Lost claim | nothing | none; the launcher sends nothing more |
9. **A first line.** The standard error of a preview is empty, so a long preview would write nothing for minutes. At its start, the log says that the launcher keeps the standard output of the step as the readable plan.
10. **An older launcher.** It does not know the field `standardOutput`, and it would see an output with an empty path. It refuses the empty path before the step starts, so it never runs the preview and loses the plan. A test keeps this for the oldest release that the server accepts.
11. **An allowlist of tools.** `checkRunnerTool` stays an allowlist, with the two tools. An unknown tool is refused.
12. **The secrets of a profile are marked before the upload.** A program can put a secret of a profile into a property and not mark it, and then the preview holds it in plain text. The launcher holds the texts that it hides in the job log. For a job with such texts, it marks each value of the document that contains one, with the rules of issue #6306 for OpenTofu: at least 4 bytes, the encoded forms and the lines of a text, a text inside a longer value, and a text in the key of a map, which marks the whole map.
    - The CLI writes `[secret]` in place of a native Pulumi secret field. The marking leaves it unchanged, and a reveal does not disclose a value that the document does not hold. The tests cover native Pulumi secret fields as well as unmarked secrets of a profile.
    - The mark is the object that Pulumi uses for a secret value (the signature key with the signature of a secret), with the value in it. The server masks this object today and still sees that the value changes. The text `[secret]` in place of the value would make two different values equal, and an approver would see no change.
    - `internal/pulumiplan` gets one change: a reveal shows the value in the profile-secret mark, and not the mark. A native `[secret]` stays masked with `MaskNotStored`, also in a reveal. A reveal needs `unit:read-secrets`, as today.
    - The marking covers the inputs and the outputs of the old and the new state of each step, and the configuration of the stack in the document.
    - A name cannot hold the mark, for example a URN, an ID or a message in the list `diagnostics`. There, `[masked]` replaces the text, as in the job log, and the phase goes on. A short secret such as "prod" is in many names, and a refusal would fail each plan of the stack.
    - Two resources can have the same URN after this. The reader joins the steps of a replacement by the URN and the ID. So it does not join a step whose URN or ID has a mask: each step stays on a row of its own.
    - The phase fails and stores no plan when the launcher cannot read or mark the document completely, when the document of such a job has more than 64 MiB (the limit of the reader of the summary), or when a restart lost the texts. The reason holds no text of the document. A job with no such texts skips the marking. Unparseable output fails the step under decision 8, also when the job has no texts of a profile.

## Security

The text of the preview comes from the program of the team, which can be hostile.

| Layer | Attack | Test |
| --- | --- | --- |
| Planner: the name of the stack | a name that reads as a flag or a path | `TestPulumiPlanStepsRefuseHostileNames` |
| Planner: the arguments | a flag that shows secret values, or saves an apply plan | `TestPulumiPreviewNeverShowsSecrets`, `TestPulumiPreviewNeverSavesPlan` |
| Planner: the artifacts | a saved apply plan from the plan-only path | `TestPulumiPlanStoresNoApplyPart` |
| Server: the form of an output | two sources, the part `plan-apply`, another tool, a custom step, a step of the role `hook`, a step of the apply phase | `TestValidateStepsRefusesStandardOutput` |
| Protocol: the decode of an assignment | the same, from a server with a fault | `TestAssignmentRefusesStandardOutput` |
| Launcher: the start of the step | the same, and the flag `--show-secrets` in the arguments | `TestLauncherRefusesStandardOutput` |
| Launcher: the size | a program that writes without an end | `TestCaptureStopsAtItsLimit` |
| Launcher: the end of the output | a child that keeps the output open after the step | `TestCaptureRefusesAnOpenOutput` |
| Launcher: the place of the text | a step that looks for the file by a name or through a descriptor | `TestCaptureHasNoName`, `TestStepGetsNoDescriptorOfTheCapture` |
| Launcher: a full disk | a write error during the step | `TestAFullDiskDoesNotBlockTheStep` |
| Launcher: the reader of the messages | a message without an end, a very deep document, a message with control characters | `TestHostileDiagnostics`, `FuzzDiagnostics` |
| Launcher: unparseable output | text that is not JSON, a truncated document, a non-preview document, also with a secret | `TestUnparseableOutputIsDiagnostic` |
| Launcher: the log of a failed step | a secret value of the profile in a message, a property of the document | `TestFailedCaptureIsMasked`, `TestDocumentNeverInTheLog` |
| Launcher: the marking of the readable plan | a secret of a profile in a property, in a key, in a longer text, in an encoded form, in a URN, and a native secret field that stays marked | `TestPreviewMarksProfileSecrets`, `TestPreviewThatCannotBeMarked` |
| Server: the masking of a marked value | a native Pulumi secret field, a value marked from a profile secret | `TestMarkedValueOfAPreview` |
| Server: the join of the steps | two resources whose masked URN is the same | `TestMaskedNamesAreNotJoined` |
| Server: the reader of the plan | a document that is not a preview, a very large document | the tests of `internal/pulumiplan`, which exist |

A checked structure makes an output with two sources impossible in the server. The launcher cannot rely on it, because it can meet a server of another version. So its checks stay, each with a test of its own. The masker knows only the values that the launcher got, and not the secrets of the stack. For those, the protection is that the CLI writes `[secret]`, which the proposal shows for five versions, and that only messages go to the log.

## Contract

The JSON of an output in the assignment and in the job record gets one new field:

```json
{"kind": "plan-display", "standardOutput": true}
```

- `standardOutput` is absent or `true`. With `true`, `path` and the arguments of a program are absent.
- `standardOutput` is valid only for the part `plan-display` of the server-declared Pulumi `preview` step of a plan job. The plan record has no `plan-apply` part from this form.
- A job start or an assignment with another form fails with `job.ErrInvalid` in the server. The launcher ends with exit code 64 before it starts a step.
- No route, status code or table changes. The answer 422 `job.unsupported` stays for an apply and a destroy of a stack.

## Risks

- A preview with a very large document needs up to 256 MiB of disk on the runner. This is the limit of a part of a plan (`job.MaxPlanPart`).
- `pulumi install` gets packages from the network. In a pool with network rules, the rules must allow the package registry. The guide says it.
- A program can write a false document. The gates treat the plan as a statement of the runner, as for OpenTofu (ADR 353).
