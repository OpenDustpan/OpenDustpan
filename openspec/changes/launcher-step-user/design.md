## Context

ADR 134 decision 11 says that a step runs as a separate step user where the place allows it. On main, `launcher.StepUser` exists but no production code uses it. The step command has no `Credential`. This change applies the rule to the start of each step, to the directories of the step user and to the signals of a step. The lead answered the open questions and the review items on 2026-12-06. Each decision below names its answer.

## Decisions

1. **One checked value.** The launcher checks the step user once, at its start, before the session exchange. `main.go` reads the flags before `readHandoff`, and `run.Run` checks the step user before `prepareDirs` and the session exchange (note 1). The result is an unexported `stepIdentity`. Only `newStepIdentity` makes one. The phase run holds a `stepIdentity`, not a `launcher.StepUser`.
2. **The source (Q1).** The flags `--step-uid <n>` and `--step-gid <n>` of `run` give the step user (lead, 2026-12-06). The coordinator sets them. `launcher.Parse` puts them in `Args.StepUser`, of type `*launcher.StepUser`, nil with no flags. The grammar is decimal digits with no leading zero, at most 4294967294 (notes 9, B7, lead, 2026-12-06). This extends ADR 134 decision 3. Only the Firecracker and gVisor coordinators set them (Q2). The Kubernetes coordinator and the `process` sandbox set no step user (Q2, Q6). The NEW follow-up change `launcher-coordinator-step-user` adds the coordinator code (lead, 2026-12-06).
   - The contract type is `runner.StepUser`, in the NEW file `pkg/runner/stepuser.go`, with the fields `UID` and `GID` of type `uint32` (R2 note 3, lead, 2026-12-06). `runner.Session` and the session request use it.
   - `pkg/launcher` uses it: `launcher.StepUser` is the defined type `type StepUser runner.StepUser`. So the fields have one definition, and the name `launcher.StepUser` of ADR 134 decision 11 stays true.
3. **Refusals at the start (Q8).** UID 0, GID 0, the UID of the launcher or the GID of the launcher: `ExitUsage` (lead, 2026-12-06). Capability sets that the rule of decision 19 refuses: `ExitSandbox`. A work directory or a memory volume directory that the step user cannot reach: `ExitSandbox` (decision 10). No new exit code. The log line for the group is `the step group must not be the group of the launcher (<gid>).`
4. **No step user.** A nil `StepUser` gives a `stepIdentity` of the launcher user. First, the launcher sets its permitted, effective and ambient capability sets to empty, and checks them again (decision 19). The launcher logs `steps run as the launcher user <uid>:<gid>.` It sets no `Credential` and starts no child.
5. **`launcher.StepUser` (note 2, lead, 2026-12-06).** `Isolated()` is removed, because `newStepIdentity` refuses the launcher UID and GID. `Owner()` takes no argument and returns the step user and its group. It has no fallback to the launcher user. A step user equal to the launcher user is refused, not mapped. The words of ADR 134 decision 11 about `launcher.StepUser.Owner` stay true.
6. **The child of the step user (B1, lead, 2026-12-06).** The launcher keeps only `CAP_SETUID` and `CAP_SETGID`. It has no `CAP_CHOWN`, `CAP_FOWNER`, `CAP_KILL` or DAC capability. Each action as the step user runs in a short-lived child, in a NEW mode `dustpan-step-child` of the launcher binary. These actions are: create, remove, write, bind, signal, and the read of the step `dir` (R2 B5). With no step user, no child starts (R3 note 4.6). `launcher.Parse` selects the mode by the base name of `argv[0]`, as for the sweep helper.
   - Start: `Path` `/proc/self/exe`, `argv[0]` `dustpan-step-child`, an empty `Env`, the `Credential` of `stepIdentity` with empty `Groups`, `Setsid`, `Pdeathsig` `SIGKILL`, and no `ExtraFiles`. For `bind`, the standard output of the child is one end of a `SOCK_SEQPACKET` `socketpair`, not an `ExtraFiles` entry (decision 20).
   - The child sets `PR_SET_NO_NEW_PRIVS` and `PR_SET_DUMPABLE` 0 first. It refuses a non-empty environment. It checks its argument list against the allowlist below.
   - The grammar (R3 call 2, lead, 2026-12-06). This change owns it. `launcher-helper-socket` refers to it and does not define it. One child does one operation. A second operation in the same argument list is refused.
     - `mkdir <parent> <name>`: `<name>` is `checkout`, `home`, `tmp` or `s-<index>`.
     - `mkdir <s-dir> profile`: the profile directory in the directory of a step.
     - `write <s-dir> profile <file name>`: the content comes from standard input, at most `stepchild.MaxWriteBytes` (64 KiB, the same value as `MaxCredentialFileBytes` of `launcher-helper-socket`). The child checks the file name again: `^[a-z0-9][a-z0-9._-]{0,62}$` and no `..`. It opens the file with `O_CREAT|O_EXCL|O_NOFOLLOW` and mode 0600 through `os.Root` of `<s-dir>/profile`.
     - `bind <s-dir> helper.sock`: decision 20.
     - `remove <parent> <name>`: `os.Root.RemoveAll` of `<name>` in `<parent>`.
     - `read <checkout> <dir>`: the check of the step `dir` (decision 22).
     - `group <pgid> INT|KILL`.
   - `<parent>`, `<s-dir>` and `<checkout>` are absolute, clean paths. `<s-dir>` is `<step root>/s-<index>`. The index is from 0 to 9999, decimal, with no leading zero. `<dir>` is a local path (`filepath.IsLocal`).
   - Each path goes through `os.Root` of its directory. The `<pgid>` is a decimal integer above 1.
   - `group` gives exit code 0 also when the kernel answers `ESRCH`: no process of the group is left (R2 B3).
   - The child ends with exit code 0, or 1 with one line on standard error. It ends itself after 5 seconds. The launcher stops its wait at 6 seconds and fails the operation closed.
   - Files that the child creates get the step user as owner from the credential. The launcher calls no `fchown` and needs no `CAP_CHOWN`.
