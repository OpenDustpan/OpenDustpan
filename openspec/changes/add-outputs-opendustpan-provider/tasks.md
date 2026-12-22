## 1. Document and save

- [ ] 1.1 The inputs of the block, with one hostile row for each rule of the table "Inputs of the block" and for a flag. Removal test: `TestUnitOutputsInputs`. Check: `go test -run TestUnitOutputsInputs ./pkg/profile/...`.
- [ ] 1.2 `Revision.Units` and the table `profile_revision_units` in both baselines, in `backup.Tables` and in the portable spec. `profiletest` cases before the adapters: a unit ID of another namespace, a rollback, a purge of the source. Check: the profile and backup conformance suites on both stores.
- [ ] 1.3 A create, a save and a rollback resolve each unit and check the author. Removal and denial entry test: `TestSaveUnitOutputs`. Check: `go test -run TestSaveUnitOutputs ./pkg/profile/profiletest/`.

## 2. The checks and the values

- [ ] 2.1 `Checker.CheckRead` decides a `ReadByAttachment` with `outputshare.Attachments`. Removal and denial entry tests: `TestCheckAttachmentRule`, `TestCheckAttachmentAuthority` and `TestCheckAttachmentReference`. Each table lets the other check pass. Check: `go test -run TestCheckAttachment ./internal/outputsharesvc/`.
- [ ] 2.2 The adapter of `outputshare.Attachments` reads the pins of the job, on both stores. Check: the suite of `outputsharetest`, with an older revision, another attachment of the same profile and another job.
- [ ] 2.3 `outputshare.Grant` and `outputsharetest.RunSecretOutputs`, then the stores of the Pulumi stacks and the OpenTofu workspaces. Removal tests: the zero grant, a moved state, a name outside the grant. Check: the suite on both tools and both stores.

## 3. The provider

- [ ] 3.1 The change of the provider port of open question 3, with its cases in `providertest`. Check: `go test ./pkg/profile/provider/...`.
- [ ] 3.2 The adapter `outputs/opendustpan` and `outputsharesvc.BlockReader`. Removal and denial entry tests: `TestUnitOutputsUntrusted` and `TestUnitOutputsResult`. Check: `RunProviderConformance` and `go test -run TestUnitOutputs ./...` of the package.
- [ ] 3.3 The job start and the job open run the block, and refuse each other provider block as before. A failing audit store answers no value. Removal and denial entry test: `TestFixForUnitOutputs`. Check: `go test -run 'TestFixForUnit|TestOpenForJob' ./pkg/profile/profiletest/`.
- [ ] 3.4 The wiring in `pkg/dustpan`. A missing port refuses the block. Check: `go test ./pkg/dustpan/`.

## 4. The exit step and the docs

- [ ] 4.1 `TestOutputsProviderInRunnerJob` with the real runner, SQLite and PostgreSQL: an OpenTofu plan reads a plain and a secret output of a real Pulumi stack, a Pulumi preview reads both of a real OpenTofu workspace, the logs hold no secret, and the job start fails after the removal of the rule. Check: `go test -tags e2e -run TestOutputsProviderInRunnerJob ./e2e/`.
- [ ] 4.2 `docs/guides/output-sharing.md` for both directions, and the block in `docs/reference/profiles-api.md`. The guide says that the code of the unit can read each value, and that a saved plan can hold it. Check: `make docs-lint`, and the usability walk from the page alone.
- [ ] 4.3 `make check` reports zero findings. Confirmed by: CI.
