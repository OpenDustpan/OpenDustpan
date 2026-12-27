# End the processes that a step leaves

A step can start a process and leave it running. The process can call
`setsid()` or `setpgid()`, and then it is not in the process group of the step.
The launcher ends the process group of each step. It also sweeps the processes
that left the group, so that no process of one step runs into the next step or
after the job.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

The sweep runs after each step, also after a timeout or a cancel. It runs
after the end of the process group and before the launcher waits for the output
of the step.

## The three modes

The launcher selects one cleanup mode when it starts. It writes the mode to its
own log, to the log of each step, and to the step end. The mode does not change
during the run.

| Mode | When the launcher selects it | What the sweep does |
| --- | --- | --- |
| `pid1` | The process ID of the launcher is 1. This is the usual case in a container. | Sends `SIGKILL` to every other process of the PID namespace. Then it reaps each zombie child, records it, and scans `/proc` again. |
| `subreaper` | The process ID is not 1, on Linux. This is the case under a container init, on a host, and in a pod with a shared process namespace. | Sets the child subreaper flag at its start. Each process that a step leaves becomes a child of the launcher. The sweep ends each child, reaps it, records it, and scans `/proc` again. |
| `process-group` | The platform has no child subreaper flag, for example macOS. | Ends only the process group. A process that leaves the group can stay. The mode `run` stops on such a platform before the first step, so this mode is a record only. |

The log of the launcher and of each step shows the mode:

```text
dustpan-launcher: cleanup mode pid1: the launcher ends every process of its namespace after each step.
dustpan-launcher: cleanup mode subreaper: a process of a step can stay after a crash of the launcher.
dustpan-launcher: cleanup mode process-group: a process that leaves the process group of the step can stay.
```

For each process that the sweep ends, the log of the step has one line with the
process ID and the `comm` name. The name has at most 15 bytes. The launcher
escapes each control character. The launcher never reads the environment or the
command line of a process.

```text
dustpan-launcher: the process sweep ended process 4217 (sleep).
```

## The proof

A sweep ends when a new scan of `/proc` lists no process of the step. The
return value of a kill is not proof. The scan is the proof.

Before each scan, the launcher checks that the scan can see every process. It
fails the sweep with the reason `proc` when:

- `/proc/self` is not the launcher,
- the `proc` mount has `hidepid` other than `0` or `off`, or has `subset=pid`,
- the mount information cannot be read,
- the scan gets `EACCES` for a process.

A process that ends during the scan does not count. Run this command in the
container of the launcher to see the mount:

```sh
grep proc /proc/self/mountinfo
```

## The bound

One sweep repeats at most 64 rounds and at most 5 seconds. At the bound, the
sweep fails closed. A sweep also fails when the same processes stay for 4
seconds, for example a process of another user that the launcher cannot end. On
a busy host, a killed process can need some time to end, and the sweep waits for it.

## The sweep helper

When the steps run as a separate step user, the launcher has no `CAP_KILL`, so
it cannot end a process of that user. In each round, after its own kill, the
launcher starts itself under the name `dustpan-sweep-helper` as the step user.
The helper has one argument, `pid1` or `subreaper`, and no other list.

- The helper starts from `/proc/self/exe` with an empty environment, its own
  session and `SIGKILL` when the launcher ends. It never starts from a file that
  a step can write.
- Before any signal, the helper sets `no_new_privs`, sets the process not
  dumpable, and refuses an environment or a session that is not its own.
- In mode `pid1`, the helper calls `kill(-1)` only when its parent is process 1.
  In mode `subreaper`, it refuses a parent that is process 1, signals each child
  of the launcher through a pidfd, skips itself, and stops when its parent
  changes.
- The helper reads only `/proc`.
- The launcher waits for the helper at most for the rest of the bound of the
  sweep. It cannot signal the helper. A helper that does not end in time fails
  the sweep with the reason `helper`. The goroutine of the wait can stay until
  the helper ends. In mode `pid1`, the launcher ends then. In mode `subreaper`,
  `SIGKILL` on the end of the launcher ends the helper.
- The group kill of a step of a separate step user goes through the step child,
  not through the sweep helper. Each wait for the step child, and the wait for
  the step command after the kill, stops at 5 seconds. Then the step fails with
  the reason `helper`.

The new scan, not the exit code of the helper, proves the result.

## When a sweep fails

The launcher writes a record, finishes the phase as failed, and starts no next
step. It ends with exit code 0, because the server has the outcome. In mode
`pid1`, the end of the launcher ends every process of the container.

| Reason | Message of the phase | Cause |
| --- | --- | --- |
| `survivor` | `step <name>: the process sweep left <n> processes` | A process stays that the launcher cannot end. |
| `cap-rounds` | `step <name>: the process sweep stopped at its cap of 64 rounds` | A step forks without a stop. |
| `cap-time` | `step <name>: the process sweep stopped at its cap of 5 seconds after <n> rounds` | The processes did not end in time. |
| `proc` | `the process sweep cannot see every process of the step: <check>.` | See "The proof". |
| `helper` | `the sweep helper did not end the processes of the step user: <error>.` | A sweep helper, or a step child, did not end in its bound of 5 seconds, ended with an error, or ended by a signal. See "The sweep helper". |
| `subreaper` | `the launcher could not set the child subreaper flag: <error>.` | On Linux, the launcher is not process 1 and the `prctl` call fails, for example under a `seccomp` profile. The launcher refuses the first step. |

On Linux, a failed subreaper call has no fallback mode. The launcher fails the
phase.

The launcher waits for the end of each step on a pidfd. On a kernel older than
5.3, or under a `seccomp` filter that refuses `pidfd_open`, the launcher cannot
wait. Each step then ends at once: the launcher kills its process group and
reports the reason `the launcher lost the process of the step`. This fails
closed. Run the launcher on a newer kernel, or allow `pidfd_open` in the filter.

Read the mode of a step in the job. The response that starts the job holds the
job ID. The list `GET /namespaces/{namespace}/jobs` also shows it. The field
`cleanupMode` of each step record shows the mode of the step:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
```

The audit entry `runner.step.sweep-failed` holds the reason, the job and the
step:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- \
  "$SERVER/api/audit/entries?organization=acme&pageSize=50"
```

## What can stay

- In mode `subreaper`, a crash of the launcher can leave processes on the host.
  The launcher no longer runs, so it cannot say which. Run the launcher in a container
  for full cleanup.
- Mode `subreaper` reaches only the processes below the launcher in the process
  tree. A process that `docker exec` or `kubectl exec` starts in the container is
  not below the launcher.
- While a step runs, the launcher reaps no orphan. Each zombie keeps its
  process ID until the next reap, and it counts against the process limit of the
  pod or the host.
- A step cannot keep a process for the next step. A tool that starts a daemon on
  purpose, for example a credential agent, loses it at the end of the step.

## The mode of the launcher binary

The command `dustpan-launcher copy --dest <directory>` writes the binary with
mode 0711. The owner reads, writes and runs it. Every other user can only run it.