7. **This change has its own child mode (B1).** It does not reuse the sweep helper of `launcher-namespace-sweep` part 2. That part waits for this change (its task 0.3), and its helper reads only `/proc`. The two modes share the start rules above. A later change may merge them.
8. **The directories (Q4, B3, B8, lead, 2026-12-06).** The child creates the checkout, the home and the temporary directory with `mkdirat`, umask 0077 and mode 0700. It refuses `EEXIST`, also for a link, so no existing directory gets a mode change. It checks owner and mode with `fstat` on the new descriptor. The launcher checks owner, mode and type again with `Lstat` (defense in depth). Each refusal is before the session exchange. The launcher ends with `ExitSandbox` and sends no step end. The directory of each step is in decision 9.
   - `EEXIST` stays a refusal (R2 note 9, lead, 2026-12-06). A second launcher in the same work directory is not supported. Its `mkdirat` gets `EEXIST`, and it ends with `ExitSandbox`.
9. **The step root and the directory of each step (R2 B1, R3 call 3, lead, 2026-12-06).** The profile files and the helper socket of `launcher-helper-socket` go in the directory of each step, on tmpfs, never in the work directory (decision 20).
   - The step root: the launcher creates it in the memory volume directory, next to its secrets directory `launcher-<digits>` and not inside it. The launcher user owns it.
   - Its name is `steps-` and 26 characters: 128 random bits from `crypto/rand`, in base32 (RFC 4648 alphabet, lowercase, no padding). It is not a name of `os.MkdirTemp`. A third user can neither list nor guess it (R3 call 3).
   - With a step user, its mode is 1733: the sticky bit, write and search for all, and read for no user but the owner. The step user can create an entry in it, but cannot list it. The sticky bit stops a user from removing or renaming an entry of another owner. The launcher sets the mode on its new directory before the first step. With no step user, its mode is 0700, because no child writes in it.
   - Why 1733: the child of the step user must create `s-<index>` in a directory of the launcher user. With no `CAP_CHOWN` and no DAC capability, a write permission for the step user is the only way.
   - `checkStepRoot` is `checkOwnDir` of `pkg/launcher/volume.go` with the mode 1733 (0700 with no step user): `Lstat`, a directory, not a link, the launcher UID, and `Mode() & (fs.ModePerm | fs.ModeSticky)` equal to that mode. A refusal ends the launcher with `ExitSandbox` before the session exchange.
   - The directory of each step: `s-<index>` in the step root, with the decimal step index and no leading zero, from 0 to 9999. A higher index fails that step before its start. With a step user, the child creates it with `mkdirat` and mode 0700, so the step user owns it. `mkdirat` still refuses `EEXIST`. With no step user, the launcher creates it with mode 0700.
   - At the end of each step, the child opens the step root with `os.Root` and removes `s-<index>` with `os.Root.RemoveAll`. A failed removal starts no later step. The step end of the next step gives the reason, and the launcher ends with `ExitSandbox`.
   - At the end of the phase, the launcher removes the empty step root with `rmdir`. A failure gives a log line with the error, and the launcher ends with `ExitSandbox`.
   - A step can create `s-<n>` for a later index, because the step root has write permission for all. Then the `mkdirat` of that later step gets `EEXIST`, and the step fails closed. A step can stop its own job this way, but it cannot give a directory to a later step.
   - A third user cannot list the memory volume directory (mode 0711, decision 10) and cannot guess the name of the step root. Any entry that it makes in the step root still fails closed with `EEXIST`. The residual risk: a user that learns the name can cause a fail-closed denial. It cannot read or replace a directory of a step.
10. **The work directory and the memory volume directory (R2 note 7, R3 call 3).** The step user must search and write the work directory, which the operator owns. `newStepIdentity` checks it from its mode and owner. A child `mkdir` that fails with `EACCES` maps to `ErrStepUserWorkDir` too.
   - The memory volume directory is `--secrets-dir`. With a step user, its mode must be exactly 0711: search for all, and no read for the group and for others. So the step user reaches the step root, and no other user can list the volume. `newStepIdentity` checks it with `Lstat` at the start: a directory, not a link, the mode 0711, and the owner the launcher UID or 0 (R4 B2). The owner is never the step UID and never a third UID, because such an owner could change the mode. Another mode or owner ends the launcher with `ExitSandbox` before the session exchange (`ErrVolumeMode`). With owner 0 and a launcher that is not user 0, the launcher cannot create the step root in the volume. It fails closed with `ExitSandbox`, and the guide says so.
   - `--secrets-dir` has at most 55 bytes, for the socket path (decision 20). A longer value ends the launcher with `ExitUsage`. The check applies also with no step user, because the path length does not depend on the user.
