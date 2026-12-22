## 1. Reader

- [x] 1.1 Add `internal/ctxread` with `NewReader` and `ChunkSize`. Check: `TestReadStopsWhenTheContextEnds`, `TestReadPassesAtMostOneChunk` and `TestReadKeepsTheEndOfInput` pass; the removal of each guard fails one of them.

## 2. Decode

- [x] 2.1 Decode a Pulumi deployment through the reader and check the context after the decode. Check: `TestDecodeDeploymentChecksTheContext` passes, and fails when the reader or the check after the decode is removed.
- [x] 2.2 Decode an OpenTofu state through the reader and check the context after the bounded decode. Check: `TestDecodeBoundedStateChecksTheContext` and `TestDecodeStateStopsOnACanceledRequest` pass, and fail when the reader or the check after the decode is removed.
- [x] 2.3 Pass the context from every caller of the decode. Check: `go build ./...` passes.
- [x] 2.4 Keep the end of the context as the cause of a stopped decode: the masked read answers the deadline refusal, the rollback change does not answer `ErrInvalidState`, and the merge upload is not a bad state. Check: `TestMaskedReadDeadlineSweep` (Pulumi), `TestMaskedReadNeverAnswersPastTheDeadline` (OpenTofu), `TestRollbackChangeKeepsTheEndOfTheContext`, `TestReadMergeUploadKeepsTheEndOfTheContext` and `TestEndedNamesTheEndOfAContext` pass, and each fails when its guard is removed.
- [x] 2.5 Update the fixed counts of context checks of the OpenTofu masked read (7 to 11) and diff (18 to 26). Check: `TestMaskedReadNeverAnswersPastTheDeadline` and `TestDiffStatesChecksContextAfterTheWalk` pass.

## 3. Resource list

- [x] 3.1 Give both `ListStateResources` a context and a `StateListQuery`, and pass the request context from the handlers and the workspace service. Check: `go run ./cmd/sdksurface -write` records both signatures, and `golangci-lint run` reports 0 issues.
- [x] 3.2 Check the context before each resource of the previous state and of the current state, and stop on a canceled decode of the previous state. Check: `TestListStateResourcesChecksEachStep` (both tools) cancels at each check and passes; it fails when a loop check or the stop on a canceled previous decode is removed.
- [x] 3.3 A canceled list of a version near the size cap stops in the decode. Check: `TestListStateResourcesNearTheSizeCapStopsInTheDecode` (both tools) passes, and fails when the reader is removed.

## 4. Docs and checks

- [x] 4.1 Give the measured cost of a resource list at the size cap in `docs/guides/state-versions.md`. Check: `make docs-lint` passes.
- [x] 4.2 `make test-changed` passes.
