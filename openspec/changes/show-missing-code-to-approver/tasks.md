Each guard task names its removal test, and the test of its denial entry where the server refuses.

## 1. The report

- [ ] 1.1 The step child makes the record with the form of a path in `design.md`, and the launcher checks it and makes the lines of the job log from it. Check: `TestMissingContent` and `TestCodeDirectory` in `pkg/launcher`. Removal test: `TestCheckoutAnswerRefusesABadRecord`, one table of hostile answers.
- [ ] 1.2 `TestLongestPaths`: a commit with 50 submodules, each with a path of 4,096 bytes made of `<`, control characters, quotes, backslashes and bytes that are not UTF-8, goes through the real child and the real handler, and the phase succeeds.
- [ ] 1.3 `protocol.Finish` has the field, and the launcher sends it at each end of a phase that has a checkout. Check: a full run with a submodule and a Git LFS file.
- [ ] 1.4 The runner API checks the report after it knows the phase. Removal test: `TestFinishRefusesABadCodeReport`, one table straight to the handler. Denial entry: `TestFinishCodeReportAudit` reads the entry with the reason `missing-code-invalid` and no path.

## 2. The record

- [ ] 2.1 `job.NewMissingCode`. Removal test: `TestNewMissingCodeRefuses`, one table of hostile values. It writes no audit entry: the handler does.
- [ ] 2.2 `job.CheckCodeReport`, called by the handler and by the claimer. The handler ends the phase as failed. Removal tests: `TestFinishWithNoCodeReport` for the handler, which reads the state and the reason of the job and has a row for a lost claim, an error of the store, and a phase with no step records, and a case of the claimer suite in `jobtest` for the claimer alone. Denial entry: the reason `missing-code-absent`.
- [ ] 2.3 The claimer suite: the record is stored with the end, a second finish changes nothing, a failed plan and an apply keep the counts only, a replan clears it, and a changed row gives the error for a damaged job. Check: the suite on both databases.
- [ ] 2.4 The fixtures of `jobtest`, the fake runners and the helpers of the e2e suite send a report for a job with a commit.

## 3. The answers

- [ ] 3.1 The job answer, the plan summary and the reveal have the field. Check: a handler test for each status, a deliver phase, the list of jobs, a redacted plan, and a reader without the right to read the plan.
- [ ] 3.2 `opendustpan job plan` prints the lines. Check: a golden output for a complete commit, missing code, more than 50 entries, each other status, an answer with no field, an unknown status, and a path with an escape. An answer with `reported` and no counts or a negative count gives an error.
- [ ] 3.3 The e2e step runs a plan of a repository with a submodule through the real launcher and reads the plan summary and the output of the command.
- [ ] 3.4 The API description, the clients and `internal/api/apidesc/openapi.json` are generated again. Check: the test of `internal/api/apidesc` that compares the description with the handlers, and `make clients-check`.
- [ ] 3.5 `docs/reference/jobs-api.md`, `docs/reference/runner-api.md` (the body of the finish) and `docs/guides/jobs.md` explain the notice. They say that a redaction of the plan or of the log hides the paths, and that the job row and the backups keep them. None of them names `failOnDenied` as a way out. Check: `make docs-lint` and a usability check in the pull request.
