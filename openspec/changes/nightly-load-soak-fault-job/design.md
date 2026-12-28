## Context

CI tooling around three suites that main already has. No server runtime code changes, no harness change and no new dependency. The workflow runs the suites, an adapter turns each report into one common file, and a Go program compares that file with `perf/budgets.json` and plans the issue actions. The program calls the REST API of GitHub for the actions.

## Decisions

1. **Entry points and workflow shape.** The wrappers run what main has: `go run ./load` (the server supports the journal in each build, so the report holds the journal timings with no build tag), `make soak`, and `go test -json` on the fault tests with the flags of `make faults`, because the make target writes no events. They run on PostgreSQL only (`DUSTPAN_TEST_POSTGRES_URL`), so the load harness measures two instances on one database. The nightly job does not run SQLite; a SQLite row is a later change. The scope of a measurement is the suite: `load`, `soak` or `faults`. The jobs use the PostgreSQL, RustFS and Toxiproxy images of (read only) `.github/workflows/ci.yml`. The load job creates an empty bucket and runs `perf/run-load.sh --s3`. Both instances open that store with the conditional write probe. The report still covers the default flows. The workflow has `schedule` (a minute other than 0) and `workflow_dispatch` only, concurrency group `nightly-perf` with cancel-in-progress false, an `if` guard on the main branch (the staged `.github/workflows/ci.yml` has the same form), `timeout-minutes` 120 for the suite jobs, `permissions: contents: read` and `packages: read` (the PostgreSQL image is in the package registry of the organization) on the suite jobs, and `issues: write` on the compare job only. The compare job starts only when each suite job succeeded, so a suite with no measurements changes no issue. It builds `perfcompare`, because `go run` turns each exit status into 1. Actions pin to a full commit SHA. `PERF_LOAD_UNITS` sets a smaller unit count for a check on a machine; the nightly job leaves it empty. Each suite job uploads its raw report and its `measurements.json` with `if: always()`. Wrapper rules: the soak wrapper treats a `make soak` that exits non-zero as a measurement run only when the report says `Overall: FAIL` and each other failure that shows stops it (the test looks for a goroutine leak only after a verdict of PASS, so a leak in a run that also fails its own rule stays hidden until the rule passes); the soak and the fault wrapper stop on a data race, a panic or a fatal error in the output, also in the indented log of the server and also when the server recovered from the panic, because a panic is a defect and not a figure; `make soak` builds the server without the race detector, so the race check covers only the test process; the fault wrapper checks `$TOXIPROXY_URL/version` first and treats a failed test as a measurement run (the compare decides), not as a failed step. Each wrapper removes the measurements of an earlier run before its first check, so that a failed run leaves no old figures.
2. **One measurements file, with optional statistics.** `measurements.json` is a list of `{name, scope, unit, p50, p95, max}`. `p50`, `p95` and `max` are optional numbers; an adapter sets only what its source has. The load report holds one median or one timing for most fields, and never a p95, so the rule is: a field named `...P50Ms` sets `p50`; a field that is one timing or a stated maximum sets `max`; no adapter sets `p95` on main (the field stays for a later source). The name is a fixed string made by the adapter from a fixed prefix and, where the report has a list, the size or count of the row (for example load.checkpoint.full.1024k). The name never contains free text from a report. The one exception is the name of a fault test, which must match `^Test[A-Za-z0-9_]{0,99}$`. The budget key is the name. The unit and the scope must be on a fixed list, because they go into an issue.
3. **Adapters and the field map.** Prior work (on the branch only, not on main) reuses the names of the first column below where it has one (marked "prior"). Names use lowercase words, digits and hyphens, with the size of a row in KiB or the entries of a batch as the last part. A mapped field that the report lacks, a negative or non-finite number, a figure of 0 (the harness gives 0 for a median without samples), or a missing mapped list is an adapter error (the NEW errors `ErrMissingField` or `ErrInvalidFigure`): the job fails with no regression issue. A slope is the exception: it is negative when the gauge goes down during the run, and that is a normal result. A budget is never negative. The nightly run always has two instances and the journal, so a report with `secondPresent` or the journal flag false is `ErrMissingField` too: a part that disappears must not leave the job green. The adapter ignores every field that is not in the tables.

   Load report (`load-report.json`, type `Report`). Scope `load`. Units `ms` and `bytes`.

   | Report field | Name | Statistic | Unit |
   | --- | --- | --- | --- |
   | `checkpoints[].fullMs` | load.checkpoint.full.<N>k (prior) | max | ms |
   | `checkpoints[].deltaMs` | load.checkpoint.delta.<N>k (prior) | max | ms |
   | `checkpoints[].fullPeakAllocBytes` | load.checkpoint.full-alloc.<N>k | max | bytes |
   | `checkpoints[].deltaPeakAllocBytes` | load.checkpoint.delta-alloc.<N>k | max | bytes |
   | `imports[].importMs` | load.import.<N>k (prior) | max | ms |
   | `imports[].peakAllocBytes` | load.import-alloc.<N>k | max | bytes |
   | `workspaceLocks.p50Ms` | load.workspace-lock.attempt (prior) | p50 | ms |
   | `updateConflicts.p50Ms` | load.update-conflict.start (prior) | p50 | ms |
   | `namespaceUpdates.p50Ms` | load.namespace-update.start (prior) | p50 | ms |
   | `database.firstP50Ms` | load.database.first | p50 | ms |
   | `database.secondP50Ms` (`secondPresent` must be true) | load.database.second | p50 | ms |
   | `lists.workspaceListP50Ms` | load.list.workspace-page (prior) | p50 | ms |
   | `lists.workspaceListFullMs` | load.list.workspace-walk (prior) | max | ms |
   | `lists.inventoryMs` | load.list.inventory (prior) | max | ms |
   | `journal.runs[].appendP50Ms`, `appendMaxMs` (the journal supported flag of the load report, at `load/harness.go:186`, must be true) | load.journal.append.<entries> (prior) | p50 and max | ms |
   | `journal.runs[].completeMs` | load.journal.complete.<entries> (prior) | max | ms |
   | `journal.runs[].peakAllocBytes` | load.journal.alloc.<entries> | max | bytes |
   | `access.runnerRoute.gateOffP50Ms`, `gateNoListP50Ms`, `gateListP50Ms`, `gateRefusedP50Ms` | load.access.runner.gate-off, .gate-no-list, .gate-list, .gate-refused | p50 | ms |
   | `access.jobsRoute.<same four>` | load.access.jobs.<same four> | p50 | ms |

   Soak (`soak-postgres-<stamp>.csv`). Scope `soak`. The adapter reads the CSV into `Sample` values of the package `soak` and calls its `Assess`, so the slope code exists once. A run with fewer samples than `soak.MinSamples` is an adapter error (`ErrTooFewSamples`), and so is a run with no CLI run (`ErrNoMeasurement`), because its error rate would read as 0. A run with no CLI run that passed in the last `soak.MinSamples` samples is `ErrIncomplete`: the slopes of an idle server look good. Goroutines or heap missing in one of the last `soak.MinSamples` samples, or in more than 5 percent of the samples after the first third, is `ErrMissingField`, because `soak.Assess` leaves out a sample without a value. The time of the samples must increase (`ErrBadCSV`). Only the last sample may have the time of the one before it, because the run can end just after a sample and the CSV rounds the time. For the same reason, a slope can differ a little from the `.md` file.

   | Source | Name | Statistic | Unit |
   | --- | --- | --- | --- |
   | goroutines slope | soak.goroutines.slope | max | per-minute |
   | heap bytes slope | soak.heap.slope | max | bytes-per-minute |
   | file descriptors slope (no measurement when the series has no data) | soak.fds.slope | max | per-minute |
   | database connections | none: the series never has data | | |
   | total failed CLI runs over total CLI runs | soak.error-rate | max | ratio |

   The built-in rule (`slope <= threshold`, `error rate <= 0.01`) has the same direction as a budget: higher is worse. A person may accept budgets equal to the built-in thresholds or to the measured values. The soak wrapper copies the built-in verdict into the job summary and never uses it for the decision.

   Faults (`go test -json -tags faults ./e2e/faults/...`). Scope `faults`. Each top-level test gives two measurements: `faults.test.<Test>` (prior: elapsed seconds of a passing test, max, unit `s`) and `faults.failed.<Test>` (max 1 when the test failed and 0 otherwise, unit `tests`). `perf/budgets.json` has a `max` of 0 for the second figure of each fault test from the start, because no failure needs no measured value. A failed test is then a breach. A skipped test gives none. go test reports about 0 seconds for a test whose work is in a parallel subtest (on main, `TestPostgresCutThroughProxy`), so only its failed flag is of use. A stream with no test event, a build failure, a test or a package with no result (the time limit), a package that failed with none of its own tests failed, or a Toxiproxy server that does not answer is an infrastructure failure (`ErrIncomplete` or `ErrNoMeasurement`).
