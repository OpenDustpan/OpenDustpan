---
version: 4
---

Issue: #4846.

## Why

**Persona: runner operator.** A runner operator runs jobs on a machine runner in a Firecracker microVM or a gVisor container. The operator wants each step to run as a step user, not as the launcher user.

The change `launcher-step-user` (PR #4817, not on main yet) adds the flags `--step-uid` and `--step-gid` of `dustpan-launcher run`. Its task 4.1 gives the coordinator part to this change. Evidence (main at cdaf189a4):

- `git grep -n -E 'step-uid|step-gid|StepUID|StepGID' origin/main -- '*.go'` gives no output. No coordinator sets the flags.
- (read only) `pkg/runner/coordinator.go:401-445`: `runner.Sandbox`, `SandboxSpec` and `SandboxHandle` are ports. `SandboxSpec` has no field for a step user. `git grep -n 'SandboxSpec{' origin/main -- '*.go'` gives only `internal/runnerproxysvc/coordinator_test.go:162` and `:278`. No sandbox adapter is on main.
- (read only) `pkg/launcher/launcher.go:120` `Command` builds the command line of `run` for a coordinator. It writes no step user. `git grep -n 'launcher.Command(' origin/main -- '*.go'` gives only `pkg/launcher/launcher_test.go:141`.
- (read only) `internal/runnerproxysvc/coordinator.go:221` `startSandbox` calls `Sandbox.Start` with the spec. It checks nothing about the user of the steps.

The user path:

1. **Coordinator settings.** The operator sets the step user of the machine runner, for example `3000:3000`. The setting lives in the coordinator, not in the server (`launcher-step-user` Q1). The coordinator logs the effective value at its start.
2. **Each claim.** The coordinator puts the step user in `SandboxSpec` and in the command line of the launcher. It checks both again before it starts the sandbox.
3. **The launcher.** The launcher checks the step user, as `launcher-step-user` says, and logs `steps run as the step user 3000:3000.`
4. **API.** The job API shows `runAs` on each step (`launcher-step-user`).
5. **Docs.** The NEW guide `docs/guides/runner-step-user.md` of the change launcher-step-user gets a section on the coordinator setting.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Step user set on a Kubernetes or a `process` runner. | The coordinator does not join and logs `a step user is for the isolation firecracker or gvisor only, not <isolation>.` | `opendustpan runner pools list --namespace <ns>` |
| Step user with UID 0, GID 0, or only one of the two. | The coordinator does not join and logs `the step user must have a user and a group, and neither can be 0.` | `id <user>` in the image |
| Step user with a UID or a GID above 4294967294. | The coordinator does not join and logs `the step user must have a user and a group of at most 4294967294.` | `id <user>` in the image |
| The command line and the spec of a claim name different step users. | No sandbox starts. The job log gets the blocked line with the reason `start-failed`. The audit log gets one entry with the reason `step-user-refused`. | `curl` of the job, in the guide |
| The sandbox gives the launcher a capability set other than the rule of `launcher-step-user` allows. | The launcher ends with `ExitSandbox` and names the missing or extra capability, for example `capability CAP_SETUID is missing from the effective set.` | `grep -E '^(Cap|NoNewPrivs)' /proc/self/status` in the image |
| The launcher cannot read its capability sets, or `NoNewPrivs` is not 1 (`launcher-step-user`). | The launcher ends with `ExitSandbox` and names the line of `/proc/self/status`. The coordinator releases the claim with the exit code 67. | `grep -E '^(Cap|NoNewPrivs)' /proc/self/status` in the image |
| The same job is refused 3 times. | The phase fails with the reason `the runner refused this phase 3 times.` | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |

## What Changes

- `runner.SandboxSpec` gets `StepUID` and `StepGID` (`uint32`). Both zero means no step user.
- NEW `runner.CheckStepUser(iso, uid, gid)`: none, or a pair of values from 1 to 4294967294 on `firecracker` or `gvisor`. Else `ErrInvalid`.
- `launcher.Command` writes `--step-uid` and `--step-gid` from `Args.StepUser` when it is not nil.
- NEW `launcher.CheckSandboxSpec(iso, spec)`: parses `spec.Args` with `launcher.Parse` and compares the step user with `StepUID` and `StepGID`. It also calls `runner.CheckStepUser`.
- `runnerproxysvc.Coordinator.Start` calls `runner.CheckStepUser` and `launcher.CheckSandboxSpec` first, after the check of `Log` and before `Opener.Open` and the job proxy. On a refusal, the coordinator releases the claim with the reason `step-user-refused` (Q3).
- When the launcher ends with an exit code of `launcher.DispositionRelease`, for example `ExitSandbox`, the coordinator releases the claim with the reason `launcher-exit` and that exit code. `ReleaseRequest` gets `exitCode`.
- The release handler of the runner API releases the claim first. Then it writes one audit entry with outcome denied, the reason, the exit code and the release result (Q3).
- If a release fails, the coordinator stops the renewal and logs the reason. The claim ends at the expiry of its lease (Q4).
- After 3 refusals of the same phase, the phase fails with a stated reason (Q5). `job.Phase` gets `Refusals`.
- A section of the NEW guide `docs/guides/runner-step-user.md` of the change launcher-step-user and an e2e step.

Not in this change:

- The capability rule of the launcher, `runner.CheckLauncherCapabilities`, the reader of `/proc/self/status` and the check in the mode `run`. `launcher-step-user` (PR #4817) defines them (Q2). This change only refers to them.
- The rule that each action as the step user runs in a child process. It is in `launcher-step-user` and `launcher-helper-socket` (lead, 2026-12-06).
- The settings, the flags and the sandbox adapters of the `dustpan-runner` binary (Q1, task 5.1).
- A new exit code. The launcher keeps `ExitUsage` and `ExitSandbox`.

## Depends on

- `launcher-step-user` (PR #4817): `Args.StepUser`, the flags and their parse, the capability rule with `runner.CheckLauncherCapabilities` and the reader of `/proc/self/status` (its task 3.3), and the kill path (its task 3.8). Its revision has no `fchown` and no `CAP_CHOWN`.
- Not a dependency: `launcher-helper-socket` (PR #4821). No task of this change needs it, and gate 0.2 does not name it. The merge order is #4817, then #4821, then this change.
- Each task after the gates is blocked by `launcher-step-user`, task 3.8 included (task 0.2).

## Usability

- The coordinator logs its effective step user at its start, also "none". No default is hidden.
- A wrong setting stops the coordinator before it joins, so no claim fails late.
- A refused job does not loop. The third refusal fails the phase with a stated reason.

## ADR check

Quotes are from `docs/adr/` on main at cdaf189a4. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by ADR 199, 330, 414. Current rule: "this ADR, with ADR 199, 330, 414". Decision 3 (not owner-tagged): "A flag that is unknown, twice or without a value ends the launcher with the exit code 64. No flag carries a credential." `launcher-step-user` extends it with `--step-uid` and `--step-gid` (lead, 2026-12-06). This change only writes them. Decision 11 (not owner-tagged): "each step runs as a user ID other than the user of the launcher (`launcher.StepUser`): in a Firecracker microVM, in a gVisor container, and in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`." This change implements the coordinator side. No conflict.

**ADR 136: The Kubernetes coordinator.** Changed by ADR 139, 305. Decision 2 (not owner-tagged): "all capabilities dropped". `CheckStepUser` refuses a step user for `kubernetes` (`launcher-step-user` Q2). No conflict.

**ADR 137: The machine coordinator.** Changed by ADR 139 (decision 4), ADR 330 (decision 6). Current rule: "this ADR, with ADR 139, 330". Decision 1 (owner): "It joins one pool with one isolation kind". So one check at the start covers each claim. Decision 2 (owner): "`process`: ... It has no kernel boundary. It is for tests". No step user there (`launcher-step-user` Q6). Decision 7 (not owner-tagged): "from the settings of the coordinator". The step user is such a setting. No conflict.

**ADR 282: Runners and remote runs.** Changed by ADR 304 (decision 5), ADR 343 (decision 4). Decision 4 (owner): "The `dustpan-runner` binary, with its coordinators, `client-go` and go-containerregistry, lives in its own repository, `OpenDustpan/dustpan-runner`." ADR 343 decision 6 (owner): "The runner lives in its own repository, as ADR 282 decision 4 says." So this change holds only the shared ports and checks in this repository (Q1). No conflict.

**ADR 250: Defense in depth** (owner). Current rule: "this ADR, with ADR 382, 396". Decision 3: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." Each check fails closed. A coordinator refusal gets a job log line and a server audit entry (Q3).

rg used: `rg -l -i 'step user|StepUser|CAP_SETUID' docs/adr` gives 0134 and 0414. `rg -l 'dustpan-runner' docs/adr` gives 0133, 0136, 0139, 0282 and 0343. `rg -l -i 'step user|step-uid|CAP_SETUID' docs/rfc` gives no output.

## Open questions

Open questions: none.

Answered:

- **Q1. Where the coordinator code lands.** Answer (lead, 2026-12-06): this change holds the ports, the checks, the `runnerproxysvc` call and the e2e step. Task 4.1 names the `dustpan-runner` follow-up: the flag `--step-user <uid>:<gid>`, a log line with the effective value, and the fill of `SandboxSpec`. A person with access to `dustpan-runner` files it.
- **Q2. Capabilities of the launcher (security semantics).** Answer (lead, 2026-12-06): `launcher-step-user` (PR #4817) holds the one rule, `runner.CheckLauncherCapabilities` and the reader of `/proc/self/status` (rev2 of #4817, lead, 2026-12-06). The rule, for the mode `run` only: with no step user, the launcher drops its permitted, effective and ambient sets to empty with `capset`. Then it reads them again, and requires all three empty and `NoNewPrivs` 1. With a step user, the permitted and effective sets hold exactly `CAP_SETUID` and `CAP_SETGID`, the ambient set is empty, and `NoNewPrivs` is 1. The bounding set is not checked in either case. With `no_new_privs` and an empty ambient set, `execve` cannot add a capability from it. Any other value ends the launcher with `ExitSandbox`. This change only refers to the rule. The rule that each action as the step user runs in a short-lived child is in `launcher-step-user` and `launcher-helper-socket` (PR #4821) (rev2, lead, 2026-12-06).
- **Q3. The record of a coordinator refusal (security semantics).** Answer (lead, 2026-12-06): the blocked line with reason `start-failed` in the job log, and the claim fails with `ErrClaimFailed`. The coordinator releases the claim with the reason `step-user-refused`. After a launcher exit of `launcher.DispositionRelease`, it releases with the reason `launcher-exit` and the exit code. The server releases the claim first. Then it writes one audit entry with outcome denied, the reason, the exit code and the release result. Outcome denied is the same as `runner.EventHandoffRefused` and `openspec/project.md` (rev2, lead, 2026-12-06).
- **Q4. A release that fails (rev2, lead, 2026-12-06).** The coordinator stops the renewal of the claim. The claim ends at the expiry of its lease, and the next poll takes the operation over. The record is the durable counter `durable.Operation.Expiries` and one coordinator log line with the reason. A claim does not end after `runner.MaxSessionWait`: no session opened.
- **Q5. A loop of refusals (rev2, lead, 2026-12-06).** After 3 refusals of the same phase, the phase fails with the reason `the runner refused this phase 3 times.` A refusal is a release with `step-user-refused` or `launcher-exit`.
- **Q6. The largest step user (rev2 of #4817, lead, 2026-12-06).** 4294967294. `CheckStepUser` refuses 4294967295, as `launcher.Parse` does.

Considered and answered:

- Does the runner send its step user to the server at join? No. The session request of each phase carries `stepUser`, and the server audits it (`launcher-step-user` Q7).
- Is a struct-field preflight needed for `SandboxSpec`? No. Two literals in one file.
- Is a struct-field preflight needed for `job.Phase.Refusals`? Yes. `git grep -l -E 'job\.Phase\{' origin/main -- '*.go' | wc -l` gives 32 at f51f8c472. Task 0.4 lands it first.
- Why the release path for the audit entry? `PathClaimRelease` exists for "a claim whose launcher never opened a session" (`pkg/runner/protocol/protocol.go:45`). Today its handler `releaseClaim` writes only a log line.
