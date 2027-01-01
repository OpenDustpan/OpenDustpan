# Agent pre-run of change-hold 3.3

I followed [the runner guide](../../../docs/guides/runners.md#a-change-with-no-proof-of-completion)
as the on-call operator on revision `15adf42a13`. I used the compiled
`opendustpan` binary, its standard input, the server's ordinary HTTP handler
on loopback and an isolated SQLite store. The fixture supplied
`DUSTPAN_SERVER` and a personal token through `DUSTPAN_ADMIN_TOKEN`.

The fixture used the setup of `TestMountedCLIReleaseHold` and
`TestHoldReleaseHTTP` in `pkg/dustpan`. It placed an existing state and
a hold on workspace `acme/web`, ID `ws-1`. Its opening time was 2 ms
after the Unix epoch. It had no running process, provider or recoverable
job record. The reason below is test input. This exercise starts at an
existing hold. Task 3.1 still needs real interrupted applies.

## Find the hold and check access

- Reading `GET /api/dustpan/v1/namespaces/-/units/ws-1` showed
  `lease-ended` and the opening time without a job ID.
- The private preview showed `job-lost`. Its job read returned
  `404 job.not-found`. A missing job does not establish an outcome.
  I checked the separate job response cases with
  `TestJobDocumentReportsOpenHold` in `internal/api/jobs`.
- A viewer could read the unit. The preview returned `403 access.denied`
  and the audit log recorded a denied `unit:write-forced` for `user:bob`.
  The CLI did not print a job or send a release.

## Confirm the release

```text
$ opendustpan units release-hold --namespace acme ws-1 --reason "The process stopped and I checked the state"
Open holds on acme/ws-1:
  job-lost  1970-01-01T00:00:00.002Z  lease-ended
Check the infrastructure before releasing these holds. Type yes to release.
no
opendustpan: release not confirmed
```

The command exited 1. Only a GET reached the server. Another preview
still listed `job-lost`. I ran the same command and entered `yes`. It
sent one POST and exited 0. The next preview returned `"changeHolds":[]`.
A new sealed state version had a different lineage. A repeat of the
command exited 1 with `the stack or workspace has no change hold`.

## Check a deleted unit

The fixture then deleted the workspace and supplied a hold with an
unknown reason code, as in the restore case of `TestHoldReleaseHTTP`.
I copied `deletedAt` from `GET /api/dustpan/v1/namespaces/acme/deleted-units`.
Omitting the flag or adding 1 ms gave exit 1 and no POST.

```text
$ opendustpan units release-hold --namespace acme ws-1 --reason "The process stopped and I checked the state" --deleted-at 2026-12-01T13:01:00.123Z
Unit deleted at 2026-12-01T13:01:00.123Z
Open holds on acme/ws-1:
  job-deleted  1970-01-01T00:00:00.002Z  unknown
Check the infrastructure before releasing these holds. Type yes to release.
yes
```

Both requests used the selected time. The command exited 0. The next
preview was empty and deleted inventory still listed the workspace.
The audit log showed exactly two successful forced writes by `user:al`,
one for each release, with the supplied reason.

## Friction in the first run

The viewer refusal, missing selector and stale time all gave
`cannot read holds, check the server and token`. This gave no command
to check the required access or how to select a deletion. A useful hint
must keep an unreadable target indistinguishable from a missing one.
The human walk remains open in [person-steps](../person-steps/tasks.md).

## Repeat after the help change

I repeated the same walk with the updated binary. The viewer's 403 and
the missing or stale target's 404 now gave the same next step.

```text
opendustpan: units release-hold: request failed: check the namespace, unit ID and your access. For a deleted unit, verify --deleted-at against deleted inventory. Run opendustpan units release-hold --help
```

I ran the suggested command. It listed the personal token, the four
permissions and the source of the deletion time. Each refused preview
sent one GET and no POST. The confirmed live and deleted releases still
sent one POST each.

## Commands in the runner guide

I ran all five shell examples from the [runner guide](../../../docs/guides/runners.md)
in order on Linux. I used the SQLite server and personal token from the walk
above. I set its public URL to `https://dustpan.example.com` to mount the pool
routes. I created a pool named `build` for jobs and one named `scan` for sweeps.
For curl, I used `--connect-to` to send the example host to a loopback TLS
listener and trusted its test certificate. The CLI used the same server on
loopback through `DUSTPAN_SERVER`. I left the shell examples unchanged.

| Command | Result |
| --- | --- |
| List the pools, then list them again under Refusals | Both responses included `build` for jobs and `scan` for sweeps. |
| Read `build` | `podCheck` was `designed`. |
| Set `podCheck` on `build` | The response showed `strict`. |
| Release the hold on `acme/ws-1` | The CLI showed `job-lost` and `lease-ended`. After `yes`, it sent one POST. Another GET returned `"changeHolds":[]`. |

The hold came from the test fixture. This run did not start or kill an apply.