4. **Comparison rule.** A breach is a measured `p50`, `p95` or `max` above the budget field of the same name in the same entry, with zero tolerance. A measured field with no budget field, and a measurement with no entry, are record-only. A budget entry whose unit or scope differs from the measurement is an error (`ErrUnitMismatch`), never a pass. A budget entry or field with no matching measurement fails the job with status 2, and the summary lists it under "Budgets with no measurement": a part that disappears must not leave the job green. The issues of the other measurements still change first, and the error names the number of breaches. A test or a load row that someone removes or renames needs its budget changed in the same pull request. A measurements file with no measurement is an error, also when another file has some. Each measurement is evaluated alone. A budget change needs a reviewed pull request. Prior work compares every field and reads an absent budget field as 0, so a budget with only `max` breaches on any p50; the optional fields of this design replace that.
5. **Issues, in the compare command.** The `check` command with `-issues` opens, comments on and closes issues through the REST API of GitHub, behind the small `Issues` interface so that tests use a fake. It uses the egress client of the server (https only, public addresses only, no redirect, 30 seconds for each request, 4 MiB for each answer, no proxy) and one fixed host, `https://api.github.com`. No flag and no variable changes the host; a test gives another one to an unexported constructor. The token comes from `GITHUB_TOKEN` and the repository from `GITHUB_REPOSITORY`; the command checks both before any request. An error text replaces the token with `[token]`. This finds the exact token only: a server that sends it back in another encoding, or split, can still put it into the error. The answer comes from the one fixed host. The title is exactly `[nightly-perf] <name>`. `Find` reads the open issues of the repository with the filter `creator=github-actions[bot]`, oldest first, page by page until a page is empty, leaves out pull requests and compares the title. A page has at most 25 issues, so that a page of long issues stays below the size limit. More than 19 pages with issues (475 issues) is an error, because the issue may be on the next page. An entry of the list with no positive number, title, login, type or open state is an error too, because it can be our issue. The order keeps a new issue at the end. One gap stays: when a person closes an issue during the read and the list has more than one page, one issue can move to a page that the job already read. The job can then open a duplicate of that issue. The job reads the list one time, and a failed read is the answer for each later title, so a slow GitHub gets no new read for each breach. The search route is not used, because its index can be late. `Sync` then checks the title and the author again: the login `github-actions[bot]` with the type `Bot`. An issue with our title and another author means that the filter failed, so it is an error and no issue opens. An issue that a person opened with the same title does not pass the filter, and the job never comments on it or closes it. A breach with no open issue opens one; a breach with one adds a comment; a measurement with an open issue closes it, and then adds a recovery comment, when it gave each figure of its budget and none is over it. The close comes first, so that a close that fails does not add a comment each night. An open issue whose measurement the run did not produce stays open and is not touched. A failed call does not stop the report of the other breaches: `Sync` tries each of them and joins the errors. After a failed call it closes no issue. The command then ends with an error that names the number of breaches, and the artifact stays. A repeated run of an old workflow run would change the issues from old figures, so the command refuses `-issues` when `GITHUB_RUN_ATTEMPT` is not 1.
6. **Infrastructure failures and exit codes.** The wrapper or the adapter ends with a message that names the step when a service container is unhealthy, the harness or `go test` build fails, the report file is missing or unreadable, the run times out or is canceled, or the upload fails. The `check` command exits 0 with no breach, 1 with at least one breach (issues are synced first), and 2 for each other failure: an input that is not valid, no measurement, a budget with no measurement, or a failed call to GitHub. Status 2 does not say that there is no regression: the error names the number of breaches. The workflow reads the status: 1 fails the job with the regression issue filed; 2 fails the job and points to the error. Prior work exits 1 for both and cannot tell them apart.
7. **Docs in the existing guides.** The section "The nightly run" goes into docs/guides/load.md and docs/guides/soak.md: the schedule, the budget file, the measurement names, the rerun command, and that nightly figures are never a service level agreement. The bullets that this change answers leave "What this guide does not cover": "Budget thresholds for the nightly job" in both guides and "The nightly CI job, which is a separate issue." in `docs/guides/soak.md`. "Fault injection and crash testing" stays in both lists, because the nightly job runs the existing fault tests and adds no new fault injection to the harness or the soak run. The sentence in docs/guides/load.md:11 and the sentence in docs/guides/soak.md:82 stay true and link to the new section. No new docs page.

