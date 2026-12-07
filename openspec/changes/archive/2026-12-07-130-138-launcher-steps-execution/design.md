## Context

The launcher starts untrusted step commands on runner hosts and streams output under a claim. A shell would add parsing and injection faults.

## Decisions

1. **Check command before start.** Parse and check the step argument list in the launcher before start, with one constructor for a checked command. The constructor checks 1 to 256 arguments, 131072 bytes total, no NUL byte, and program as bare name or clean absolute path. A bare name such as sh passes the program check; shell text inside one argument stays one argument because no shell runs.
2. **Durable local step state for resume.** Keep one local step state file per step with state starting, running, done plus exit code and next log sequence number. After each chunk that the server acknowledged, the launcher writes the file again with `NextLogSeq`, the count of chunks sent and the running SHA-256 of the output sent so far. After a restart during a running step the launcher reads the file, kills no orphan twice, never starts the same step twice, continues the log at `NextLogSeq`, and gives the stored count and hash in its report, not 0 and an empty hash. A step that is done is reported once with its stored exit code.
3. **Launcher refusals before the server are log-only.** The audit rule is for a refusal that reaches the server. The launcher's own startup refusals happen before any store or API exists: a relative `--work-dir`, `/` as the work directory, a work directory that is missing or cannot be opened, and a failure to make the `steps` directory. Each one writes one log line that names the value and the flag, then returns launcher.ExitSandbox with a nonzero code, and no step runs. A local state file I/O failure follows the same rule: a failed read or store of the next log sequence, or a failed save of the step state after the exit report. The launcher fails closed: it stops the step, sends no chunk with an unconfirmed sequence, and writes one log line. The server audits what it refuses. The launcher has no local audit sink. Each branch has its own test that fails when its guard is removed.
4. **The validate command is a local check of a server rule, not a feature with no REST API.** A client sets custom steps through the unit settings route (`PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit}/settings`). The job start route refuses a `steps` field with `request.body-invalid`. The settings write runs `job.ValidateSteps`, and a step list that breaks a rule is refused with 400 `unit-settings.invalid` before the store changes. `Executor.Phases` runs `job.ValidateSteps` again when a job is made, and refuses with `job.ErrInvalid` (400 `job.invalid`). The bounds are the same as in the launcher constructor: 1 to 256 arguments (`MaxArgs`), 131072 bytes in total (`MaxArgsBytes`), no NUL byte, and a program that is a bare name or a clean absolute path. The API reaches the feature through those refusals. `opendustpan job steps validate` only runs the same rules on a file before the call, with no server call, so the person sees the bound before the write. The command is a local check of the same rule that the server applies. It is not a separate feature, so it needs no REST route of its own: every client gets the same check from the API, through the settings route and the refusal of a `steps` field by the start route. The command and the server use the same functions. The NEW exported functions of the existing file pkg/job/step.go are `job.ValidateStepName(name string) error`, `job.ValidateStepArgs(args []string) error` (the existing `validateArgs`, exported) and `job.ValidateStepSet(steps []Step) error` (the rules across steps: 1 to `MaxSteps` steps, a unique name for each step, and `MaxArgsBytes` in total). `job.ValidateSteps` calls these three, so the texts do not change. The validate file holds `name` and `args` only. The settings body also holds `role` and `phase`; the command does not check them, and the guide says so. A step file that the command accepts is a file whose name and arguments the server accepts, and the command prints the same refusal text: `step <index> "<name>": <text of the function>`. `launcherrun.CheckStepArgs` (NEW in this change, in the launcher) stays in the launcher as a defense-in-depth layer at run time, with a comment that names the other layers (the settings write and the job intake) that it does not rely on. The server never relies on the command. Server tests that show the same bound and the same refusal: `TestValidateSteps` has the rows `too many arguments`, `arguments too large`, `NUL in argument` and `relative program path`, each refused with `job.ErrInvalid`; `TestExecutorPhases` has the rows `a shell in the program` and `no steps`; `TestPutRefusesHostileValues` shows that the settings route answers 400 `unit-settings.invalid` for a step list that the rules refuse. The NEW launcher test `TestLauncherRefusesShellArgs` shows the same bound at the launcher. Each guard has its own test, so a person who removes one sees one test fail.