11. **The start of a step.** `command` sets `SysProcAttr.Credential` to the UID and GID of `stepIdentity`, with an empty `Groups` and `NoSetGroups` false (Q3). With the launcher user, `Credential` stays nil.
12. **A second check at the point of use.** Before `cmd.Start`, `execStep` compares `cmd.SysProcAttr.Credential` with `stepIdentity` again. A mismatch refuses the step.
13. **A check after the start (note 3).** After `cmd.Start`, `checkStarted` reads `/proc/<pid>/status`. All four `Uid:` fields and all four `Gid:` fields must equal `stepIdentity`. The `Groups:` line must be empty. A mismatch, a missing line or a failed read fails the step and kills its group through the kill path of decision 14. A read that `hidepid` refuses (`EACCES` or `EPERM`) is a failed read.
14. **The kill path (R2 B3, lead, 2026-12-06).** With a step user, the launcher sends no signal to a group itself, because it would get `EPERM`. Every kill site runs the child operation `group <pgid> INT|KILL`, with the times of ADR 134 decision 9. The kill sites on main are:
   - the group kill at the end of each step: `pkg/launcher/run/step.go:245`;
   - `SIGINT` at a timeout, a cancel and a stop signal: `pkg/launcher/run/step.go:314` (`waiter.interrupt`);
   - `SIGKILL` after the grace period: `pkg/launcher/run/step.go:344`;
   - `SIGKILL` at the end of the context: `pkg/launcher/run/step.go:352`;
   - `SIGKILL` at a lost claim: `pkg/launcher/run/step.go:355`;
   - the kill after a refusal of `checkStarted` (decision 13), which is NEW.

   - The order at each kill site (PID reuse, R4 item 1, rev2 B1, lead, 2026-12-06). The launcher never reaps the step process before the group kill. At a site where the step still runs (timeout, cancel, stop signal, grace, end of context, lost claim, `checkStarted`), the unreaped leader keeps the PGID, so the launcher kills the group directly, with no wait first. Only at the end-of-step site does the launcher wait for the end of the step process with its pidfd and a blocking `epoll_wait`, which does not reap it (`waitEnd` of the single reaper), kill the group, then reap. The zombie keeps its PID and PGID, so the kernel cannot give the PGID to a new process before the kill. This rule applies in the launcher path (no step user) and in the `dustpan-step-child` path. With a step user, the launcher reaps the step process only after the child of `group <pgid> KILL` has ended.
   - The single reaper. Task 2.18 of `launcher-namespace-sweep` owns the single reaper that replaces the `cmd.Wait` goroutine (`pkg/launcher/run/step.go:324` on main). This change uses that reaper and adds no second reaper.

   `ESRCH` from the group operation means success: no process of the group is left. Any other failure, or a child that does not end, fails closed. The step and the phase fail, and the step end gives the reason `the launcher could not signal the process group of the step: <error>.` Then the launcher ends with `ExitSandbox`. This is the same for a timeout, a cancel, a stop, a lost claim, the end of a step and `checkStarted` (R2 note 1). With no step user, the launcher signals the group itself, as on main.
