## Pull requests

Each part is one pull request with its own security review. They land in this order: 1, 2, 3, 4, 5, 6. Parts 1 and 2 have no caller until part 5. Part 6 needs #5659 and the namespace read of the job token.

Another pull request builds the first refusals of a configuration version (`speculative` `false` and the like). Read it before part 5, and do not build them again.

## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" on main. The section "What main does not have" of the proposal lists what the first version of this change missed.

## 1. The file set (`internal/source/fileset`)

- [x] 1.1 Add the package with the Contract of `design.md`, and its `leak_test.go`. Check: `TestGolden` compares the manifest, the digest and each byte of the tar file with the files in `testdata`, and `TestSameBytes` converts one tree from two archives with another order, other owners and other times, and gets one digest.
- [x] 1.2 SECURITY. The reader of the archive. Test: `TestConvertHostile`, one row for each refusal: a path that is absolute, has `..`, a backslash, a control character or text that is not UTF-8, a duplicate, a file below a file, a hard link, a device, a FIFO, a sparse file, a link that leaves the tree, a link to a link, and data after the archive. Removal test: remove a rule, and its row fails. Denial entry: none in the package, the handler of part 5 writes it.
- [x] 1.3 SECURITY. The limits, each at the limit and one above it. Test: `TestConvertLimits`, with a gzip stream that expands. Removal test: remove a limit, and its row fails. Denial entry: none, as 1.2.
- [x] 1.4 SECURITY. `Read` does not trust the manifest. Test: `TestReadHostile` and `TestReadDigest`: another digest, a form that is not canonical, an unknown field, and each rule of 1.2 in a manifest with a correct digest. Removal test: as 1.2. Denial entry: none, the launcher ends with exit code 68.
- [x] 1.5 SECURITY. `Unpack` does not trust the tar file and writes only below its root. Test: `TestUnpackHostile`, `TestUnpackLastChecks`, `TestUnpackWriteLayer` and `TestUnpackLinkLayer`. Removal test: as 1.2. Denial entry: none, as 1.4.
- [x] 1.6 SECURITY. The fuzz targets `FuzzConvert` and `FuzzRead`. Check: an archive that `Convert` accepts passes `Read` and `Unpack`.

## 2. The configuration version and the run

Three pull requests: 2.1 to 2.3, then 2.4 to 2.6, and then 2.6a to 2.8 with 2.6c.

- [x] 2.1 Conformance first: the suite of the port in `internal/remoterun`, one case for each method and error.
- [x] 2.2 The two tables, the queries and the adapters. Check: the suite passes on SQLite and PostgreSQL, and the backup covers both tables. A run and a configuration version of two workspaces is refused in the insert.
- [x] 2.3 SECURITY. The upload token takes one content and ends. Test: `TestUploadTokenOnce` (the same bytes again change nothing, other bytes are refused, and two uploads at the same time store one) and `TestUploadTokenExpired`, sent to the store. Removal test: remove each compare, and its test fails. A restore ends each capability, because a version that waits in the backup can have taken a content after it: `RunBackup`. Denial entry test: part 5 reads the entry of a refused upload.
- [x] 2.4 SECURITY. The tar file is sealed and bound to its file set and its unit. Test: `TestTarSwap`. Removal test: remove the binding, and it fails. Denial entry: none, the reader fails with an error of the server.

- [x] 2.5 The table `file_sets` with its port in `internal/filesets` and its conformance suite. Check: two units with one digest have two records, and two writes of one key give one record.
- [x] 2.6 The history item `file-set`: the redaction and the purge of RFC 74 section 8. Check: `historytest.RunRedactor` passes, a redacted file set does not open, also when its row lost the mark, and the purge of a unit deletes its rows and its files.
- [ ] 2.6c The expiry of RFC 74 section 8, and the delete of the redacted files from the live blob store. Check: an upload with no run expires after 24 hours, and a redacted tar file is not readable after a restore. The delete removes the content and the wrapped item key, with one audit entry before and one after each try. A failed delete stays pending with its reason and is tried again, and a stop between the two parts leaves a record that the next run finishes. The route that takes an upload (5.2) goes live only when a redaction deletes the bytes in the live blob store.
- [ ] 2.6b The rows have a bound. A sweep removes a configuration version that no run uses, when its upload never came or was refused, with a record. A workspace has a limit of its runs and versions, with the effective value in the API. Check: a loop of creates and refused uploads reaches the limit and gets a 4xx, and the sweep reads an index and not the whole table. It merges before, or with, the route that creates versions (5.2).
- [ ] 2.6a SECURITY. The copies of a redacted upload. Test: `TestRedactListsCopies`: three uploads of one content and one of another, a redaction of one lists the other two, and `sameContent` redacts all three. A copy in another unit is never in the answer. Removal test: remove the compare of the unit, and it fails. Denial entry: covered by the redaction routes.
- [ ] 2.7 The five limits of a pool, with the effective values in the API. Check: a pool with a lower limit refuses an upload that the defaults accept, and the error names the limit and the setting.

