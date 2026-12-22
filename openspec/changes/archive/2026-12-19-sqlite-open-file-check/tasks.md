## 1. Failing tests

- [x] 1.1 A test VFS puts a wide file at the path after the path check passed. The open through the private VFS fails with `ErrFileMode`; the open through the test VFS alone succeeds.
- [x] 1.2 A hostile table for the check of the open file: wide mode, second hard link, not a regular file, no mode, a failed `fstat`.
- [x] 1.3 A hostile table for the VFS parameter of a DSN, and a test for each private opener with a DSN that selects another VFS.

## 2. Implementation

- [x] 2.1 Add `privateVFS` and its registration for each wide policy.
- [x] 2.2 Add the VFS parameter in `openPrivate` and `openGuardedFile`.
- [x] 2.3 Share `checkFileInfo` between the path checks and the check of the open file.
- [x] 2.4 Allow `vfs.File` in the `ireturn` configuration, with the reason.
- [x] 2.5 Give each `VACUUM INTO` target the mode of a private file with `modeof`.

## 3. Check

- [x] 3.1 Each guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.
