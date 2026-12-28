# Tasks

- [x] 1. Record the corpus of v3.283.0 with `make journal-corpus VERSIONS=3.283.0`. Check: `TestCorpusSequenceOrder` and `TestReplayerConformance` in `internal/pulumijournal/`.
- [x] 2. Move the pin in `internal/pulumijournal/internal/gen/pin.go` and the headers of the ported files. Check: `TestGenerateMatchesCommittedFile` and `TestPortedFilesNameTheirUpstream`.
- [x] 3. Add 3.283.0 and its checksums to the journal list of `e2e/tool.go`. Check: `make e2e-journal`.
- [x] 4. Move the newest verified release in `internal/api/pulumi/journal.go`. Check: `TestNegotiateJournalVersion` in `internal/api/pulumi/journal_internal_test.go` and `TestJournalMatrixCoversGateBounds`.
- [x] 5. Update `docs/reference/journaling.md` and add a release note. Check: `make docs-lint`.
- [x] 6. Write the contract file `e2e/contract/pulumi-3.283.0.json` with `E2E_CONTRACT_UPDATE=1`. Check: `TestCLIs` with `E2E_PULUMI_VERSIONS=pinned,3.283.0`.
