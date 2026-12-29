# Run the soak harness

This guide shows how to run the soak harness and how to read its reports.

## What the run does

The run starts one server binary and drives many real Pulumi CLI and
OpenTofu processes against it for a set duration.
Each worker holds one stack or one workspace and repeats a small change:
`pulumi up` with a changed output, or `tofu apply` with a changed output.
The driver samples the server every 10 seconds and writes a CSV of the
samples with a short Markdown verdict.

Each sample holds goroutines and heap bytes from `GET /api/server/metrics`,
open file descriptors of the server process from `/proc/<pid>/fd`, and the
error rate of CLI runs that ended in the interval.

The database connection series always stays empty.
The server exports no database pool gauge, and neither store exposes
`sql.DBStats`, so no gauge was added.
Its verdict is always "no data" and never fails the run.

## Run it

Run the full run with the make target:

```sh
make soak
```

This runs 4 Pulumi workers and 4 OpenTofu workers for 30 minutes against
SQLite, and writes timestamped CSV and Markdown files to `soak-reports/`.

Prove the harness with a short run:

```sh
make soak SOAK_DURATION=60s
```

Set the worker counts and the report directory:

```sh
make soak SOAK_DURATION=3m SOAK_PULUMI=2 SOAK_TOFU=2 SOAK_REPORT_DIR=my-reports
```

Run it against PostgreSQL with the test URL:

```sh
DUSTPAN_TEST_POSTGRES_URL=postgres://user:pass@localhost:5432/dustpan?sslmode=disable make soak
```

With the URL set the run uses PostgreSQL, else it uses SQLite.
One run covers one store.
Point the URL at an empty database.
Each run uses a fresh schema, so runs never share data.

The run needs Linux for the OpenTofu workers.
Off Linux the Pulumi workers still run, and the log says why the OpenTofu
workers stay down.
It also needs `E2E_SERVER=binary`, which the make target sets.
The first label of `E2E_PULUMI_VERSIONS` and `E2E_TOFU_VERSIONS` selects the
CLI releases.

## Growth rule

The verdict fits a least-squares slope per minute over the last two thirds
of the samples.
The first third is warm-up and never counts.
A run with fewer than 4 samples reports "too few samples" instead of a
slope.

The run fails when a slope passes its threshold, or when failed CLI runs
over total CLI runs passes 0.01:

| Metric | Threshold per minute |
| --- | --- |
| Goroutines | 1.0 |
| Heap bytes | 1048576 (1 MiB) |
| Open file descriptors | 1.0 |
| Database connections | 1.0 (no data, never fails) |

The first nightly run records values, and a person accepts them as budgets.
Until then these thresholds are starting points, not budgets.
See [The nightly run](#the-nightly-run).

Short runs of about a minute prove the harness only: workers, sampling
and reports. Their verdict may fail on noise: with few samples a small
change reads as a steep slope, so the verdict applies to full-length runs.

## Report files

Each run writes two files with the store and the UTC start time in the
name, for example `soak-sqlite-20260102-150405.csv` and the matching `.md`.
The test's working directory is the e2e package, so the default directory
`soak-reports/` means `e2e/soak-reports/` when run with `make soak`:

- The CSV holds one row per 10 s sample: elapsed seconds, goroutines, heap
  bytes, file descriptors, database connections (empty), CLI runs,
  failures, and the interval error rate.
- The Markdown holds the verdict per metric with its slope and threshold,
  the totals, and the overall verdict.

## The nightly run

The workflow `nightly-perf.yml` runs this soak run each night at 00:11 UTC on PostgreSQL, for the default 30 minutes.
A person can also start it by hand.
It never runs on a pull request.

`perf/run-soak.sh` runs `make soak` and turns the CSV into these measurements:

| Name | Figure | Unit |
| --- | --- | --- |
| `soak.goroutines.slope` | `max` | `per-minute` |
| `soak.heap.slope` | `max` | `bytes-per-minute` |
| `soak.fds.slope` | `max` | `per-minute` |
| `soak.error-rate` | `max` | `ratio` |

The slopes come from the same calculation as the growth rule, on the samples of the CSV.
The CSV rounds the time of each sample to 0.1 seconds, so a slope can differ a little from the Markdown file.
A slope is negative when the series falls during the run.
The file descriptor series has data on Linux only.
Without data, it gives no measurement.

The job fails and has no measurements in each of these cases:

- The run has fewer than 4 samples.
- No CLI run passed in the last 4 samples.
- One of the last 4 samples has no goroutines or no heap.
- More than 5 percent of the samples after the first third have no goroutines or no heap.
- The server does not answer at the end of the run.
- The output shows a data race, a panic or a fatal error. This includes the log of the server and a panic that the server recovered from.
- `make soak` failed for another reason than the growth rule or the error rule, for example a goroutine leak.

The checks have two limits:

- `make soak` builds the server without the race detector, so a data race shows only in the test process.
- The test looks for a goroutine leak in its own process only when the run passes. A run that fails the growth rule can hide a leak.

The budgets in `perf/budgets.json` decide the nightly run, not the growth rule.
A budget entry limits one slope or the error rate:

```json
{
  "soak.goroutines.slope": { "max": 1, "unit": "per-minute", "scope": "soak" },
  "soak.error-rate": { "max": 0.01, "unit": "ratio", "scope": "soak" }
}
```

Until a person accepts a budget, a run that fails the growth rule does not fail the nightly job.
The job summary shows the verdict of the growth rule for information.

A figure above its budget fails the job and opens one issue with the title `[nightly-perf] <name>`.
Read a failed run with `gh run view <run-id>`.
Run the workflow again after a fix:

```sh
gh workflow run nightly-perf.yml
```

The nightly figures come from shared CI machines.
They are never a service level agreement.
The load guide describes the [budgets, the issues and the exit status](load.md#the-nightly-run).

## What this guide does not cover

These items are not part of the harness:

- Fault injection and crash testing.

The harness reuses the e2e helpers, but not the load/ helpers:
synthetic replay does not fit a real-CLI soak.