## Contract

Package `opendustpan.org/opendustpan/perf/compare` (prior work, reuse) and the command `cmd/perfcompare`:

```go
type Stats struct {
	P50, P95, Max *float64
	Unit, Scope   string
}
type Budgets map[string]Stats // key: the measurement name
type Measurement struct {
	Name, Unit, Scope string
	P50, P95, Max     *float64
}

func ParseBudgets(r io.Reader) (Budgets, error)
func ParseMeasurements(r io.Reader) ([]Measurement, error)
func ExtractLoad(r io.Reader) ([]Measurement, error)
func ExtractSoak(r io.Reader) ([]Measurement, error)
func ExtractFaults(r io.Reader) ([]Measurement, error)
func Evaluate(budgets Budgets, ms []Measurement) (Result, error)
func Table(res Result, runID string) string
func Sync(ctx context.Context, issues Issues, res Result, runID string) error
```

Prior work has `P50`, `P95` and `Max` as plain `float64`; this design changes them to optional values. Sentinel errors, all NEW in NEW package `perf/compare` (none is on main; the names of the prior branch are kept: `ErrNoMeasurement`, `ErrInvalidName`, `ErrInvalidFigure`, `ErrDuplicate`, `ErrTrailingData`, `ErrBadCSV`); also NEW `ErrMissingField`, `ErrUnitMismatch`, `ErrTooFewSamples`, `ErrInvalidLabel` (a unit or scope that is not on the list), `ErrTooLarge` (an input over 16 MiB) `ErrIssueAuthor` (an issue of another author with our title) and `ErrIncomplete` (a suite that stopped before its end, or fault tests that failed outside a test). Each function wraps them with `fmt.Errorf("...: %w", err)`.