## Structure

Unexported type checkedCommand with constructor CheckCommand that checks bounds and program form; only the constructor makes a value.

Files of the change (each is named in a task):

- pkg/launcher/run/step.go (existing): CheckCommand, StartStep, streaming and ReportExit.
- pkg/launcher/run/stepstate.go (NEW): the durable local step state store of decision 2. One file per step holds state starting, running or done, the exit code and the next log sequence number. Only this file reads or writes the state files, through the `os.Root` of the `steps` directory, and it refuses a step name for which `job.ValidStepName` returns false before it uses the name as a file name (NEW sentinel `ErrStepID`).
- pkg/launcher/run/run.go (existing): the NEW `steps` field of the launcher and the NEW Config.StepState field that gives the store its root. Run opens the store before the first step.
- cmd/dustpan-launcher/main.go (existing): the one `run.Config` literal of the launcher binary, in runMode. It sets the two NEW fields StepState and Audit; exhaustruct fails on a literal that leaves a field out. How cmd/dustpan-launcher/main.go builds each field is in "How cmd/dustpan-launcher/main.go builds StepState and Audit".
- pkg/launcher/run/guards_internal_test.go (NEW, package run): TestCloseOfAStoreWithNoDirectoryFails, TestWaitRefusesAProcessThatDidNotStart, TestOwnsGroupRefusesAnEmptyStoredIdentity and TestProcessIDGuardsRefuseTheIDZero. It is an internal test because it reaches unexported guards that no black-box test can reach.
- pkg/launcher/run/logs_internal_test.go (NEW, package run): TestLogSinkRefusesAChunkAboveTheCapOfTheStep and TestAuthorizeClaimAtUseDenies. It is an internal test because it reaches the unexported log sink and the unexported claim check that no black-box test can reach.
- pkg/launcher/run/stepstate_test.go (NEW): TestStepStateRefusesHostileStepID. pkg/launcher/run/stepstate_internal_test.go (NEW): TestStepStateRootRefusesEscape.
- cmd/dustpan-launcher/stepstate_test.go (NEW): TestNewStepStateFailsClosed and TestLogAuditWritesTheRefusal, the tests of the two builders in cmd/dustpan-launcher/main.go.
- pkg/launcher/run/helpers_test.go (existing): the one other `run.Config` literal, in the function config of the run tests. It sets StepState to a directory under t.TempDir() and Audit to the logger of the test, so that the NEW fields have a value there too. No other file builds a `run.Config`: a search of the Go files finds these two literals only.
- cmd/opendustpan/job_steps_validate.go (NEW): the command `opendustpan job steps validate`. It calls `job.ValidateStepName`, `job.ValidateStepArgs` for each step, and `job.ValidateStepSet` for the rules across steps. It does not call `job.ValidStepName` or `launcherrun.CheckStepArgs` (NEW).
- pkg/job/step.go (existing): the NEW exported `ValidateStepName`, `ValidateStepArgs` and `ValidateStepSet`; `ValidateSteps` calls them.
- pkg/job/step_test.go (existing): the NEW tests of the three functions.
- cmd/opendustpan/job_steps_validate_test.go (NEW): `TestJobStepsValidateMatchesServerRules`, the one table of hostile step files that runs the command and `job.ValidateSteps`.
- (read only) `pkg/unitsettings/validate.go`: its `validateSteps` calls `job.ValidateSteps` for the settings write, the rule that the table of the test compares.
- (read only) `internal/api/settings/body.go`: the settings body, which has `role` and `phase` next to `name` and `args`.
- pkg/launcher/run/step.go (existing): `CheckStepArgs` (NEW) keeps its code and gets the defense-in-depth comment.
- cmd/opendustpan/commands.go (existing): one row for the command in commandTable.
- cmd/opendustpan/main.go (existing): the one place that may exit; it maps the step-invalid refusal of the command to exit code 2.
- internal/cli/client/client.go (existing): the usage text gets the line `opendustpan job steps validate <file>` in the Operate group, after `opendustpan store check`, because TestUsageNamesEveryCommand and TestUsageGroupsByIntent require every command row in the usage.
- cmd/opendustpan/help_test.go (existing): the Operate group of TestUsageGroupsByIntent lists `job steps validate` after `store check`.
- internal/cli/reference.go (existing): one row for the command in the client flags table; docs/reference/configuration.md (existing) is regenerated from it.
- internal/errcode/catalog_launcher.go (NEW): the code launcher.step-invalid and its launcherSpecs.
- internal/errcode/catalog.go (existing): the line `launcherSpecs,` in the list of specs, in name order.
- internal/errcode/testdata/catalog/launcher.txt (NEW): the line of launcher.step-invalid.