- [ ] 2.8 SECURITY. The limit of the stored bytes of a workspace. Test: `TestStorageLimit`, at the limit and one byte above it, and with two uploads at the same time, on SQLite and PostgreSQL. `TestStorageLimitMakesRoom`: the oldest ended plan goes first, only as many go as needed, and each has one audit entry with the cause `storage-limit`. An upload stays when its run is open, waits or applied, and when no run used it yet. With too little room in total, nothing is redacted and the answer is 422. A failed insert redacts nothing. The count includes the bytes of a redacted upload until its delete is done, so a late delete never makes room that is not there. Removal tests: remove the count, and then the check of the runs, and each time a test fails. Denial entry: none, the limit is a 422.

## 3. The inputs of a job

- [ ] 3.1 The source kind `cli`, `Spec.FileSet`, `Spec.Variables` and `StartRequest.ID`. Check: a start with a location and a file set answers `ErrInvalid`.
- [ ] 3.1a The insert of a job refuses the job of a remote run that ended, in the transaction of the insert and under the lock that `EndRemoteRun` holds. `EndRemoteRun` already refuses a run whose job exists. Check: a start and an end at the same time give one of the two, on SQLite and PostgreSQL, and never both. It merges before, or with, the first code that starts the job of a remote run.
- [ ] 3.2 SECURITY. The values of the variables are in the sealed blob only. Test: `TestVariablesNowhereElse` starts a job with a marker value and searches the job document, the stored plan display, the audit entries, the decision record, the server log and the plain bytes of the database and the blob store. Removal test: write the values to the spec, and it fails. Denial entry: none.
- [ ] 3.3 SECURITY. The three session routes read the job from the claim. Test: `TestInputsOfAnotherJob`, with a lost claim and with the session of another job. Removal test: remove the check of the claim, and it fails. Denial entry test: the lost claim writes the entry that the other session routes write.

- [ ] 3.4 SECURITY. The end of a job deletes its variables. Test: `TestVariablesDeletedAtEnd`, one row for each end state, with a crash before the delete of the blob. Removal test: keep the key, and it fails. Denial entry: none.

## 4. The launcher

- [ ] 4.0 The port of the unpack in `pkg/launcher/run`, with its implementation over `internal/source/fileset` in `cmd/dustpan-launcher`. Check: a launcher with no implementation refuses an assignment with a file set, and `make lint` and `make sdk-surface` give no new finding.
- [ ] 4.1 The download, the check and the unpack as the step user, with exit code 68 and its reason. The SHA-256 of the tar file comes before the first write, and the tree moves from a staging directory in one step. Check: `TestFileSetPhase`, with and without a step user, and with a tar file whose last byte differs.
- [ ] 4.1a `TF_FORCE_LOCAL_BACKEND` for each step of an OpenTofu job. Check: `TestStepForcesLocalBackend`, and the e2e step counts one run for one `tofu plan`.
- [ ] 4.2 SECURITY. The file of the variables: mode 0600, on the memory volume, removed after the step, for tool steps of the plan phase only. Test: `TestVariableFile`. Removal test: skip the remove, and it fails. Denial entry: none.
- [ ] 4.3 SECURITY. The masking. Test: `TestVariablesMasked` with a value split across two chunks, a string in a list, and an escaped string. Removal test: add the expression only, and a row fails. Denial entry: none.

## 5. The TFE routes

