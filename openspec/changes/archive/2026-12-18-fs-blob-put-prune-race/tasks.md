## 1. Failing tests

- [x] 1.1 Add `TestPutWhenDeleteOfItsKeyPrunesTheDirectory` in `pkg/blob/fs`. Check: it fails on main with `open directory: ... no such file or directory`.
- [x] 1.2 Add the tests of the open of the directory, the sync of a directory made again, the refusal of a file in place of the directory and the wait of the prune. Check: each fails when its guard is removed.

## 2. Implementation

- [x] 2.1 Open the directory of the key before the link and sync it through the handle.
- [x] 2.2 Sync the directory at the name when it is not the directory of the handle, and accept a missing directory there.
- [x] 2.3 Hold a read lock from the MkdirAll to the link, and take the write lock in the prune.

## 3. Check

- [x] 3.1 `go test -race -count=300` of the new tests and of `TestConcurrentUploadAcrossServicesKeepsCurrent` pass.
- [x] 3.2 `make test-changed` passes.
