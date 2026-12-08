## 0. Confirm against the code first

- [ ] 0.1 Gate. `launcher-helper-socket` (part 1) is on main. Check: `git grep -n 'func newHelperServer\|func receiveListener' origin/main -- pkg/launcher/run` gives at least one line, and the tasks of part 1 that this change names are ticked on main.

- [ ] 0.2 Gate for task 2.2. `launcher-namespace-sweep` part 1 and part 2 are on main. The reap rule of the sweep names the `dustpan-step-child` processes, and the group kill goes only through `dustpan-step-child`. Check: its tasks of part 1 and part 2 are ticked on main. `git grep -n 'dustpan-step-child' origin/main -- pkg/launcher` gives at least one line.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Add `TestHookStepGetsNoSocket` to the existing file pkg/launcher/run/run_test.go. A hook step after a tool step finds no `helper.sock`, no `profile/` and no `DUSTPAN_HELPER_SOCKET`. Removal test: start the helper for each role, and the test fails. Check: the test fails on main.

- [ ] 1.2 SECURITY. Add `TestCredentialFileContentMasked` to the existing file pkg/launcher/run/run_test.go. A tool step with one credential file runs `cat` of the path in its variable. The step log holds the mask and does not hold the content. Removal test: do not add the content to the masks, and the log holds the content. Check: the test fails on main.

- [ ] 1.3 SECURITY. Layer 5. Add `TestStepDirRemovedByChild` to the existing file pkg/launcher/run/run_test.go. With a separate step user (fake child that records its credential), the removal of `launcher-step-user` runs in the child with the step credential. It removes the socket and the files with `s-<index>`. In one row, the child removal fails. The test expects that no later step starts, and the sentinel `ErrStepDirRemove` of `launcher-step-user` with its one reason text. Removal test: ignore the removal error, and the next step starts. Check: the test fails on main.

- [ ] 1.4 SECURITY. Layer 3. Add `TestHelperActionsRunInChild` to the existing file pkg/launcher/run/run_test.go. A fake child runner records the credential and the action of each call. The test asserts that each of these runs in its own child with the step credential: `mkdir <s-dir> profile`, each `write <s-dir> profile <file name>`, `bind <s-dir> helper.sock` and the removal. It asserts that no call is `fchown`. A row with no step user expects no child. A row with no `CAP_SETUID` in the effective set expects `ExitSandbox`, the reason `capability CAP_SETUID is missing from the effective set.` and no child. Removal test: make `profile/` in the launcher process, and the test fails. Check: the test fails on main.

- [ ] 1.5 SECURITY. Layers 3 and 4 through the real path. Add `TestHelperPathStepUserOnly` in the NEW file e2e/launcher_helper_socket_test.go. Use the setup of `launcher-step-user` task 4.1: the real launcher binary runs as UID 0 with the permitted and effective sets exactly `runner.StepUserCapabilities()`, an empty ambient set and `NoNewPrivs: 1` (`unshare` or a container). No e2e run starts the launcher with a non-root UID, because the capabilities do not cross `exec` without the ambient set, and the ambient set stays empty (lead, 2026-12-06). The step user is 3000 and a third user is 4000. The test asserts the capability sets, `NoNewPrivs: 1` and an empty `CapAmb` in the status of the launcher process. A tool step as 3000 reads its credential file and gets the token through the socket, both by the paths in the variables. A process as 4000 gets `EACCES` on the socket path and on the file path. The test skips with the reason when the host cannot give the capabilities. Removal tests, one for each layer: with the per-step directory at mode 0711, the node mode still refuses the 4000 row. With no `fchmodat` as well, the peer compare still refuses it. This removal also sets umask 0 in the child, because the umask 077 of the `bind` operation alone gives mode 0600. So the row isolates the peer-compare layer. With no peer compare as well, the 4000 row gets a token. Check: the test fails on main.

## 2. Build

- [ ] 2.1 Add each whole content of a credential file to the masks before the step start, in pkg/launcher/run/step.go. The launcher sends each content to the child over a pipe, never in an argument or a variable (the writer of part 1 is pkg/launcher/run/credfiles.go). Check: 1.2 passes.

- [ ] 2.2 Gate: task 0.2. In pkg/launcher/run/step.go, call the credentials route before each tool step. In the step-user child, write the files and bind the socket in the per-step directory of `launcher-step-user`. Start the helper. Set `DUSTPAN_HELPER_SOCKET` and the file variables. At the step end, close the helper, then use the removal of `launcher-step-user`. A failed removal starts no later step. Keep `refuseStep` for a step with a profile until the server fills `Files` (Q3). Check: 1.1 and 1.3 pass.

- [ ] 2.3 Call `runner.CheckLauncherCapabilities` after `newStepIdentity` and before the first child, and keep its reason text. Give the call a defense-in-depth comment that names the start check of the launcher as the other layer. Check: 1.4 passes.

## 3. E2e and definition of done

- [ ] 3.1 Add the e2e step `TestLauncherHelperSocket` in the file e2e/launcher_helper_socket_test.go. A tool step runs `terraform-credentials-dustpan get <server host>` and gets the token. It runs the same command for another host and gets `{}`. A hook step finds no socket. The test asserts that the step log holds no token. Check: `make e2e` with `-run TestLauncherHelperSocket` passes in CI.

- [ ] 3.2 Add the e2e step `TestProfileExportsFiles` in the NEW file e2e/profile_exports_files_test.go. It saves a profile with the `exports.files` entry of `design.md` through the API and reads it back. A save with the variable `LD_PRELOAD` answers 400, and the message names the file and the variable. Check: `make e2e` with `-run TestProfileExportsFiles` passes in CI. Moved from `launcher-helper-socket` (the e2e step needs the step wiring for a full run; the save check has unit tests 1.2a).
- [ ] 3.3 Run `make check` one time. Paste the output into the PR body. Check: zero findings.
