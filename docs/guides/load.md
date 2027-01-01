# Run the load harness

This guide shows how to run the load harness and how to read its JSON report.

## What the harness does

The harness starts its own server and replays recorded CLI request sequences.
It needs no real CLI at run time.
It measures checkpoint saves, stack imports, lock contention, update contention, database latency, and list latency.
It also measures journaled updates, and the runner and jobs routes with and without an IP allowlist.
It writes the result as one JSON report for the nightly budget job.
See [The nightly run](#the-nightly-run).

With SQLite (the default) the harness runs one instance.
With `DUSTPAN_TEST_POSTGRES_URL` set it runs two instances on one database.
The two instances share one blob directory and one key-encryption key.
Each run uses a fresh namespace, so runs never share data.

## Run it

Run the harness with the make target:

```sh
make load
```

This writes `load-report.json` in the repo root.
It uses SQLite and the default 10,000 units, half stacks and half workspaces.

Run it directly to change the output path or the unit count:

```sh
go run ./load -out /tmp/load-report.json -units 1000
go run ./load -namespace load-nightly
```

Run it against PostgreSQL with the test URL:

```sh
DUSTPAN_TEST_POSTGRES_URL=postgres://user:pass@localhost:5432/dustpan?sslmode=disable go run ./load -out pg-report.json
```

Point the URL at an empty database.
The store migrates the schema on open, and each run uses a fresh schema.

Set `DUSTPAN_LOAD_TOKEN` to override the test token.
The default token is test-only and never leaves the local process.

## Measure journaled updates

The harness replays journaled updates and reports them in `journal`.
`journal.supported` is `true` when the server chooses journal version 2.
If the server chooses version 0, the harness reports `false` and sends no batch.

```sh
go run ./load -out /tmp/load-report.json
```

Use this command for the nightly run, so that the report holds the journal timings.

## Cost in `make check`

The smoke test in `load/` adds about 2 seconds.
The `bench` target adds about 2 seconds.
It runs each benchmark once with `-benchtime 1x`:

```sh
go test -run '^$' -bench . -benchtime 1x ./pkg/stack/ ./internal/store/sqlite/
```

The benchmarks cover delta apply, gzip at the configured level, and the checkpoint store path.

## Report fields

Times use milliseconds.
Byte counts use bytes.
`p50` is the median of the measured attempts.

Top-level fields of `Report`:

| Field | Meaning |
| --- | --- |
| `time` | UTC time of the run in RFC 3339 form |
| `store` | Store under test: `sqlite` or `postgres` |
| `namespace` | Namespace that held the run |
| `units` | Unit count the run seeded |
| `durationMs` | Wall time of the full run |
| `seedMs` | Wall time of the seed phase |
| `checkpoints` | One entry per checkpoint size, see below |
| `imports` | One entry per import size, see below |
| `workspaceLocks` | Lock contention result, see below |
| `updateConflicts` | Update starts on one stack at once, see below |
| `namespaceUpdates` | Update starts on many stacks in one namespace at once, see below |
| `database` | Multi-instance result, see below |
| `lists` | List latency result, see below |
| `journal` | Journaled update result, see below |
| `access` | Runner route and jobs route result, see below |

Each entry of `checkpoints` holds one body size:

| Field | Meaning |
| --- | --- |
| `sizeBytes` | Deployment size that the run saved |
| `fullMs` | Time of the full (verbatim) save |
| `deltaMs` | Time of the delta save |
| `fullPeakAllocBytes` | Peak heap bytes sampled during the full save |
| `deltaPeakAllocBytes` | Peak heap bytes sampled during the delta save |

Peak values cover server and client together.
The server runs in-process, so the sampler meets both sides.

Each entry of `imports` holds one body size:

| Field | Meaning |
| --- | --- |
| `sizeBytes` | Deployment size that the run imported |
| `importMs` | Time of the import |
| `peakAllocBytes` | Peak heap bytes sampled during the import |
| `checkpointBytes` | Stored checkpoint size in bytes |

`workspaceLocks` holds the lock contention run on one workspace:

| Field | Meaning |
| --- | --- |
| `goroutines` | Worker count that locked at once |
| `rounds` | Lock rounds per worker |
| `locks` | Locks won |
| `conflicts` | 409 answers counted as refused |
| `p50Ms` | Median lock attempt latency |

`updateConflicts` and `namespaceUpdates` have the same fields.

`updateConflicts` starts all its updates on one stack. The stack lock lets one update start and refuses the others with 409, so this run measures the conflict path.

`namespaceUpdates` starts one update on each of many stacks in one namespace. No stack lock refuses a start, so this run measures contention on the namespace fence and on the store. Every update starts.

| Field | Meaning |
| --- | --- |
| `attempts` | Update starts attempted at once |
| `started` | Updates that started |
| `conflicts` | Starts refused with 409 |
| `p50Ms` | Median start attempt latency |

`database` holds the update start latency over the instances:

| Field | Meaning |
| --- | --- |
| `instances` | Server instance count: 1 or 2 |
| `storesOpen` | Store handle count: 1 or 2 |
| `firstP50Ms` | Median start latency on instance 0 |
| `secondP50Ms` | Median start latency on instance 1 |
| `secondPresent` | True when a second instance ran |

With one instance `secondP50Ms` stays 0 and `secondPresent` stays false.

`lists` holds the list latency with a full inventory:

| Field | Meaning |
| --- | --- |
| `units` | Unit count that the run seeded |
| `unitsListed` | Unit count that the inventory returned |
| `workspaceListP50Ms` | Median latency of one workspace page read |
| `workspaceListFullMs` | Time to walk all workspace pages |
| `inventoryMs` | Time of the inventory read |

`journal` holds the journaled update runs.
Each run starts one update that offers journaling, sends the batches in order, and completes the update.
A batch holds an entry that opens and an entry that ends each resource, so 2 entries are 1 resource of about 1 KiB.
The harness gzips a batch of 1 KiB or more, as the Pulumi CLI does.

| Field | Meaning |
| --- | --- |
| `supported` | True when the server chose a journal version above 0 |
| `runs` | One entry for each entry count, see below |

Each entry of `runs` holds one entry count:

| Field | Meaning |
| --- | --- |
| `entriesPerBatch` | Journal entries in one batch: 2, 20 and 200 by default |
| `batches` | Batches sent in the run |
| `batchBytes` | Size of one batch before gzip |
| `sentBytes` | Total batch bytes before gzip |
| `appendP50Ms` | Median time of one batch append |
| `appendMaxMs` | Longest batch append |
| `appendTotalMs` | Sum of the append times |
| `completeMs` | Time to complete the update, which builds the checkpoint from the batches |
| `peakAllocBytes` | Peak heap bytes sampled during the appends |

`access` holds the runner route and the jobs route.
The runner route lists the runner pools of a namespace.
The jobs route reads one queued job.
Both routes run the namespace read check, which includes the IP allowlist check.
The harness times each route in four states:

| State | Server | Namespace |
| --- | --- | --- |
| `gateOff` | IP allowlists off | The run namespace |
| `gateNoList` | IP allowlists on, also for the bootstrap token | The run namespace, with no list |
| `gateList` | IP allowlists on | A namespace with a list of `listEntries` entries that holds the client |
| `gateRefused` | IP allowlists on | A namespace with a list that does not hold the client |

The refused request gets the same answer on both routes: status 403 with the error code `access.ip-not-allowed`.
`refusedStatus` and `refusedCode` hold that status and code.
A different answer ends the run.
The refused timing covers that answer only.
The server writes an audit entry only for the first refusal of a principal, action and scope in a window.
The timed requests therefore write no audit entry.

| Field | Meaning |
| --- | --- |
| `requests` | Requests in each timing, after 10 warm-up requests |
| `listEntries` | Entries in the list that holds the client |
| `runnerRoute`, `jobsRoute` | One entry for each route, see below |

Each route entry holds `method`, `path`, `refusedStatus`, `refusedCode`, and these medians in milliseconds:

| Field | Meaning |
| --- | --- |
| `gateOffP50Ms` | Median with IP allowlists off |
| `gateNoListP50Ms` | Median with IP allowlists on and no list |
| `gateListP50Ms` | Median with a list that holds the client |
| `gateRefusedP50Ms` | Median of a refused request |

The harness sends the requests one at a time from the local process.
So the medians show the cost on the server and not the load of many clients.

## Measure the blob flows

The blob flow mode times the CLI flows that write a blob, and a backup and a restore.
It does not seed the 10,000 units of the nightly run.

```sh
go run ./load -flows blobs -out /tmp/blob-report.json
```

The mode runs one instance with a backup target.
The server runs with `Run`, as the server binary does, so its backup worker runs.
The run first writes a data set: `-dataset-units` workspaces with one state version each and as many stacks with one checkpoint each.
It takes a backup of the data set, then restores it with `force`.
Then it times `-reps` OpenTofu state uploads on one workspace (lock, upload, unlock) and `-reps` Pulumi updates, each on its own stack.
A failed attempt counts in the report and does not stop the run.

These flags change the mode:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-blobs` | `fs` | Live blob store: `fs` (a directory) or `s3` |
| `-s3-probe` | `true` | Open the S3 store with the conditional-write probe, as the server binary does |
| `-reps` | `20` | Timed state uploads and timed checkpoint saves |
| `-state-bytes` | `65536` | Size of each timed state |
| `-checkpoint-bytes` | `262144` | Size of each timed checkpoint |
| `-dataset-units` | `20` | Workspaces and stacks in the data set |
| `-backup` | `true` | Take the backup and the restore |
| `-http-timeout` | `120` | Bound of each request in seconds |
| `-max-duration` | `0` | Bound of the whole run. `0` sets no bound |

With `-blobs s3` the run reads the S3 server from `DUSTPAN_TEST_S3_ENDPOINT`, `DUSTPAN_TEST_S3_BUCKET`, `DUSTPAN_TEST_S3_ACCESS_KEY` and `DUSTPAN_TEST_S3_SECRET_KEY`.
These are the same variables as `make test-s3` and the e2e suite.
Each run writes under its own key prefix.
A store that ignores `If-None-Match` fails the probe, so run it with `-s3-probe=false`.

The report holds `config`, `datasetMs`, `durationMs` and these fields:

| Field | Meaning |
| --- | --- |
| `backup` | The backup of the data set: `ran`, `ms`, `state` and `error` |
| `restore` | The restore of that backup. A restore first takes a backup of the live data, so its time holds that backup too |
| `stateUpload` | The declare of a state version and the PUT of its content |
| `stateCycle` | Lock, state upload and unlock |
| `checkpointSave` | The first checkpoint save of an update |
| `updateCycle` | Update create and start, checkpoint save and complete |

Each flow entry holds `samples`, `p50Ms`, `p99Ms`, `maxMs`, `errors` and `firstError`.
The S3 latency benchmark (`make bench-s3`) runs this mode for each network profile.
See [S3 latency benchmark](../reference/s3-latency-benchmark.md).

## Measure several instances

The scale mode runs real `opendustpan serve` processes, not in-process servers.
It starts `-instances` processes of one installation on one PostgreSQL database and one S3-compatible bucket.
It puts a round-robin balancer in front of them.
The balancer checks `/health/ready` of each instance every 250 ms, sends each request to the next healthy instance, and never retries a request.
It answers 503 with `Retry-After: 1` when no instance is healthy.

```sh
go build -o /tmp/opendustpan ./cmd/opendustpan
DUSTPAN_TEST_POSTGRES_URL='postgres://<user>:<password>@localhost:5432/<empty database>?sslmode=disable' \
DUSTPAN_TEST_S3_ENDPOINT=http://127.0.0.1:9000 DUSTPAN_TEST_S3_BUCKET=<bucket> \
DUSTPAN_TEST_S3_ACCESS_KEY=<key> DUSTPAN_TEST_S3_SECRET_KEY=<secret> \
go run ./load -flows scale -binary /tmp/opendustpan -instances 3 -clients 32 -units 500 -out scale-report.json
```

Use a new, empty database for each run.
The mode makes the namespace, seeds `-units` units, and makes one workspace for each client.
Each client then repeats one cycle until the run stops:

1. Create a stack, then run one Pulumi update on it: create, start, one checkpoint save, complete.
2. Run one OpenTofu apply on its own workspace: lock, declare a state version, upload the state, unlock.
3. Read one page of 100 workspaces, and read the inventory.

These flags change the mode:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-binary` | (none) | The path of the `opendustpan` binary. Required |
| `-instances` | `1` | The number of server processes |
| `-clients` | `16` | The number of simulated users |
| `-warmup` | `10s` | The time of load before the measurement |
| `-duration` | `60s` | The time of the measurement |
| `-think` | `0` | The wait of each client between two cycles. With `0` the clients run as fast as they can |
| `-restart` | `false` | After the measurement, stop instance 0 with SIGTERM, start it again, and keep the load for `-restart-tail` |
| `-restart-tail` | `20s` | The time of load after the restarted or killed instance is ready |
| `-kill` | `false` | After the measurement, end instance 0 with SIGKILL, keep it down for `-kill-down`, start it again, and keep the load for `-restart-tail`. It does not go with `-restart` |
| `-kill-down` | `20s` | The time that the killed instance stays down |
| `-store-pid` | `0` | The process ID of the object store, to measure its CPU |
| `-units` | `10000` | The units to seed. Use a smaller number, for example 500 |

The report holds these fields:

| Field | Meaning |
| --- | --- |
| `machine` | CPU count and model, memory, operating system, architecture and Go version of the host |
| `instances`, `clients`, `thinkMs`, `units` | The settings of the run |
| `steady` | The requests that began in the measurement window: `requests`, `errors`, `errorRate`, `requestsPerSec`, `errorStatuses` and one entry in `routes` for each route |
| `resources` | The CPU in cores, averaged over the window, of the server processes, PostgreSQL, the object store and the harness. Also the client connections to PostgreSQL (mean and maximum), the transactions each second, and the CPU cost of 1000 requests in core-milliseconds |
| `restart` | With `-restart`: the stop time and the start time of the instance. Also the requests `during` the restart (SIGTERM to ready) and `after` it. The mode sets `stopError` or `startError` when the stop or the start failed. The report is then not the report of a restart |
| `kill` | With `-kill`: `takeoverMs` is the time from the SIGKILL to the start of the last request that failed while the instance was down. `startMs` is the start time of the new process. `down` and `after` hold the requests in the two phases. The mode sets `killError` or `startError` when the kill or the start failed. The report is then not the report of a kill |
| `clientErrors` | The client calls that failed, over the whole run |

Each entry of `routes` holds `requests`, `errors`, `p50Ms`, `p95Ms`, `p99Ms` and `maxMs`.
A request is an error when the connection fails or the status is 400 or above.
The times run from the start of the request to the response headers.
The harness groups the requests by what the server does, for example `tofu lock` and `pulumi checkpoint save`, not by the name of a unit.

The mode reads the CPU time of the processes from `/proc`, so it runs on Linux only.
A field that nobody measured is absent from `resources`. A field whose read failed at the start or at the end of the window is absent too. `resources.unmeasured` names each absent field. A value of 0 is a measured 0. The PostgreSQL CPU needs two things. The data directory that the database reports must hold a readable `postmaster.pid`. The database must also run in the process namespace of the harness. The object store CPU needs `-store-pid`. The mode stops at the start when it cannot read `/proc`.
The mode starts each server process as the leader of its own process group, and a stop sends SIGTERM to the group. Known limit: if you send SIGKILL to the harness, the server processes stay running and you must stop them yourself. A SIGINT or a SIGTERM to the harness stops them.
With `-kill`, nothing tells the balancer that the instance ended. Its health check finds that, as the check of a load balancer does. The time in `takeoverMs` depends on the interval of that check, which is 250 ms here.
The harness, the balancer, the server processes, PostgreSQL and the object store share the CPUs of one host.
So the numbers depend on that host.
The [measured sizing page](measured-sizing.md) shows a run and its limits.

## The nightly run

The workflow `nightly-perf.yml` runs three suites each night at 00:11 UTC: this harness, the [soak run](soak.md) and the Toxiproxy fault tests.
A person can also start it by hand.
It never runs on a pull request.
Each suite runs on PostgreSQL and writes a file `measurements.json`.
Both instances of the load harness use one bucket on a RustFS service.
The job creates the bucket before the run.
The workflow then compares the measurements with the budgets in `perf/budgets.json`.

For a short local check, run the load harness with a directory for blobs, then run the soak test and the comparison.

```sh
export DUSTPAN_TEST_POSTGRES_URL=postgres://user:pass@localhost:5432/dustpan?sslmode=disable
PERF_LOAD_UNITS=50 perf/run-load.sh
SOAK_DURATION=60s perf/run-soak.sh
go build -o /var/tmp/perfcompare ./cmd/perfcompare
echo '{}' > /var/tmp/budgets.json
/var/tmp/perfcompare check -budgets /var/tmp/budgets.json -run-id local perf-out/load/measurements.json perf-out/soak/measurements.json
```

To use the same storage as the nightly load job, create an empty test bucket and set the four `DUSTPAN_TEST_S3_*` variables listed above.
Run `PERF_LOAD_UNITS=50 perf/run-load.sh --s3` in place of the load command.
It runs the same flows and checks that the store honors conditional writes.

The example uses an empty budget file, because each budget needs its measurement.
With the measurements of all three suites, leave out `-budgets` to use `perf/budgets.json`.

`perf/run-toxiproxy.sh` runs the fault tests and also needs `TOXIPROXY_URL`, the URL of the API of a Toxiproxy server.
The nightly run does not set `PERF_LOAD_UNITS` and `SOAK_DURATION`, so it uses 10,000 units and 30 minutes.

### Measurements

A measurement has a name, a unit, a scope and one or more of the figures `p50`, `p95` and `max`.
The scope is the suite: `load`, `soak` or `faults`.
An adapter sets only the figures that its report has.
A median is `p50`, and a single timing or a stated maximum is `max`.
No suite reports `p95`.

| Name | Figure | Unit |
| --- | --- | --- |
| `load.checkpoint.full.<N>k`, `load.checkpoint.delta.<N>k` | `max` | `ms` |
| `load.checkpoint.full-alloc.<N>k`, `load.checkpoint.delta-alloc.<N>k` | `max` | `bytes` |
| `load.import.<N>k` | `max` | `ms` |
| `load.import-alloc.<N>k` | `max` | `bytes` |
| `load.workspace-lock.attempt`, `load.update-conflict.start`, `load.namespace-update.start` | `p50` | `ms` |
| `load.database.first`, `load.database.second` | `p50` | `ms` |
| `load.list.workspace-page` | `p50` | `ms` |
| `load.list.workspace-walk`, `load.list.inventory` | `max` | `ms` |
| `load.journal.append.<entries>` | `p50` and `max` | `ms` |
| `load.journal.complete.<entries>` | `max` | `ms` |
| `load.journal.alloc.<entries>` | `max` | `bytes` |
| `load.access.runner.<state>`, `load.access.jobs.<state>` | `p50` | `ms` |
| `faults.test.<Test>`, the elapsed time of a test that passed | `max` | `s` |
| `faults.failed.<Test>`, 1 when the test failed and 0 when it passed | `max` | `tests` |

`<N>` is the body size in KiB, and `<entries>` is the entry count of a journal batch.
`<state>` is `gate-off`, `gate-no-list`, `gate-list` or `gate-refused`.
The elapsed time of a fault test does not include its parallel subtests.
The [soak guide](soak.md#the-nightly-run) names the soak measurements.

### Budgets

`perf/budgets.json` holds one entry for each measurement name.
An entry holds the unit, the scope and only the figures that it limits:

```json
{
  "load.workspace-lock.attempt": { "p50": 60, "unit": "ms", "scope": "load" },
  "load.checkpoint.full.1024k": { "max": 90, "unit": "ms", "scope": "load" },
  "faults.failed.TestLatencyThroughProxy": { "max": 0, "unit": "tests", "scope": "faults" }
}
```

A figure above its budget is a breach.
There is no tolerance.
A figure with no budget is record-only: the summary and the artifact show it, and it cannot fail the job.
A budget with no measurement fails the job with status 2.
The error and the section "Budgets with no measurement" of the summary name it.
When you remove or rename a fault test or a load row, change its budget in the same pull request.
A key that appears twice in the file is an error, also when only the case of its letters differs.

The file has a budget of 0 for the failures of each fault test from the start, so a failed fault test fails the job.

To set the other budgets, copy the measured values from the job summary or from `measurements.json` into `perf/budgets.json`.
A person reviews that pull request.
No job changes a budget.

### Issues and the exit status

The job keeps one issue for each measurement that is over its budget, with the exact title `[nightly-perf] <name>`.
It uses only an issue that the GitHub Actions app opened.
It does not touch an issue of a person with the same title.
A repeat breach adds a comment.
The job closes the issue, and then adds a comment, when each figure of the budget is within its limit again.
An issue stays open when the run did not produce its measurement.

`perfcompare check` changes issues only with the flag `-issues`.
It then calls the REST API of GitHub at `https://api.github.com` and reads these variables, which the workflow sets:

- `GITHUB_TOKEN`, a token that can write issues.
- `GITHUB_REPOSITORY`, the owner and the name of the repository, for example `owner/name`.
- `GITHUB_RUN_ATTEMPT`, which must be 1.

If you repeat an old workflow run, the compare step fails and changes no issue, because its figures are old.
Start a new run instead.

Its exit status tells a regression from another failure:

| Status | Meaning |
| --- | --- |
| 0 | No measurement is over its budget |
| 1 | At least one measurement is over its budget |
| 2 | An input is not valid, a file or a budget has no measurement, or a call to GitHub failed |

Status 2 does not mean that there is no regression.
When a budget has no measurement or a call to GitHub failed, the error names the number of measurements that are over budget.

`go run` changes the status, so build the command as in the example above.

A report that lost a part, for example the timings of the journal or of the second instance, is not valid.
A load figure of 0 is not valid either, because the harness gives 0 for a median without samples.
A data race, a panic or a fatal error in the output of the soak run or of the fault tests also stops the job.
A suite can also end without measurements, for example when a service container is not healthy or the time limit stops the job.
The job then fails, names the step in its log, and changes no issue.

Read a failed run:

```sh
gh run view <run-id>
```

Run the workflow again after a fix:

```sh
gh workflow run nightly-perf.yml
```

The nightly figures come from shared CI machines.
They show a change from run to run, and they are never a service level agreement.

## What this guide does not cover

These items are not part of the harness:

- Real CLI runs against the harness server.
- Runner protocol routes that need a joined runner, and the start of a job through a pool.
- Fault injection and crash testing.