## How cmd/dustpan-launcher/main.go builds StepState and Audit

Both fields are built in runMode before the call of run.Run. No new flag, no new sink and no new mechanism: the launcher uses its work directory flag and its logger. The types are those of Config in pkg/launcher/run/run.go: StepState is `*run.StepStore`, made by `run.NewStepState(root *os.Root)`; Audit is the interface `run.StepAudit`, which has one method, `RecordStepRefusal(ctx context.Context, claim, step, reason string) error`.

- StepState: the directory `steps` inside args.WorkDir, which is the value of the existing `--work-dir` flag (the default is in docs/reference/launcher.md). run.Run refuses a Config with a nil StepState or Audit. The work directory survives a restart of the launcher in the same claim, so the store finds its files again (decision 2). The work directory must exist before the launcher starts, and the launcher never creates it: a directory that does not exist returns an error, the launcher logs an error that names the directory and the flag `--work-dir`, and it returns `launcher.ExitSandbox` and runs no step. the function newStepState in cmd/dustpan-launcher/main.go contains the path with `os.Root`, so that the value of `--work-dir` never reaches a path function as a joined string. It opens the work directory with `os.OpenRoot(workDir)` (never `/`), makes the directory `steps` with `Root.Mkdir("steps", launcher.ModeDir)` (an existing directory is not an error; any other error returns launcher.ExitSandbox), opens it as its own root with `Root.OpenRoot("steps")`, closes the work root, and only then calls run.NewStepState on the `steps` root. The step store reads, writes and removes every state file through that root and never builds a path from `workDir`. The state file name is the step name. Before the store uses a step name as a file name, it calls the existing `job.ValidStepName` (1 to 63 characters, lowercase letters, digits and `-`, a letter or a digit at each end), the one rule for a step name that the server intake and the launcher session client use too. It refuses any name for which that function returns false, such as `../x`, `a/b`, an absolute path, an empty name, `Foo` or `foo_bar`, with the NEW sentinel `ErrStepID`. The store has no second rule: a wider set would accept names that no server issues, and a name with upper case letters could collide on a case-insensitive file system. The allowlist check is a defense-in-depth layer: the `os.Root` contains the path too, and the check stays so that a new caller cannot skip it (a comment on the check says so). The root contains the path even when the ID check is bypassed. If cmd/dustpan-launcher/main.go cannot make the directory, it logs "prepare the step state directory" with the error and returns launcher.ExitSandbox; run.Run is not called and no step runs. No flag is new, so internal/cli/reference.go and docs/reference/configuration.md do not change for this field.
- Audit: a small type in cmd/dustpan-launcher/main.go (unexported, for example `logAudit`) that holds the launcher logger and implements run.StepAudit. Its RecordStepRefusal writes one record with the claim, the step and the reason to that logger. The logger is the one that runMode already receives as `log` and already sets as Config.Logger (text on stderr, through the logguard handler that escapes hidden runes). The launcher has no other sink and links no audit store, so the refusal records of the launcher go to the same sink as its other messages, and the server writes its own audit entry for each call that reaches it. cmd/dustpan-launcher/main.go does not make a second logger and does not import the audit store package. The type needs no new file.
- Fail closed: cmd/dustpan-launcher/main.go passes a StepState that it made and a non-nil Audit, or it returns an exit code before the call. It never passes nil for either field, because run.Run refuses a Config with a nil StepState or Audit (checkConfig, TestRunRefusesAConfigWithNoStepStateOrAudit), and the launcher must not run steps in either case without the choice being visible in cmd/dustpan-launcher/main.go. The store itself still refuses a step when Load fails with an error other than os.ErrNotExist (pkg/launcher/run/step.go); that check stays on its own, and cmd/dustpan-launcher/main.go does not rely on it.

