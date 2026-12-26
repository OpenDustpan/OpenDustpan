## 1. The scan

- [ ] 1.1 Move the reader to `pkg/runner/gitpack` with its tests, and no change of its code. Check: the tests and the fuzz target pass, and the launcher imports the new path.
- [ ] 1.2 The scan gives the counts and the paths of a commit. Check: a table with a submodule, a Git LFS file, a pointer stored as a delta, a link with the text of a pointer, a file above 1,024 bytes that starts as a pointer, 60 entries, and a path with a line feed.
- [ ] 1.3 Measure the time, the memory and the temporary disk, and put the numbers in the pull request. Check: a benchmark for a usual repository and one near the limits.
- [ ] 1.4 The launcher and the scan find the same content. Check: one test that runs both on the same packs.

## 2. The filter

- [ ] 2.1 `source.fetch` keeps a temporary copy, scans it and applies the filter. Check: with `failOnDenied`, a commit without such content is ready, and a commit with it fails with the counts and the paths.
- [ ] 2.2 The temporary files go at each end. Check: tests for success, a refused pack, a cancel, and a start after a killed process.
- [ ] 2.3 A hostile pack never makes a snapshot ready. Check: one table for the handler, with each guard removed one time.

## 3. The record

- [ ] 3.1 The record has a constructor with its checks. Check: one table of hostile values.
- [ ] 3.2 The snapshot store and the job store hold it. Check: the conformance suites on both databases, with a row that somebody changed, a late end of a phase, and the redaction.

## 4. The answers

- [ ] 4.1 The job answer has the counts, and the plan summary the counts and the paths. Check: a handler test for a complete commit, missing code, no record, a redacted plan, and a reader without the right to read the plan.
- [ ] 4.2 `opendustpan job plan` prints them before the changes. Check: a golden output.
- [ ] 4.3 The e2e step runs a plan of a repository with a submodule through the real launcher and reads the plan summary, and then one with `failOnDenied`.
- [ ] 4.4 The text of the job log, the jobs API reference, the reference of the source filter, the operator guide (disk) and the guide for jobs are correct for the new behavior. The sentence "with `failOnDenied`, each job of the namespace that gets code fails" goes away. Check: `make docs-lint` and a usability check in the pull request.