Command: `perfcompare extract-load|extract-soak|extract-faults` (standard input to standard output), and `perfcompare check -budgets perf/budgets.json -run-id <id> [-issues] <measurements.json>...`. The summary is Markdown with the columns measurement, figure, measured, budget, unit, scope and run: one table of the breaches, if there are any, a list of the budgets with no measurement, if there are any, and one table of all figures, from which a person copies the first budgets.

## Reuse of prior work

Prior work: `origin/nightly-load-soak-fault-job` at 82c3e0f. It has the compare package, `cmd/perfcompare`, three wrappers, `perf/budgets.json`, a test file and the two docs sections. The tasks reuse it. Where it differs from this design, this table says which side wins and why.

| Topic | Prior work | Decision | Why |
| --- | --- | --- | --- |
| Layout | library `perf/compare`, command `cmd/perfcompare` | prior wins | It follows the `cmd/` convention that `cmd/s3bench` uses. The older plan that names `perf/compare/main.go` is stale. |
| Stores | PostgreSQL only, scope is the suite | prior wins | Smaller. A budget key is the name alone. |
| Issue title and dedup | `[nightly-perf] <name>`, exact match after a search filter, `gh` behind an `Issues` interface | prior wins, but the REST API replaces `gh` | One process, testable with a fake, no plan file. The REST client needs no lint exception for a command with variable arguments. |
| Name allowlist | `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` | prior wins | Test names have capitals. |
| Statistics | all three fields always set; a single value copied into p50, p95 and max; absent budget field is 0 | this design wins | A copied value invents p95, and an absent budget field breaches. Fields are optional. |
| Load field map | 11 rows, no allocation, database or access rows, no check for missing fields | this design wins, names of prior rows kept | More of the report, and a missing mapped field fails closed. |
| Journal timings | wrapper runs `go run ./load` without the tag | prior wins | Main removed the tag `journalrecording`: the server now supports the journal in each build. |
| Soak figures | p50, p95 and max of the raw gauges over the samples | this design wins | A raw gauge level is not the growth rule of the soak guide, and it varies with the host. The slope is the documented leak measure. |
| Soak exit | `make soak` failing stops the wrapper | this design wins | The budgets decide in the nightly job; a run that fails only its own rule is a measurement run. |
| Faults | elapsed seconds of passing tests; a failing test fails the step | both | Elapsed time stays (prior). A failed flag is added so that a failed test is a breach with an issue. |
| Exit codes | 1 for a breach and for an invalid input | this design wins | The workflow must tell a regression from an infrastructure failure. |
| Extra load flags hook | `PERF_LOAD_ARGS` | dropped | The wrapper accepts only `--s3`. It passes `-blobs s3` to the harness. `PERF_LOAD_UNITS` sets the size of a short check and accepts only a number. |
| Docs sections | both guides, the three "does not cover" bullets removed | prior wins | They need the names, the `{}` file shape and the `scope` text brought in line with this table. |

