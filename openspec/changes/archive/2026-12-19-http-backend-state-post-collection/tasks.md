## 1. Test

- [x] 1.1 Count the calls of `WriteState` in the workspace fake of `internal/api/tofuhttp`. Check: `go test -run TestStateWriteToAWorkspaceInNoCollectionIsRefused ./internal/api/tofuhttp/` uses the count.
- [x] 1.2 Add `TestStateWriteToAWorkspaceInNoCollectionIsRefused`: a POST with and without a lock ID answers 409 with the move command, writes one denied entry with the reason "workspace is in no collection", and does not call `WriteState`. Check: the test passes.

## 2. Check

- [x] 2.1 Remove `requireCollection` from the first read of `workspaceOf`. Check: both cases of the new test fail.
- [x] 2.2 `make test-changed` passes.