- [ ] 5.1 `execution-mode` of a workspace, stored by the ID of the workspace. Check: `local` by default, and 409 `runner.pool-required` for `agent` with no pool.
- [ ] 5.1a The removal of the last pool for jobs. Conformance first, in `runnertest`: `ErrPoolNeeded` with the number of the workspaces, and success for a pool that is not the last one, for a pool of the purpose `sweeps`, and after each workspace is `local`. Check: `TestLastPoolRace` runs the removal and the set to `agent` at the same time, in both orders, on SQLite and PostgreSQL, and never ends with an `agent` workspace and no pool. A case of its own: `ErrPoolInUse` for a pool that an `agent` workspace names, success after the workspace names another pool or is `local`, and `ErrPoolNeeded` when both rules match. Removal test: remove the count, the lock, and then the check of the named pool, and a test fails each time.
- [ ] 5.1b `opendustpan doctor` names each `agent` workspace of a namespace with no pool. Check: a test restores such a backup, reads the output, and starts a run that answers 409 `runner.pool-required`.
- [ ] 5.1c The fields that the CLI reads first (table in `design.md`). Check: `TestRemoteFields` with a principal that has `unit:run-plan` only, and an e2e step with that principal.
- [ ] 5.1d SECURITY. A read by ID, by name and in the list answers the ID of the effective pool, also when it is the default of the namespace. The routes by ID and by name have one handler. A write of `agent-pool-id` sets the pool in the unit settings, through the service of the tool-neutral settings route, so both routes have one check and one audit entry. Test: `TestWorkspacePoolHostile`: a principal with `unit:write` and `unit:run-plan` but no `unit:manage`, a job token, the ID of a pool of another namespace, a pool for sweeps only, a pool name in place of an ID, and an ID that is not valid. Each one changes nothing. Removal test: remove the check of the adapter, and then the one of the service, and a row fails each time. Denial entry test: the same test reads the entry of the refused write.
- [ ] 5.2 The routes of the Contract, in NEW file `internal/api/tfe/remoteplan.go`. Check: `go test ./internal/api/tfe/ -run TestRemotePlan` with one test for each scenario of the spec. `TestRemotePlanMissingPoolCode` has a row for a caller without the action, who gets the existing denial and never 409.
- [ ] 5.3 SECURITY. The allowlist of the arguments of a run, with the parser of resource addresses for `target-addrs` and `replace-addrs`, and the count of the masked values. Test: `TestRemotePlanArgumentsHostile`, with valid addresses such as `module.a["x"].aws_instance.b[0]`, and `FuzzResourceAddress`. Removal test: remove a rule, and its row fails. Denial entry: none, a value that is not valid is a 422.
- [ ] 5.4 SECURITY. The signed log URL (`internal/logurl`) of ADR 452 decision 8, with a purpose key of its own in the session key ring. A rotation keeps the old key for checks until its last URL ends. Test: `TestLogURLHostile`, with one good row for a URL of the old key: another job, phase, principal, expiry or MAC, a phase that ended more than 15 minutes ago, a URL past its limit, and a principal that lost `job:read-logs` or that is disabled. Removal test: remove each check, and its row fails. Denial entry test: each refusal writes a denied entry with no part of the URL. A token with a bad MAC gives an entry with a fixed subject, through the denial limiter, because its principal is only a claim. Only a token with a good MAC gives an entry that names its principal.
- [ ] 5.4a SECURITY. The token of a log URL and the token of an upload URL are not in a log of the server or in an audit entry. Test: `TestLogTokenNowhere` reads with a good token, a bad one and an expired one, and searches the server log at the debug level, the audit entries, the metrics and the error answers. Removal test: log the path in place of the route pattern, and it fails. Denial entry: covered by 5.4.
- [ ] 5.5 SECURITY. A job token writes nothing on these routes. Test: `TestJobTokenRefused`, one row for each route that writes. Removal test: remove the check of the adapter, and then the one of the service, and a row fails each time. Denial entry test: the same test reads the entry.
- [ ] 5.6 The gates of `change.propose`: a refusal ends the run `errored` with no job, and the log that the server makes names the gate or the decision record. Check: `TestServerMadeLog`, with a principal that has no `job:read-logs`, and an e2e step that finds the text on the terminal.
- [ ] 5.7 SECURITY. The upload route gives one answer for an unknown version and for a wrong capability, and the read routes refuse a run and a version of a deleted workspace. Test: `TestUploadAnswersAlike` compares the status, the body and the headers, and `TestReadsOfDeletedWorkspace` reads by ID after the delete. Removal test: map the two errors to two answers, or remove the check of the workspace, and a test fails. Denial entry test: both refused uploads write the same entry. It is in the same pull request as these routes.

## 6. The end-to-end step and the docs

- [ ] 6.1 The e2e step with the real OpenTofu CLI in NEW file `e2e/remote_plan_test.go`, for each version of the matrix, on SQLite and PostgreSQL: `tofu plan` shows the log of the runner with a secret `-var` masked, `tofu apply` shows the refusal of ADR 254 decision 7, a cancel ends the job, and a `local` workspace starts no job.
- [ ] 6.2 The docs page `docs/guides/remote-execution.md`. It says that a proxy in front of the server can log the path of a log URL. Check: an e2e test runs each command of the page as written.
- [ ] 6.2a The new terms are in `GLOSSARY.md`: configuration version, remote run, file set, log URL.
- [ ] 6.3 `make check` and `make e2e` pass. The API description and the clients come from their generators.
- [ ] 6.4 The usability check: a person follows the page from the setup to a plan. The transcript is in the pull request body.
