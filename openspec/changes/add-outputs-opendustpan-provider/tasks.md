## 1. Document, save and attach

- [ ] 1.1 The inputs of the block, with one hostile row for each rule of the table "Inputs of the block" and for a flag. Removal test: `TestUnitOutputsInputs`. Check: `go test -run TestUnitOutputsInputs ./pkg/profile/...`.
- [ ] 1.2 `Revision.Units` and the table `profile_revision_units` in both baselines, in `backup.Tables` and in the portable spec. `profiletest` cases before the adapters: a unit ID of another namespace, a purge of the source, and `TestRollbackKeepsUnits` with a source that was made again. Check: the profile and backup conformance suites on both stores.
- [ ] 1.3 A create and a save resolve each unit and check the author. A rollback checks the author on each stored ID that still exists. Removal and denial entry tests: `TestSaveUnitOutputs` and `TestRollbackUnitOutputs`. Check: `go test -run 'TestSaveUnitOutputs|TestRollbackUnitOutputs' ./pkg/profile/profiletest/`.
- [ ] 1.4 An attach and a re-authorize check the caller on each source, also of an imported profile. Removal and denial entry test: `TestAttachUnitOutputs`. Check: `go test -run TestAttachUnitOutputs ./pkg/profile/profiletest/`.

## 2. The read by an attachment

- [ ] 2.1 `outputshare.Output.HoldsSecret`, set by the sources of both tools. A plain object with the shape of the Pulumi marker is not a secret. Check: the cases of `outputsharetest` on both tools.
- [ ] 2.2 The adapter of `outputshare.Attachments` reads the pins of the job, on both stores. Check: the suite of `outputsharetest`, with an older revision, another attachment of the same profile and another job.
- [ ] 2.3 `Reader.CheckAttachmentStart`, which writes no entry. Removal test: `TestAttachmentStart`. Task 3.3 has the test of the denied entry. Check: `go test -run TestAttachmentStart ./internal/outputsharesvc/`.
- [ ] 2.4 `ReadRequest.Claim`, the port `JobClaims` with its conformance cases on both stores, and `Reader.ReadForAttachment`, through the `Checker`. `TestAttachmentReadRequest` refuses each other mix of `Attachment`, `Claim` and `Caller`. Removal and denial entry tests: `TestAttachmentReadRule`, `TestAttachmentReadAuthority`, `TestAttachmentReadReference` and `TestAttachmentReadClaim`. Each table lets the other check pass. `TestAttachmentReadState` covers a renamed source, a source that was made again, no state, a state that the client encrypted, a state that moved one time and two times, and a rule that was narrowed during the load. `TestAttachmentReadDenialLimit` covers the limit, with two jobs. `TestAttachmentReadEntry` checks the subject, the job ID and the authority of an allowed entry and of a denied entry. Check: `go test -run TestAttachmentRead ./internal/outputsharesvc/`.

## 3. The provider

- [ ] 3.1 `DynamicOutputs` and `Origin` in the provider port. The cases of `providertest` come first. Removal tests: `TestDynamicOutputs`, one row for each refusal of `design.md`, and `TestCheckDynamicResult`, with a missing output, one that nobody declared and a secret mark that the declaration does not have. `TestRunOrigin` proves that each adapter gets a copy. Check: `go test ./pkg/profile/provider/...`, and `go list -deps` shows no import cycle.
- [ ] 3.1.1 The five classes of `BlockError`, after the code of `open-profiles-in-runner-jobs`. Check: `TestBlockErrorClasses` in `pkg/profile/provider`.
- [ ] 3.2 The adapter `outputs/opendustpan`. Removal and denial entry tests: `TestUnitOutputsUntrusted` and `TestUnitOutputsResult`. Check: `RunProviderConformance` and `go test -run TestUnitOutputs ./...` of the package.
- [ ] 3.3 The port `profile.Blocks`. The job start and the job open run the block, and refuse each other provider block as before. A failing audit store answers no value. Removal and denial entry test: `TestFixForUnitOutputs`. Check: `go test -run 'TestFixForUnit|TestOpenForJob' ./pkg/profile/profiletest/`.
- [ ] 3.4 The wiring in `pkg/dustpan`, and one row for each code of the table "Errors" in the tests of the profile API and the jobs API. A missing port refuses the block. Check: `go test ./pkg/dustpan/ ./internal/api/profile/ ./internal/api/jobs/`.

## 4. The exit step and the docs

- [ ] 4.1 `TestOutputsProviderInRunnerJob` with the real runner, SQLite and PostgreSQL: an OpenTofu plan reads an output of a real Pulumi stack, a Pulumi preview reads an output of a real OpenTofu workspace, a secret output fails the job with its reason, and the job start fails after the removal of the rule. Check: `go test -tags e2e -run TestOutputsProviderInRunnerJob ./e2e/`.
- [ ] 4.2 `docs/guides/output-sharing.md` for both directions, and the block and its errors in `docs/reference/profiles-api.md`. The guide says that the code of the unit can read each value, and that a saved plan can hold it. Check: `make docs-lint`, and the usability walk from the page alone.
- [ ] 4.3 `make check` reports zero findings. Confirmed by: CI.
