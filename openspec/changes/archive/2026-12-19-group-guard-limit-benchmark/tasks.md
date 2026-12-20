## 1. Benchmark

- [x] 1.1 Add `storetest.BenchLimitGroups`: one group change over 10, 100 and 1000 access limits, every limit read and parsed, none lifted.
- [x] 1.2 Run it from `BenchmarkLimitGroups` in the SQLite and the PostgreSQL store test packages.
- [x] 1.3 Regenerate the SDK surface for the new exported names.

## 2. Decision

- [x] 2.1 Put the numbers of both stores in the pull request and in the issue.
- [x] 2.2 Add no cache and no index: the numbers show no need (see the proposal).