## Risks

- Shell injection through step text.
- Lost exit code after launcher restart.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | Allowlist check of program and arguments at intake. | Send a step with zero args and see a refusal. |
| contain step process | Start with argument list and no shell. | Send semicolon text as one argument and see one argument with no shell run. |
| authorize at point of use | Check that the handoff token owns the claim at open, stream and exit. | Use a token from another claim and see denial with claim-lost and status 409. |
| fail closed | Deny on unknown program form or check error and write an audit entry with claim and step. | Send a program that is neither bare nor clean absolute path and see denial plus audit entry. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant L as launcher NEW
participant S as server /runner/v1
L->>S: open job session with handoff token
S-->>L: assignment with steps
L->>L: StartStep with no shell
L->>S: stream log chunks in order
L->>S: ReportExit once under claim
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/launcher]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| log streaming lag | 2 | s | per launcher step |
| step start overhead | 500 | ms | per step start |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph untrusted[Untrusted: assignment and steps]
A[server sends assignment]
end
subgraph runner[Runner host boundary]
B[launcher checks step]
C[launcher starts process]
end
B-->C
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Runner host boundary | E | Evil step text runs a shell command on the runner host. | boundary check | Allowlist check: 1 to 256 args, 131072 bytes max, no NUL, bare name or clean absolute path. | Send a step with zero args and expect refusal with launcher.step-invalid. |
| Runner host boundary | E | Evil step text runs a shell command on the runner host. | encode or contain | Start with argument list and no shell; bare name sh is allowed and `a; rm` stays one argument. | Send semicolon text as one argument and see one argument with no shell run. |
| Runner host boundary | E | Evil step text runs a shell command on the runner host. | limit | Cap each chunk at 65536 bytes and each step at 100 chunks per second. | Write 65537 bytes of step output at once and see two chunks, the first of 65536 bytes. The server refusal of a larger chunk is in the change runner-session-report-limits. |
| Runner host boundary | E | Evil step text runs a shell command on the runner host. | authorize at point of use | Check handoff token owns the claim at open, stream, and exit. | Use a token from another claim and see denial with claim-lost and status 409. |
| Runner host boundary | E | Evil step text runs a shell command on the runner host. | fail closed | Deny on unknown program form or check error and write audit entry with claim and step. | Send a program that is neither bare nor clean absolute path and see denial plus audit entry. |

## Contracts

**launcher step**

- Invariant: A step starts with no shell.
- Invariant: A step has one argument list checked at intake.
- Invariant: A step has one exit report under one claim.
- `StartStep`: pre: Assignment holds a checked step.; Handoff token owns the claim.. Post: Step process runs with the checked argument list.; Step output streams in ordered chunks..
- `ReportExit`: pre: Step process ended.; Handoff token owns the claim.. Post: Step has one exit code.; Resume reads the same exit code with no second start..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Run step | Launcher host stops before exit report. | Launcher reads the local step state file, ends any orphan step process, and reports the stored exit once without a second start. | Step ends with one exit code. |
| Stream output | Log stream breaks mid-step. | Launcher resumes stream from stored next sequence number. | Log holds ordered chunks with no gap. |
