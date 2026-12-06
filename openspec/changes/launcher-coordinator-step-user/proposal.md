---
version: 1
---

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
5. **Docs.** The guide `docs/guides/runner-step-user.md` gets a section on the coordinator setting.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Step user set on a Kubernetes or a `process` runner. | The coordinator does not join and logs `a step user is for the isolation firecracker or gvisor only, not <isolation>.` | `opendustpan runner pools list --namespace <ns>` |
| Step user with UID 0, GID 0, or only one of the two. | The coordinator does not join and logs `the step user must have a user and a group, and neither can be 0.` | `id <user>` in the image |
| The command line and the spec of a claim name different step users. | No sandbox starts. The job log gets the blocked line with the reason `start-failed`. | `curl` of the job, in the guide |
| The sandbox gives the launcher no `CAP_SETUID` or `CAP_SETGID`. | The launcher ends with `ExitSandbox` (`launcher-step-user`). | `grep Cap /proc/self/status` in the image |

## What Changes

- `runner.SandboxSpec` gets `StepUID` and `StepGID` (`uint32`). Both zero means no step user.
- NEW `runner.CheckStepUser(iso, uid, gid)`: none, or a pair of non-zero values on `firecracker` or `gvisor`. Else `ErrInvalid`.
- `launcher.Command` writes `--step-uid` and `--step-gid` from `Args.StepUser` when it is not zero.
- NEW `launcher.CheckSandboxSpec(iso, spec)`: parses `spec.Args` with `launcher.Parse` and compares the step user with `StepUID` and `StepGID`. It also calls `runner.CheckStepUser`.
- `runnerproxysvc.Coordinator.startSandbox` calls `launcher.CheckSandboxSpec` before `Sandbox.Start`.
- A section of the guide `docs/guides/runner-step-user.md` and an e2e step.

Not in this change: the settings, the flags and the sandbox adapters of the `dustpan-runner` binary (Q1). The capabilities that a sandbox adapter gives the launcher (Q2). No new exit code: the launcher keeps `ExitUsage` and `ExitSandbox`.

## Depends on

- `launcher-step-user` (`Args.StepUser`, the flags and their parse).

## Usability

- The coordinator logs its effective step user at its start, also "none". No default is hidden.
- A wrong setting stops the coordinator before it joins, so no claim fails late.

## ADR check

Quotes are from `docs/adr/` on main at cdaf189a4. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by ADR 199, 330, 414. Current rule: "this ADR, with ADR 199, 330, 414". Decision 3 (not owner-tagged): "A flag that is unknown, twice or without a value ends the launcher with the exit code 64. No flag carries a credential." `launcher-step-user` extends it with `--step-uid` and `--step-gid` (lead, 2026-12-06). This change only writes them. Decision 11 (not owner-tagged): "each step runs as a user ID other than the user of the launcher (`launcher.StepUser`): in a Firecracker microVM, in a gVisor container, and in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`." This change implements the coordinator side. No conflict.

**ADR 136: The Kubernetes coordinator.** Changed by ADR 139, 305. Decision 2 (not owner-tagged): "all capabilities dropped". `CheckStepUser` refuses a step user for `kubernetes` (`launcher-step-user` Q2). No conflict.

**ADR 137: The machine coordinator.** Changed by ADR 139 (decision 4), ADR 330 (decision 6). Current rule: "this ADR, with ADR 139, 330". Decision 1 (owner): "It joins one pool with one isolation kind". So one check at the start covers each claim. Decision 2 (owner): "`process`: ... It has no kernel boundary. It is for tests". No step user there (`launcher-step-user` Q6). Decision 7 (not owner-tagged): "from the settings of the coordinator". The step user is such a setting. No conflict.

**ADR 282: Runners and remote runs.** Changed by ADR 304 (decision 5), ADR 343 (decision 4). Decision 4 (owner): "The `dustpan-runner` binary, with its coordinators, `client-go` and go-containerregistry, lives in its own repository, `OpenDustpan/dustpan-runner`." ADR 343 decision 6 (owner): "The runner lives in its own repository, as ADR 282 decision 4 says." So this change holds only the shared ports and checks in this repository (Q1). No conflict.

**ADR 250: Defense in depth** (owner). Current rule: "this ADR, with ADR 382, 396". Decision 3: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." Each check fails closed. The record of a coordinator refusal is Q3.

rg used: `rg -l -i 'step user|StepUser|CAP_SETUID' docs/adr` gives 0134 and 0414. `rg -l 'dustpan-runner' docs/adr` gives 0133, 0136, 0139, 0282 and 0343. `rg -l -i 'step user|step-uid|CAP_SETUID' docs/rfc` gives no output.

## Open questions

Open questions: 3. Each one is for the lead.

- **Q1. Where the coordinator code lands.** ADR 282 decision 4 (owner) puts the coordinators in `OpenDustpan/dustpan-runner`. Recommendation: this change holds the ports, the checks, `runnerproxysvc` and the e2e step in this repository. A follow-up in `dustpan-runner` adds the setting `--step-user <uid>:<gid>` and fills `SandboxSpec`.
- **Q2. Capabilities of the launcher in a gVisor sandbox (security semantics).** Recommendation: only with a step user, the gVisor adapter starts the launcher as UID 0 with only `CAP_SETUID` and `CAP_SETGID` in the bounding, permitted and effective sets, and no ambient set. Without a step user, it gives no capability. The `launcher-step-user` e2e step uses the same set.
- **Q3. The record of a coordinator refusal (security semantics).** A refusal in `startSandbox` happens before the job session, so the server writes no audit entry. Recommendation: the blocked line with reason `start-failed` in the job log is the record, and the claim fails with `ErrClaimFailed`.

Considered and answered:

- Does the runner send its step user to the server at join? No. The session request of each phase carries `stepUser`, and the server audits it (`launcher-step-user` Q7).
- Is a struct-field preflight needed for `SandboxSpec`? No. Two literals in one file.
