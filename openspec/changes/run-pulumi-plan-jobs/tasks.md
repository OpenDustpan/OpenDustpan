# Tasks

## 1. The output of a step

- [ ] 1.1 SECURITY. The source of an output is a type with one constructor for each source, and the server refuses each other form. Test: `TestValidateStepsRefusesStandardOutput`. Removal test: remove a check, and its row fails. Denial entry: `TestStartRefusesStandardOutputOfASetting` reads the denied entry of a start whose unit setting has this form.
- [ ] 1.2 SECURITY. The decode of the assignment and the start of the step check the form again, and the start refuses `--show-secrets` in a Pulumi step. Tests: `TestAssignmentRefusesStandardOutput`, `TestLauncherRefusesStandardOutput`. Removal test: remove a check, and its row fails. Denial entry: none, because the launcher refuses before a request. The report of the phase names the reason.
- [ ] 1.3 SECURITY. The launcher keeps the standard output of the step, with the limit and the check of its end. Tests: `TestCaptureStopsAtItsLimit`, `TestCaptureRefusesAnOpenOutput`, `TestCaptureHasNoName`, `TestStepGetsNoDescriptorOfTheCapture`, `TestAFullDiskDoesNotBlockTheStep`. Removal test: each fails without its guard. Denial entry: none, as 1.2.
- [ ] 1.4 SECURITY. The reader of the messages (`pkg/launcher/internal/pulumidiag`), with its limits. Tests: `TestHostileDiagnostics`, `FuzzDiagnostics`, and `TestDiagnosticsOfRealPreviews` with a document of each CLI version. Removal test: remove a limit, and its row fails. Denial entry: none, as 1.2.
- [ ] 1.5 SECURITY. A step that succeeds and a step that fails send the messages to the log, with the masks, and never the document. Tests: `TestMessagesAreInTheLog`, `TestFailedCaptureIsMasked`, `TestDocumentNeverInTheLog`. Removal test: send the text without the masker, and the second test fails. Denial entry: none, as 1.2.
- [ ] 1.6 SECURITY. Each end of the step (design decision 8). Test: `TestCaptureEnds`, one row for each end. Removal test: store the text for another end, and its row fails. Denial entry: none, as 1.2.
- [ ] 1.7 An older launcher refuses the new form before the step starts. Check: `TestOldFormRefusesStandardOutput` decodes the assignment with the type of the oldest accepted release.

## 2. The start of a Pulumi plan

- [ ] 2.1 SECURITY. The steps `install` and `preview` of a stack. Tests: `TestPulumiPlanSteps`, `TestPulumiPlanStepsRefuseHostileNames`, `TestPulumiPreviewNeverShowsSecrets`. Removal test: remove the check of the name, and the second test fails. Denial entry: `TestStartRefusesHostileStack` reads the denied entry.
- [ ] 2.2 `checkRunnerTool` accepts Pulumi, and refuses an unknown tool. Checks: `TestCheckRunnerToolRefusesToolsWithoutRunner` and `TestPlannerRefusesAPulumiStack` have the new rule. `TestApplyStartRefusals` still refuses an apply and a destroy of a stack.

## 3. The proof

- [ ] 3.1 The e2e step: a runner runs `pulumi install` and `pulumi preview` on a commit of the fake Git host, with each Pulumi CLI version of `e2e/tool.go`, on both databases. Check: `TestJobSourcePulumi`. The plan route shows the new resource, the job log has no secret value, and the state of the stack does not change.
- [ ] 3.2 The e2e step of a program that fails. Check: `TestJobSourcePulumi`: the job ends as failed, its log has the message of the program, and it has no plan.
- [ ] 3.3 Remove the text "no runner runs the Pulumi CLI yet" from `docs/guides/run-triggers.md` and `docs/reference/jobs-api.md`, and describe the two steps there, in `docs/guides/jobs.md` and in `docs/reference/launcher.md`. The runner guide names the programs that the image needs. Check: `make docs-lint` and `make test-docs` pass.
- [ ] 3.4 The usability check: a person starts a Pulumi plan and reads it, from the guide alone. Check: the transcript is in the pull request body.
- [ ] 3.5 Confirm `make check`. Check: zero findings. Confirmed by: CI.
