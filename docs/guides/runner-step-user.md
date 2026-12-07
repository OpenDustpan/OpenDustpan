# Run the steps of a phase as a separate user

By default, the steps of a phase run as the user of the launcher. A launcher
that has a step user runs each step as that user, with its own group. A step
then cannot read or change the files of the launcher, and it cannot signal the
launcher.

The coordinator of a sandbox sets the step user. The Firecracker and the gVisor
coordinators can set it. The Kubernetes coordinator and the `process` sandbox
set no step user.

## Set the step user

The launcher reads the step user from two flags of `run`:

```text
dustpan-launcher run --server https://dustpan.example.com --handoff stdin \
  --step-uid 3000 --step-gid 3000
```

Each flag takes decimal digits with no sign and no leading zero, at most
4294967294. Give both flags or none.

The launcher ends before the first step, with exit code 64 (`ExitUsage`), when:

- the user is 0 or the group is 0,
- the user is the user of the launcher, or the group is the group of the
  launcher,
- only one of the two flags is set.

## What the launcher needs

The launcher must start with exactly two capabilities, `CAP_SETUID` and
`CAP_SETGID`. The ambient set must be empty, and `no_new_privs` must be set.
The launcher ends with exit code 67 (`ExitSandbox`) before the session
exchange when the sets are different. The message names the set and the bit.

A launcher with no step user must have no capability at all. It drops its
permitted, effective and ambient sets at its start, and it checks them again.
The launcher binary must be built with `CGO_ENABLED=0`, because the drop of the
capabilities of every thread needs it.

The step user must be able to search and write the work directory. The memory
volume directory (`--secrets-dir`) must have mode 0711, and the launcher user
or user 0 must own it. The directory name has at most 55 bytes, so that the path
of the helper socket fits the 107 bytes of `sun_path`. A longer name ends the
launcher with exit code 64.

## What the launcher does

The launcher cannot create, remove or signal anything that the step user owns,
because it has no capability for it. It starts a short-lived child of itself,
`dustpan-step-child`, for each such action. The child runs as the step user with
an empty environment, does one action and ends. It ends after five seconds at
most, and the launcher waits six seconds.

| Action | What the child does |
| --- | --- |
| Make a directory | Makes the checkout, the home, the temporary directory and the directory of each step with mode 0700. It refuses a directory that exists. |
| Remove | Removes the directory of a step with what it holds. |
| Read | Checks the working directory `dir` of a step in the checkout. |
| Write | Writes one credential file, at most 64 KiB, with mode 0600. It never replaces a file and never follows a link. |
| Bind | Binds the helper socket with mode 0600 and gives it to the launcher. |
| Signal | Sends `SIGINT` or `SIGKILL` to the process group of a step. |

The steps of one phase share the step user. The mode 0700 of the directory of a
step does not separate two steps of one phase. A process that an earlier step
leaves running can read the directory of a later step.

## Read what ran

The step end holds `runAs`, the user and the group of the step. The job API
shows it on each step as `runAs`. The value is `null` for a step that has no
record of it.

The server writes one audit entry, `runner.phase.step-user`, for each phase that
has a step user. It holds the user and the group. A step user that the server
refuses writes `runner.session.refused` with one fixed reason, for example
`step-user-range`. The proxy exchange refuses each step user with the reason
`step-user-proxy`.