15. **The order (B2, lead, 2026-12-06).** Until task 3.8 lands, `newStepIdentity` refuses each step user with `ErrStepUserNoKillPath` and `ExitSandbox`. Task 3.8 removes this refusal in the same pull request as the kill path. `launcher-coordinator-step-user` depends on task 3.8 on main.
16. **The record (Q7, note 6).** The step end carries `runAs` with `uid` and `gid` only when the session has a step user. For a session with a step user, the server requires `runAs` and refuses a step end without it. For a session with no step user, the server accepts a step end without `runAs` and refuses a step end with `runAs`. Reason: a launcher of PR A stays inert against a server without PR B, because the strict body decode of the server refuses an unknown field. The server checks `runAs` and stores it in the step record body. A step of the launcher user has no `runAs`, so the job API shows `null` for it. Changed by the lead on 2026-12-06: before, the step end carried `runAs` also for the launcher user. The job API shows it, or `null` when the record has none (note 8). The session request carries `stepUser`, or no value for the launcher user. For a valid `stepUser`, the server writes one audit entry `runner.phase.step-user` for each phase. A refused `stepUser` writes `runner.session.refused` with a fixed reason. The upload check uses this action too. The other refusals of the exchange keep the handoff refusal events (`runner.handoff-refused`).
17. **The proxy exchange (B5, lead, 2026-12-06).** The proxy exchange shares `protocol.SessionRequest` with the launcher exchange. A proxy runs no step, so `openProxySession` refuses each `stepUser` with reason `step-user-proxy`.
18. **Out of scope (Q5, B3).** The profile credential files, the helper socket server and the peer UID check belong to the separate change `launcher-helper-socket` (lead, 2026-12-06). It puts the files and the socket in the directory of each step of decision 9, through the child operations of decision 6.
19. **The capability rule (R2 B6, R2 B7, lead, 2026-12-06).** One rule, in the mode `run` only. The mode `copy` and the child do not check it.
   - This change adds the NEW file `pkg/runner/capability.go`: `StepUserCapabilities()`, `CapabilitySets`, `ReadCapabilitySets` and `CheckLauncherCapabilities`. It has tests. This change has no gate on `launcher-coordinator-step-user` (#4825).
   - `ReadCapabilitySets` reads the lines `CapPrm:`, `CapEff:`, `CapAmb:` and `NoNewPrivs:` of `/proc/self/status`. Each `Cap` value has 16 hexadecimal digits. A missing line, a line twice or another value is an error.
   - No step user: this change does not drop, read or check the capability sets. The drop with `capset` on each thread (`syscall.AllThreadsSyscall`), the `ENOTSUP` row and the empty-set rule are in the separate change `launcher-no-step-user-capability-drop` (lead, 2026-12-07). `syscall.AllThreadsSyscall` fails with `ENOTSUP` when cgo is on. So the launcher is built with `CGO_ENABLED=0` (R4 item 2, lead, 2026-12-06). This change keeps that check: a test reads the build settings of the launcher binary and requires `CGO_ENABLED=0` (task 2.21).
   - With a step user: the permitted and the effective sets must be exactly `CAP_SETUID` and `CAP_SETGID`. The ambient set must be empty, and `NoNewPrivs` must be 1. An extra capability is refused, not dropped.
   - The rule does not check the bounding set in either case. A drop from the bounding set needs `CAP_SETPCAP`. With an empty permitted set and `NoNewPrivs` 1, `execve` gives no capability. So a non-root launcher with a full bounding set and no step user passes.
   - A refusal ends the launcher with `ExitSandbox` before the session exchange. The reasons are the same text as in `launcher-helper-socket` (#4821) and `launcher-coordinator-step-user` (#4825): `capability CAP_SETUID is missing from the effective set.`; `the <set> set has the capability <bit>, which is not in the step user capabilities.`; `the <set> set has the capability <bit>, and the launcher has no step user.`; `no_new_privs is not set.`
20. **The helper socket and the path budget (R3 call 1, lead, 2026-12-06).** This replaces the socket directory `sock-<digits>` of round 2. The socket is in `s-<index>`.
   - A child of the step user runs `bind <s-dir> helper.sock`. It sets umask 077 first. It binds a `SOCK_STREAM` socket of `AF_UNIX` at `<s-dir>/helper.sock`, and calls `listen`. It sets the node mode 0600 with `fchmodat` through `os.Root`. The mode does not rely on the umask. The node mode stays a layer.
   - After `fchmodat`, the child runs `fstatat` with `AT_SYMLINK_NOFOLLOW` on the node (R4 B3). The node must be `S_IFSOCK`, with the step UID as owner and mode 0600. Any other result fails the operation closed with exit code 1, and the step fails with `ErrHelperSocket`.
   - The child sends the listening descriptor to the launcher with `SCM_RIGHTS`. The channel is a `socketpair` of type `SOCK_SEQPACKET` that is the standard output of the child. So each `sendmsg` is one message with its boundary. It is not an `ExtraFiles` entry, and the start rule "no `ExtraFiles`" of decision 6 stays true.
   - The send has a fixed form: one `sendmsg` with the 1-byte data payload `L` and one control message `SCM_RIGHTS` with one descriptor. The data and the descriptor come in that one message, in that order. The child sends nothing more.
   - The launcher accepts one message only. After it, the launcher reads the channel until the child closes it. It refuses any second message, closes each descriptor in it, and fails with `ErrHelperSocket`.
   - The receive (R4 B1). The launcher calls `recvmsg` with `MSG_CMSG_CLOEXEC` and a control buffer of fixed size, `CmsgSpace` of two descriptors. So an extra descriptor is seen and not lost. The launcher refuses:
     - `MSG_CTRUNC` or `MSG_TRUNC` in the flags;
     - a data payload other than the 1 byte `L`;
     - no control message, or more than one;
     - a control message other than `SOL_SOCKET` and `SCM_RIGHTS`, also `SCM_CREDENTIALS`;
     - a `SCM_RIGHTS` message with no descriptor, or with more than one.
   - On each refusal path, the launcher closes every descriptor that it received, from each control message. Then it fails with `ErrHelperSocket`.
   - The launcher checks the received descriptor before its first use: `SO_DOMAIN` is `AF_UNIX`, `SO_TYPE` is `SOCK_STREAM`, and `SO_ACCEPTCONN` is 1. `getsockname` gives a `sockaddr_un`. The launcher compares the full `sun_path` byte for byte with the expected path, with its length. It refuses an abstract name (a first byte NUL) and an unnamed socket. Any other value closes the descriptor and ends the launcher with `ExitSandbox` (`ErrHelperSocket`).
   - `EADDRINUSE` fails the step closed. The child does not unlink the node and does not try again.
   - The peer UID check of `launcher-helper-socket` stays. Three layers stop a third user, and each layer stops it alone: the mode 0700 of `s-<index>`, the mode 0600 of the node, and the peer UID check.
   - Cleanup: the launcher closes the listener at the end of the step. The child removes `s-<index>` with the socket in it, through the removal of decision 9. The removal has one reason text and one sentinel, `ErrStepDirRemove`.
   - The path budget. The longest socket path is `<volume>/steps-<26 characters>/s-<index>/helper.sock`. The fixed parts are: one separator (1 byte), `steps-` and 26 base32 characters (32 bytes), one separator (1 byte), `s-` and at most 4 digits (6 bytes), one separator (1 byte), and `helper.sock` (11 bytes). Their sum is 52 bytes. `sun_path` has 108 bytes, and one byte is the end NUL, so the limit is 107 bytes. So the memory volume directory (`--secrets-dir`) has at most 107 - 52 = 55 bytes. The default `/dustpan/secrets` has 16 bytes, and its socket path has 68 bytes. At its start, the launcher refuses a `--secrets-dir` of more than 55 bytes with `ExitUsage` (`ErrSecretsDirLong`).
   - One set of shared constants (R4 note 2). The fixed part (52 bytes), the volume limit (55 bytes) and the step index cap (9999) are constants of `pkg/launcher/run`, with the limit computed from the other values. The Parse check, the child, the path builder and the tests use these constants. No test repeats a number.
   - The log (R4 note 3). A log line names the socket path relative to the memory volume directory, as `steps-…/s-<index>/helper.sock`. It never holds the name of the step root.
21. **Known limits (R2 B4, R2 note 2, lead, 2026-12-06).**
   - The steps of one phase share the step UID. So the mode 0700 of `s-<index>` does not separate the steps of one phase. A process that an earlier step leaves running can read the directory of a later step.
   - A step that leaves its process group with `setpgid` or `setsid` is not in the group kill of decision 14.
   - The guard for both is the sweep of `launcher-namespace-sweep` part 2. Between steps, it kills every process of the step UID. `launcher-helper-socket` writes credential files into `s-<index>` only when the sweep is on main.
   - One UID for each step is out of scope.
22. **The check of the step `dir` (R2 B5, lead, 2026-12-06).** With a step user, the checkout has mode 0700 and the step user as owner. So the launcher cannot open it. The check of the step `dir` (`os.OpenRoot(r.checkout)` at `pkg/launcher/run/command.go:137` on main) moves into the child, as the operation `read <checkout> <dir>`.
   - The launcher keeps the `filepath.IsLocal` check of `pkg/launcher/run/command.go:133` as the boundary.
   - The child checks `filepath.IsLocal` again. It opens the checkout with `os.Root` and calls `Stat` on `<dir>`. It writes `dir` to standard output only for a directory.
   - Any other result refuses the step, with the reason that the launcher user gets on main. With no step user, the launcher does the check itself, as on main.

## Structure

The bug class is "a step runs as the launcher user, or as an unchecked user, when the operator set a step user". The unexported type `stepIdentity` makes it impossible for the launcher code:

- Its fields are unexported. Only `newStepIdentity` makes a value, and it checks the rules of decision 3.
- `phaseRun` has one field of this type and no other field with a user ID.
- `command` and the child start take the `Credential` only from it.

No golangci-lint rule is needed: no other package can make the type. A test of the package lists the struct fields of `phaseRun` and fails when a new `uint32` user or group field appears.

## Contract

`pkg/launcher/run` (NEW file `pkg/launcher/run/identity.go`):

```go
type stepIdentity struct { /* unexported: uid, gid uint32; separate bool */ }

func newStepIdentity(u *launcher.StepUser, self launcher.Owner, caps runner.CapabilitySets, work, volume fs.FileInfo) (stepIdentity, error)
func (s stepIdentity) credential() *syscall.Credential // nil for the launcher user
func (s stepIdentity) mkdir(ctx context.Context, parent *os.Root, name string) error
func (s stepIdentity) remove(ctx context.Context, parent *os.Root, name string) error
func (s stepIdentity) stepDir(ctx context.Context, checkout, dir string) (string, error)
func (s stepIdentity) mkdirProfile(ctx context.Context, sDir string) error
func (s stepIdentity) writeProfile(ctx context.Context, sDir, name string, content io.Reader) error
func (s stepIdentity) bindHelper(ctx context.Context, sDir string) (*net.UnixListener, error) // checked as in decision 20
func (s stepIdentity) signalGroup(ctx context.Context, pgid int, sig syscall.Signal) error // ESRCH is success
func (s stepIdentity) checkStarted(pid int, proc fs.FS) error
```

Each method starts the child of decision 6 for a separate step user. For the launcher user, they act in the process, as today, and no child starts. `launcher-helper-socket` calls `mkdirProfile`, `writeProfile` and `bindHelper`.

`stepchild.MaxWriteBytes = 64 << 10` is the size limit of `write`.

`pkg/runner` (NEW files `pkg/runner/stepuser.go` and `pkg/runner/capability.go`, R2 B6, R2 note 3):

```go
type StepUser struct { UID, GID uint32 }

type Capability struct { Name string; Bit uint }
type CapabilitySets struct { Permitted, Effective, Ambient uint64; NoNewPrivs bool }
func StepUserCapabilities() []Capability // a new slice: CAP_SETGID (bit 6), CAP_SETUID (bit 7)
func ReadCapabilitySets(status io.Reader) (CapabilitySets, error) // the lines of /proc/self/status
func CheckLauncherCapabilities(stepUser bool, s CapabilitySets) error // wraps ErrInvalid
```

`CapabilitySets` has no bounding set, because the rule of decision 19 does not check it. `pkg/launcher` declares `type StepUser runner.StepUser`.

The child mode, NEW file `pkg/launcher/stepchild/stepchild.go`: `func Main(args []string, env []string, stdin io.Reader, stdout, stderr io.Writer) int`. `cmd/dustpan-launcher/main.go` calls it when `launcher.Parse` gives the mode `dustpan-step-child`.

Sentinel errors, in `pkg/launcher/run/identity.go`:

- `ErrStepUserInvalid`: UID 0, GID 0, the launcher UID or the launcher GID. Wraps `launcher.ErrUsage`. Exit code `launcher.ExitUsage`.
- `ErrStepUserCapability`: `runner.CheckLauncherCapabilities` refused the sets. Exit code `launcher.ExitSandbox`.
- `ErrStepUserWorkDir`: the step user cannot search and write the work directory, or cannot search the memory volume directory. Exit code `launcher.ExitSandbox`.
- `ErrSecretsDirLong`: the memory volume directory has more than 55 bytes (decision 20). Exit code `launcher.ExitUsage`.
- `ErrVolumeMode`: with a step user, the memory volume directory is not a directory with mode 0711, or is a link (decision 10). Exit code `launcher.ExitSandbox`.
- `ErrHelperSocket`: the descriptor from the child `bind` fails a check of decision 20, or the bind gets `EADDRINUSE`. The step fails. A failed descriptor check ends the launcher with `launcher.ExitSandbox`.
- `ErrStepUserNoKillPath`: a step user before task 3.8. Exit code `launcher.ExitSandbox`. Task 3.8 removes it.
- `ErrStepOwner`: a directory exists, or has another owner, mode or type after `mkdir`. Exit code `launcher.ExitSandbox`, before the session exchange.
- `ErrStepCredential`: the started process has another UID, GID or group list, or the read of its status failed. The step fails.
- `ErrStepRoot`: the step root has another owner, mode or type, or is a link. Exit code `launcher.ExitSandbox`, before the session exchange.
- `ErrStepDirRemove`: the child could not remove the directory of a step. No later step starts. Exit code `launcher.ExitSandbox`.
- `ErrStepSignal`: the child could not signal the process group, for a reason other than `ESRCH`. The step and the phase fail. Exit code `launcher.ExitSandbox`.

`run.Config` gets one field: `StepUser *launcher.StepUser`. Its source is `Args.StepUser` (Q1).

Runner API, step end (`internal/api/runnerapi/session.go`): the request JSON gets `"runAs": {"uid": <n>, "gid": <n>}`. The grammar is the grammar of `stepUser` below, with the range 0 to 4294967294. The launcher sends `runAs` only when the session has a step user (lead, 2026-12-06). When the session has a step user, a missing or bad `runAs`, or a `runAs` that differs from the step user, gives 400, error code `invalid`, and `runner.step.end-refused` with outcome denied. When the session has no step user, a step end without `runAs` passes, and a step end with `runAs` (valid or not) gives the same 400 answer and entry. This replaces R2 note 6. Authorization: the handoff token of the claim, as today. The job API shows `runAs` on each step, or `null` (`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`, (read only) `internal/api/jobs/serve.go:184`).

Runner API, session exchange (`internal/api/runnerapi/session.go`): `protocol.SessionRequest` gets `stepUser` as `json.RawMessage`. An absent field means no step user. After the proof and nonce checks, a strict tokenizer checks the raw value (B6, lead, 2026-12-06). Each refusal gives 400, error code `invalid`, and `runner.session.refused` with outcome denied and one fixed reason. The entry holds the reason only, never the raw text.

| Class | Example | Reason |
| --- | --- | --- |
| `null` | `null` | `step-user-null` |
| Empty object | `{}` | `step-user-empty` |
| Not an object | `[3000, 3000]`, `"3000"` | `step-user-type` |
| A key other than `uid` and `gid` | `{"uid": 1, "gid": 1, "groups": [0]}` | `step-user-key-unknown` |
| A key twice | `{"uid": 1, "uid": 2, "gid": 1}` | `step-user-key-duplicate` |
| A key missing | `{"uid": 3000}` | `step-user-key-missing` |
| A nested object or array as a value | `{"uid": {"n": 1}, "gid": 1}` | `step-user-nested` |
| A sign | `-1`, `+1` | `step-user-sign` |
| A fraction | `3000.0` | `step-user-fraction` |
| An exponent | `3e3` | `step-user-exponent` |
| A leading zero | `03000` | `step-user-leading-zero` |
| Not a number | `"3000"`, `true` | `step-user-not-number` |
| Above 4294967294 | `4294967295` | `step-user-range` |
| UID 0 or GID 0 | `{"uid": 0, "gid": 3000}` | `step-user-invalid` |
| Any `stepUser` in the proxy exchange | `{"uid": 3000, "gid": 3000}` | `step-user-proxy` |

The existing reasons of the upload check stay the same. On main, `internal/api/runnerapi/session.go:307-317` gives them: `release`, `body`, `hash-header`, `proof-header`, `proof-key`, `session-unknown`, `session-expired`, `session-retired` and `session-store`. A valid `stepUser` gives one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID (Q7).

Stored data (B4, lead, 2026-12-06), both values durable:

- `runner.Session` (`pkg/runner/token.go`) gets `StepUser *runner.StepUser`, nil for none. `SessionStore.OpenSession` (`pkg/runner/store.go`) stores it. The conformance suite `pkg/runner/runnertest` tests it first.
- The table `runner_sessions` gets the nullable columns `step_uid` and `step_gid`, with a check that both are null or both are set. The change goes into the one schema file of each dialect: `internal/store/postgres/migrations/0168_baseline.sql` and `internal/store/sqlite/migrations/0168_baseline.sql`. Backup and restore carry both columns. `make generate` regenerates `internal/db`.
- `job.StepRecord` (`pkg/job/step.go`) gets one field `RunAs *job.RunAs`, with `UID` and `GID` of type `uint32`. Nil means no record. It lands through the struct-field preflight.
- The step record is a JSON body, not columns. `stepRecordBody` (`internal/store/jobstore/body.go`) gets `"runAs": {"uid": <n>, "gid": <n>}`, or no key for nil. `job.Recorder.EndStep` (`pkg/job/executor.go`) carries it. The conformance suite `pkg/job/jobtest` tests it first.

The log lines of the launcher, which the e2e step asserts:

- `steps run as the launcher user <uid>:<gid>.`
- `msg="steps run as a step user"` with the attributes `uid` and `gid` (the form of the launcher log, as built).

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Boundary: `launcher.Parse` (Q1) | Allowlist: decimal digits, no leading zero, at most 4294967294, both flags or none. | `-1`, `0x10`, `03000`, `4294967295`, `4294967296`, an empty value, one flag alone, a flag twice. | `TestParseRefusesAHostileStepUser` |
| Service: `newStepIdentity` | UID 0, GID 0, launcher UID, launcher GID, 4294967295, capability sets, work directory, no kill path. | Each value given straight to the constructor. | `TestNewStepIdentityRefuses` |
| Child: `stepchild.Main` (R3 call 2) | Empty environment, operation allowlist, one operation for each child, `os.Root` paths, the file name pattern, `O_EXCL\|O_NOFOLLOW`, the size limit, `pgid` above 1. | An unknown operation; `HOME` set; `../x`; `pgid` 0, 1 and -1. For `mkdir profile`, `write` and `bind`: a bad name, `..`, `/`, a link at the name, content of 64 KiB + 1, a second operation in one child. | `TestStepChildRefuses` |
| Point of use: `mkdir` | `mkdirat` refuses `EEXIST`; `fstat` in the child; `Lstat` in the launcher. | A directory that exists with mode 0777; a link at the name; a child that made the directory with another owner. | `TestMkdirRefusesAWrongOwner` |
| Boundary: `runner.CheckLauncherCapabilities` (R2 B7) | Step user: permitted and effective exactly `CAP_SETUID` and `CAP_SETGID`, ambient empty, `NoNewPrivs` 1. The rows with no step user are in `launcher-no-step-user-capability-drop`. | A missing `CAP_SETUID`; an extra `CAP_CHOWN`; an ambient bit; `NoNewPrivs` 0. | `TestCheckLauncherCapabilities` |
| Boundary: `runner.ReadCapabilitySets` | Each of `CapPrm`, `CapEff`, `CapAmb` and `NoNewPrivs` once, 16 hexadecimal digits, `NoNewPrivs` 0 or 1. | A line twice; a missing line; 15 digits; `NoNewPrivs: 2`. | `TestReadCapabilitySets` |
| Boundary: `launcher.Parse`, volume path (R3 call 1) | `--secrets-dir` at most 55 bytes. | 56 bytes; 55 bytes (passes). | `TestParseRefusesALongSecretsDir` |
| Start: memory volume directory (R3 call 3) | With a step user: a directory, not a link, mode exactly 0711, owner the launcher UID or 0. | Mode 0755; mode 0777; mode 0700; a link; owner the step UID; owner a third UID. | `TestNewStepIdentityRefusesAVolumeMode` |
| Point of use: `checkStepRoot` (R2 B1) | Type directory, owner launcher UID, mode exactly 1733 (`Mode()&(fs.ModePerm\|fs.ModeSticky)`), no link. | Another owner; mode 0755; mode 0733 without the sticky bit; mode 1777; mode 0711; a link at the name. | `TestStepRootRefuses` |
| Point of use: step root name (R3 call 3) | 128 bits from `crypto/rand`, 26 base32 characters. | A reader that fails; a short read. Both end the launcher with `ExitSandbox`. | `TestStepRootName` |
| Point of use: received socket (R3 call 1, R4 B1) | `recvmsg` with `MSG_CMSG_CLOEXEC` and a fixed control buffer; no `MSG_CTRUNC`; payload `L`; one `SCM_RIGHTS` message with one descriptor; no second message on the `SOCK_SEQPACKET` channel; every descriptor closed on refusal; `SO_DOMAIN` `AF_UNIX`, `SO_TYPE` `SOCK_STREAM`, `SO_ACCEPTCONN` 1; the full `sun_path` equal byte for byte, not abstract. | Two descriptors; two control messages; a second message; `SCM_CREDENTIALS`; `MSG_CTRUNC`; no descriptor; an abstract name; `AF_INET`; `SOCK_DGRAM`; a socket that does not listen; another path; a pipe. The open descriptor count after each refusal. | `TestReceivedListenerRefuses` |
| Child: `bind` (R3 call 1, R4 B3) | umask 077; node mode 0600 by `fchmodat`; `fstatat` with `AT_SYMLINK_NOFOLLOW` requires `S_IFSOCK`, the step UID and mode 0600; `EADDRINUSE` fails closed with no unlink. | A node at the name; a node with mode 0666 after `fchmodat`; a third UID that connects (`EACCES`). | `TestStepChildBind` |
| Child: `stepDir` read (R2 B5) | `filepath.IsLocal`, `os.Root` of the checkout in the child, a directory. | `../x`; an absolute path; a link out of the checkout; a file; a directory with mode 0700 of the launcher user. | `TestStepDirInChildRefuses` |
| End of a step: removal | A failed removal starts no later step. | A child that fails `remove` with a separate step user; a child that does not end. | `TestStepDirRemovalFailsClosed` |
| Point of use: `execStep` | `Credential` equal to `stepIdentity`. | A `cmd` whose `Credential` is nil or names UID 0, given straight to the check. | `TestExecStepRefusesAnotherCredential` |
| After the start: `checkStarted` | All four `Uid:` and `Gid:` fields, an empty `Groups:` line. | A saved UID of 0; another `Gid:` field; a `Groups:` line with `0`; no `Uid:` line; `EACCES` from `hidepid`. | `TestCheckStartedRefuses` |
| Kill path: `signalGroup` (R2 B3) | Each kill site uses it: end of a step, interrupt, grace kill, context end, lost claim, `checkStarted`. `ESRCH` is success. Another error fails the step and the phase with `ExitSandbox`. | A child that returns `EPERM` at each site; `ESRCH`; a child that does not end. | `TestSignalGroupFailsClosed` |
| Server: step end handler | `runAs` grammar, range 0 to 4294967294, equal to the step user of the session. | No `runAs`; `-1`; `4294967295`; a string; `3001:3000` for a session of `3000:3000`. | `TestStepEndRefusesABadRunAs` |
| Server: session exchange | The `stepUser` grammar of the Contract, after the proof and nonce checks. | One row for each class of the table. | `TestSessionRefusesABadStepUser` |
| Server: proxy exchange | No `stepUser`. | A valid `stepUser` `3000:3000`. | `TestProxySessionRefusesAStepUser` |

Each removal test sends the hostile input straight to its layer, as if every other layer failed. It fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

Fail closed: each error above ends the launcher or fails the step. No error falls back to the launcher user. The start refusals and the directory refusals happen before the session exchange, so the coordinator records the exit code with the release of the claim. The step refusals go to the step end, and the server records the step. A refused `stepUser` gets its audit entry.

## Threat model

- A step that tries to read the memory of the launcher: blocked by `PR_SET_DUMPABLE` 0 and by the other UID.
- A step that tries to signal the launcher: blocked by the other UID, because the step has no capability.
- A step that tries to signal the child: the child has the step UID, so a step can kill it. Then the operation fails, and the launcher fails it closed.
- A hostile coordinator or configuration that names UID 0: refused at the boundary and in the constructor.
- A step that tries to read the files of an earlier step of the same phase: mode 0700 does not stop it, because the steps of one phase share the step UID (R2 B4). The child removes `s-<index>` at the end of the step. A process that the step left behind could still read the files while they exist. The guard against such a process is the sweep of the lingering processes (part 2), which is not on main yet. So credential files go into `s-<index>` only when the sweep is on main. One UID for each step is out of scope, and is a known limit (decision 21).
- A step process that calls `setsid` or `setpgid` leaves the process group, so the group kill does not reach it. This is a known limit. The sweep closes it (R2 note 2).
- A step that tries to list the step root: blocked by mode 1733. The step user can search the root and make an entry, but cannot list it. The sticky bit stops it from removing or renaming an entry of another user.
- A step that makes `s-<index+1>` before the launcher asks for it: the child refuses with `EEXIST`, and the step fails closed with `ErrStepDir`. The work directory has one launcher (decision 8).
- A third user that tries to connect to the helper socket: blocked by the mode 0700 of `s-<index>`, by the mode 0600 of the node and by the peer UID check. Each layer stops it alone.
- A third user that tries to fill the tmpfs or to make `s-<n+1>` first: it cannot list the volume (mode 0711) and cannot guess the 128-bit name of the step root. If it learns the name, its entry gives `EEXIST`, and the step fails closed. This denial is a residual risk.
- A fake descriptor in place of the listener: the launcher checks the domain, the type, the listen state and the path before its first use.
- A link or a directory at the name of a new directory: refused by `mkdirat` with `EEXIST` and by the `Lstat` check.
- A launcher with too many or too few capabilities: refused by `runner.CheckLauncherCapabilities` (decision 19). The bounding set is not checked. With `NoNewPrivs` 1 and an empty permitted set, `execve` gives no capability.

## Risks

- Q2: on Kubernetes, the steps run as the launcher user. The kind spike of task 0.4 may show that a step user there needs a change to ADR 136 decision 2. Then the implementer stops and reports, and the change goes to the owner.
- A launcher built with cgo cannot run `capset` on each thread (`syscall.AllThreadsSyscall` gives `ENOTSUP`). A build change that turns cgo on would stop every launcher at the start. The binary test of task 2.21 finds this before a release. The fail-closed `ExitSandbox` on `ENOTSUP` at run time is in `launcher-no-step-user-capability-drop`.
- A child start for each write may be slow for a large checkout. Task 3.9 measures it. A batch of writes in one child is a later change.
- A tool may expect to write outside its home. The guide names the directories the step user owns.