## Structure

No server structure changes. The only stored reference is `perf/budgets.json`, keyed by the stable measurement name, never by branch, runner or run names. The compare package does no network call and reads no environment variable; only `cmd/perfcompare` calls GitHub (with `GITHUB_TOKEN` from the workflow) and exits.

## Hostile input (defense in depth)

The workflow has `issues: write` and builds issue text from files. Treat every report, every budget file and the issue list as untrusted. One table for each layer, with a test per row that fails when the guard is removed:

| Layer | Hostile input | Guard |
| --- | --- | --- |
| Adapter | A report name or key with control characters, a newline, markdown, `@` or a shell word | The name is built from a fixed prefix and an integer. Free text of a report never enters a name or a title. The name of a fault test must match its allowlist (`ErrInvalidName`). |
| Adapter | A negative (except a slope), NaN, infinite or missing number | `ErrInvalidFigure`, `ErrMissingField` or a decode error; exit status 2, not a pass |
| Adapter | A report that lost a part: no second instance, no journal, no goroutine or heap data, no CLI run that passed in the last soak samples, goroutines or heap missing in one of the last 4 samples or in more than 5 percent of the samples of the growth rule, a load figure of 0 | `ErrMissingField`, `ErrInvalidFigure` or `ErrIncomplete`; exit status 2, not a pass |
| Adapter | Soak samples whose time does not increase | `ErrBadCSV`; exit status 2 |
| Measurements | An empty list or `null` in one file, next to files with data | `ErrNoMeasurement`; exit status 2 |
| Budgets, measurements | A key that appears twice, also when only the case differs (the JSON decoder takes the last value) | `ErrDuplicate`; exit status 2 |
| Budgets | An entry with a name outside the allowlist, a negative or non-finite limit, an unknown field, trailing data | the NEW function `ParseBudgets` rejects the file (the NEW errors `ErrInvalidName`, `ErrInvalidFigure`, `ErrTrailingData`); exit status 2 and no issue |
| Budgets | A unit or scope that is not on the list | `ErrInvalidLabel`; exit status 2 |
| Budgets | A unit or scope that differs from the measurement | `ErrUnitMismatch`; exit status 2, never a pass |
| Issues | An open-issue title that equals the measurement title plus text, or differs in case or spaces | `Sync` keeps an issue only on exact string equality; a near match opens a new issue |
| Issues | An open issue with our exact title that a person or another app opened | The filter `creator` is the first layer. `Sync` checks the login and the type of the author again and does not rely on it: another author is `ErrIssueAuthor`, exit status 2 and no new issue |
| Issues | So many issues that ours is not in the answer, a pull request with our title, or an answer that is not a list | more pages than the limit is an error; pull requests are left out; `null` is an error and not an empty list |
| Issues | An entry of the list that is `null`, is not open, or has no title, author or positive number | `errEntry`, exit status 2 and no new issue. `Comment` and `Close` check the number again and do not rely on the list |
| Issues | Issue body text from a measured string | the body holds only the name, scope, numbers, unit and run id that the program formats; the command refuses a run id with other characters than letters, digits, `-`, `_` and `.`, and the package also removes them |
| Issues | Title or body with quotes, new lines or a path | they go only into a JSON body; the path holds the checked repository and an integer |
| Issues | A repeated run with old figures | the command refuses `-issues` when `GITHUB_RUN_ATTEMPT` is not 1 |
| GitHub client | A repository or a token that is missing or has other characters, for example `o/..` or a new line | an allowlist for each, before any request; the error does not hold the value |
| GitHub client | A redirect, a plain http address, or a host that resolves to an address that is not public | the egress client refuses it, so the token goes to no other host |
| GitHub client | An answer that is too large, late, or has another status | the size limit and the time limit are errors and never a cut; only the expected status passes |
| GitHub client | Text of an answer in the log | one function makes the text of each error of a request or an answer, also for the status line and the headers: it replaces the token, cuts the text to 600 characters and quotes it |
| Wrapper | The measurements of an earlier run, or an output directory that cannot be made | the wrapper removes the file before its first check, and stops when it cannot |
| Wrapper | A soak run that failed for another reason than its own rule, for example a data race or a panic of the server | the wrapper stops unless the report says `Overall: FAIL`, and it stops on a data race, a panic or a fatal error in the output |
| Workflow | `${{ }}` text in a `run:` step | the workflow passes values as environment variables, with no interpolation into the script |
| Workflow | A fork pull request or a pull request trigger | no `pull_request` trigger; `issues: write` only on the compare job |

## Risks

- Budget drift when first values are accepted without review. A person reviews the first budgets pull request.
- Noisy runners cause false breaches. The recovery comment and a reviewed budget change handle it. Zero tolerance is the rule of the issue; a noisy measurement gets a larger budget in review, never a tolerance field.
- Load measurements of one run have no spread (one median or one timing). A single slow run may breach. The repeat-breach comment shows whether it lasts.

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| job duration | complete within 120 minutes. Estimate for the load harness: 2 to 4 minutes for 10,000 units, scaled from runs with 1,000 units (26 s) and 3,000 units (48 s) on a busy machine with 4 CPUs. No run with 10,000 units is measured. | minutes | each suite job of the nightly-perf workflow per run |
| soak duration | run real CLI processes for 30 minutes (the default of `make soak`) | minutes | each soak job per run |
| compare duration | finish with the measurements of one run | seconds | `perfcompare` per run, no network call |
