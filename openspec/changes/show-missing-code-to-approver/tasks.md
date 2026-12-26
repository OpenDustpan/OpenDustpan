## 1. The report

- [ ] 1.1 The result document of the checkout child holds the counts and the paths, and the launcher makes the lines of the job log from them. Check: `TestMissingContent` and `TestCodeDirectory` in `pkg/launcher`.
- [ ] 1.2 `protocol.Finish` has the field `missingCode`, and the launcher sends it at each end of a phase that has a checkout. Check: a full run with a submodule, a Git LFS file and a path with a line feed.
- [ ] 1.3 The runner API checks the report and refuses a success with no report. Check: one table of hostile reports for the handler, and a test that fails without each check.

## 2. The record

- [ ] 2.1 `job.Outcome` and `job.Phase` hold the record, with their own check. Check: one table of hostile reports for the domain.
- [ ] 2.2 The conformance suite of the claimer stores the record with the end of the phase, keeps it at a late end, and removes the paths at the redaction. Check: the suite on both databases.

## 3. The answers

- [ ] 3.1 The job answer has the counts, and the plan summary the counts and the paths. Check: a handler test for a complete commit, missing code, no report, a redacted plan, and a reader without the right to read the plan.
- [ ] 3.2 `opendustpan job plan` prints them before the changes. Check: a golden output.
- [ ] 3.3 The e2e step runs a plan of a repository with a submodule through the real launcher and reads the plan summary.
- [ ] 3.4 The jobs API reference, the runner protocol text and the guide for jobs explain the notice. None of them names `failOnDenied` as a way out. Check: `make docs-lint` and a usability check in the pull request.
